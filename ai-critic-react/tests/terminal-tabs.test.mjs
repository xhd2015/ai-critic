import assert from 'node:assert/strict';
import { test } from 'node:test';
import { fetchTerminalSessions, createTerminalSession, deleteTerminalSession } from '../src/api/terminal.ts';
import { TerminalConnection } from '../src/hooks/terminalConnection.ts';
import {
    getNextTerminalName,
    restoreTabs,
    tabFromCreatedSession,
    pickActiveTabId,
    planTerminalAttach,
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

test('create POSTs the name then yields a tab that already owns the session', async () => {
    const calls = mockFetch([json({ id: 'session-9', name: 'Terminal 1', cwd: '/w' }, true, 201)]);
    const info = await createTerminalSession('Terminal 1', '/w');
    assert.equal(calls[0].method, 'POST');
    assert.deepEqual(JSON.parse(calls[0].body), { name: 'Terminal 1', cwd: '/w' });

    const tab = tabFromCreatedSession(info, { cwd: '/w' }, 'Terminal 1');
    assert.equal(tab.sessionId, 'session-9');
    assert.equal(tab.sendInitialCommandOnAttach, false);
});

test('a created tab with a command runs it once, on first attach only', () => {
    const tab = tabFromCreatedSession(
        { id: 'session-9', name: 'SSH Connection', cwd: '/w' },
        { initialCommand: 'ssh host' },
        'SSH Connection',
    );
    assert.equal(tab.sendInitialCommandOnAttach, true);
    assert.equal(tab.initialCommand, 'ssh host');
});

test('a failed POST yields no session, so no tab can be built', async () => {
    mockFetch([json({ error: 'boom' }, false, 500)]);
    await assert.rejects(() => createTerminalSession('Terminal 1'), /Failed to create terminal \(500\)/);
});

test('a create response without an id cannot become an id-less tab', async () => {
    mockFetch([json({ name: 'Terminal 1' }, true, 201)]);
    await assert.rejects(() => createTerminalSession('Terminal 1'), /Invalid terminal create response/);
});

test('two creations get Terminal 1 and Terminal 2, never a duplicate', () => {
    assert.equal(getNextTerminalName([]), 'Terminal 1');
    assert.equal(getNextTerminalName(['Terminal 1']), 'Terminal 2');
    // The leak shape: repeated restored names must not repeat again.
    assert.equal(getNextTerminalName(['Terminal 1', 'Terminal 1', 'Terminal 2']), 'Terminal 3');
});

// ---- closeTab still deletes ---------------------------------------------

test('closeTab path still issues an explicit DELETE', async () => {
    const calls = mockFetch([json({}, true, 200)]);
    await deleteTerminalSession('session-9');
    assert.equal(calls[0].method, 'DELETE');
    assert.match(calls[0].url, /\/api\/terminal\/sessions\?id=session-9$/);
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
