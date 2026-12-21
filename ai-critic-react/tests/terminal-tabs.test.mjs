import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fetchTerminalSessions, createTerminalSession, deleteTerminalSession } from '../src/api/terminal.ts';
import { TerminalConnection } from '../src/hooks/terminalConnection.ts';
import {
    restoreTabs,
    tabFromCreatedSession,
    pickActiveTabId,
    mergeRestoredTabs,
    pickActiveAfterLoad,
    planTerminalAttach,
    appendMountedTabId,
} from '../src/hooks/terminalTabsCore.ts';

// ---- fetch harness -------------------------------------------------------

function mockFetch(responses) {
    const calls = [];
    globalThis.fetch = async (url, init = {}) => {
        calls.push({ url: String(url), method: init.method || 'GET', body: init.body });
        const next = responses.shift();
        if (!next) throw new Error(`unexpected fetch ${url}`);
        return next;
    };
    return calls;
}

function json(body, ok = true, status = 200) {
    return { ok, status, json: async () => body };
}

// ---- load result decides Retry vs Create --------------------------------

test('a failed session list rejects instead of looking like zero terminals', async () => {
    mockFetch([json({ error: 'unauthorized' }, false, 401)]);
    await assert.rejects(() => fetchTerminalSessions(), /Failed to load terminals \(401\)/);
});

test('zero sessions restores zero tabs — no fabricated local terminal', () => {
    assert.deepEqual(restoreTabs([]), []);
    assert.equal(pickActiveTabId([], undefined), null);
});

test('restored tabs always carry their backend session id', () => {
    const [tab] = restoreTabs([{ id: 'session-3', name: 'Terminal 2', cwd: '/w' }]);
    assert.equal(tab.sessionId, 'session-3');
    assert.equal(tab.name, 'Terminal 2');
});

test('the URL-selected session wins over the first tab', () => {
    const tabs = restoreTabs([
        { id: 'session-1', name: 'Terminal 1' },
        { id: 'session-3', name: 'Terminal 2' },
    ]);
    assert.equal(pickActiveTabId(tabs, 'session-3'), tabs[1].id);
    assert.equal(pickActiveTabId(tabs, 'session-404'), tabs[0].id);
});

// ---- create is POST-then-attach -----------------------------------------

test('create omits the name so the server assigns the next free Terminal N', async () => {
    const calls = mockFetch([json({ id: 'session-9', name: 'Terminal 5', cwd: '/w' }, true, 201)]);
    const info = await createTerminalSession(undefined, '/w');
    assert.equal(calls[0].method, 'POST');
    // No client-side guess may be sent: only the server sees every session.
    assert.deepEqual(JSON.parse(calls[0].body), { name: '', cwd: '/w' });

    const tab = tabFromCreatedSession(info, { cwd: '/w' });
    assert.equal(tab.sessionId, 'session-9');
    assert.equal(tab.name, 'Terminal 5');
    assert.equal(tab.sendInitialCommandOnAttach, false);
});

test('an explicit name is forwarded verbatim', async () => {
    const calls = mockFetch([json({ id: 'session-9', name: 'SSH Connection' }, true, 201)]);
    await createTerminalSession('SSH Connection');
    assert.deepEqual(JSON.parse(calls[0].body), { name: 'SSH Connection', cwd: '' });
});

test('the created tab trusts the server name, not a fallback', () => {
    const tab = tabFromCreatedSession({ id: 'session-9', name: 'Terminal 7', cwd: '/w' }, {});
    assert.equal(tab.name, 'Terminal 7');
});

test('a created tab with a command runs it once, on first attach only', () => {
    const tab = tabFromCreatedSession(
        { id: 'session-9', name: 'SSH Connection', cwd: '/w' },
        { initialCommand: 'ssh host' },
    );
    assert.equal(tab.sendInitialCommandOnAttach, true);
    assert.equal(tab.initialCommand, 'ssh host');
});

test('a failed POST yields no session, so no tab can be built', async () => {
    mockFetch([json({ error: 'boom' }, false, 500)]);
    await assert.rejects(() => createTerminalSession(), /Failed to create terminal \(500\)/);
});

test('a create response without an id cannot become an id-less tab', async () => {
    mockFetch([json({ name: 'Terminal 1' }, true, 201)]);
    await assert.rejects(() => createTerminalSession(), /Invalid terminal create response/);
});

// ---- load() merges without stealing focus -------------------------------

test('a tab created during the in-flight load survives the merge', () => {
    const restored = restoreTabs([{ id: 'session-1', name: 'Terminal 1' }]);
    const created = tabFromCreatedSession({ id: 'session-2', name: 'Terminal 2', cwd: '/w' }, {});
    const merged = mergeRestoredTabs(restored, [created]);
    assert.deepEqual(merged.map(t => t.sessionId), ['session-1', 'session-2']);
    // The SSH tab keeps focus: taking restored[0] would deactivate it.
    assert.equal(pickActiveAfterLoad(merged, undefined, created.id), created.id);
});

test('the merge never duplicates a session the list already returned', () => {
    const restored = restoreTabs([{ id: 'session-1', name: 'Terminal 1' }]);
    const same = { ...restored[0], id: 'term-local-copy' };
    assert.equal(mergeRestoredTabs(restored, [same]).length, 1);
});

test('an explicit URL selection overrides the surviving tab', () => {
    const restored = restoreTabs([
        { id: 'session-1', name: 'Terminal 1' },
        { id: 'session-2', name: 'Terminal 2' },
    ]);
    const created = tabFromCreatedSession({ id: 'session-3', name: 'Terminal 3', cwd: '/w' }, {});
    const merged = mergeRestoredTabs(restored, [created]);
    assert.equal(pickActiveAfterLoad(merged, 'session-2', created.id), restored[1].id);
});

test('with no live tab, the first restored tab is active', () => {
    const restored = restoreTabs([{ id: 'session-1', name: 'Terminal 1' }]);
    assert.equal(pickActiveAfterLoad(restored, undefined, null), restored[0].id);
    assert.equal(pickActiveAfterLoad([], undefined, null), null);
});

// ---- closeTab still deletes ---------------------------------------------

test('closeTab path still issues an explicit DELETE', async () => {
    const calls = mockFetch([json({}, true, 200)]);
    await deleteTerminalSession('session-9');
    assert.equal(calls[0].method, 'DELETE');
    assert.match(calls[0].url, /\/api\/terminal\/sessions\?id=session-9$/);
});

// ---- only a shown tab dials ---------------------------------------------
//
// Four listed sessions used to mean four WebSockets and 763 KiB of replay for
// a visit that names one. The gate is "has this tab ever been active", which
// must grow monotonically: shrinking it would reconnect and re-replay a tab
// the user just left, dropping its scrollback.

test('the first active tab is the only one mounted', () => {
    const mounted = appendMountedTabId([], 'term-session-2');
    assert.deepEqual(mounted, ['term-session-2']);
    assert.equal(mounted.length, 1);
});

test('re-activating the active tab returns the same array reference', () => {
    const mounted = ['term-session-2'];
    // Same reference: an effect keyed on activeTabId must not loop on identical state.
    assert.equal(appendMountedTabId(mounted, 'term-session-2'), mounted);
});

test('no active tab mounts nothing, so an id-less visit dials no socket', () => {
    const mounted = ['term-session-1'];
    assert.equal(appendMountedTabId(mounted, null), mounted);
    assert.equal(appendMountedTabId(mounted, undefined), mounted);
    assert.deepEqual(appendMountedTabId([], undefined), []);
});

test('mounting is sticky across tab switches', () => {
    let mounted = appendMountedTabId([], 'term-a');
    mounted = appendMountedTabId(mounted, 'term-b');
    assert.deepEqual(mounted, ['term-a', 'term-b']);
    // Switching back keeps both: unmounting 'term-b' would reconnect it later.
    mounted = appendMountedTabId(mounted, 'term-a');
    assert.deepEqual(mounted, ['term-a', 'term-b']);
});

test('a visit naming one session mounts one of four listed sessions', () => {
    const tabs = restoreTabs([
        { id: 'session-1', name: 'Terminal 1' },
        { id: 'session-2', name: 'Terminal 2' },
        { id: 'session-3', name: 'Terminal 3' },
        { id: 'session-4', name: 'Terminal 4' },
    ]);
    const activeId = pickActiveAfterLoad(tabs, 'session-2', null);
    const mounted = appendMountedTabId([], activeId);
    assert.equal(mounted.length, 1);
    assert.equal(mounted[0], tabs[1].id);
    assert.equal(tabs.filter(t => mounted.includes(t.id))[0].sessionId, 'session-2');
});

// ---- attach behaviour ----------------------------------------------------

test('no session id means no socket at all, not a probe', () => {
    assert.deepEqual(planTerminalAttach(undefined), { attach: false, state: 'unavailable' });
    assert.deepEqual(planTerminalAttach(''), { attach: false, state: 'unavailable' });
    assert.deepEqual(planTerminalAttach('session-3'), { attach: true, sessionId: 'session-3' });
});

class Socket {
    readyState = 0;
    sent = [];
    onopen = null;
    onmessage = null;
    onerror = null;
    onclose = null;
    open() { this.readyState = 1; this.onopen?.({}); }
    message(msg) { this.onmessage?.({ data: typeof msg === 'object' ? JSON.stringify(msg) : msg }); }
    send(data) { this.sent.push(data); }
    close() { this.readyState = 3; this.onclose?.({ code: 1000 }); }
}

function connect(t, overrides = {}) {
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const sockets = [], states = [];
    const conn = new TerminalConnection({
        url: id => `/api/terminal?attach_mode=web${id ? '&session_id=' + id : ''}`,
        onState: s => states.push(s), onOutput: () => {}, onSessionId: () => {},
        onReplayStart: () => {},
        createSocket: url => { const s = new Socket(); s.url = url; sockets.push(s); return s; },
        ...overrides,
    });
    t.after(() => conn.dispose());
    conn.start();
    return { conn, sockets, states };
}

function ready(socket, id = 'session-5') {
    socket.open();
    socket.message({ type: 'session_id', session_id: id });
    socket.message({ type: 'attach_role', attach_role: 'attacher', cols: 43, rows: 23 });
    socket.message({ type: 'session_state', status: 'running', session_id: id });
}

test('a created tab dials with its session id and runs the command once', t => {
    const h = connect(t, { sessionId: 'session-5', initialCommand: 'ssh host', sendInitialCommandOnAttach: true });
    assert.match(h.sockets[0].url, /session_id=session-5/);
    ready(h.sockets[0]);
    assert.deepEqual(h.sockets[0].sent, ['ssh host\n']);
    h.sockets[0].onerror({});
    t.mock.timers.tick(500);
    assert.equal(h.sockets.length, 2);
    ready(h.sockets[1]);
    assert.deepEqual(h.sockets[1].sent, []);
});

test('reattaching a restored session never reruns the command', t => {
    const h = connect(t, { sessionId: 'session-5', initialCommand: 'ssh host' });
    ready(h.sockets[0]);
    assert.deepEqual(h.sockets[0].sent, []);
});

test('a missing web session is terminal: no retry, no replacement shell', t => {
    const h = connect(t, { sessionId: 'session-gone' });
    h.sockets[0].open();
    h.sockets[0].message({ type: 'session_state', status: 'missing', session_id: 'session-gone' });
    assert.equal(h.states.at(-1), 'unavailable');
    h.conn.reconnect();
    t.mock.timers.tick(60000);
    assert.equal(h.sockets.length, 1);
});
