import assert from 'node:assert/strict';
import test from 'node:test';

import { terminalModeFromSearch, terminalWorkDir, withTerminalMode } from '../src/v2/mcc/cmd/terminalMode.ts';
import {
    addCmdTab,
    closeCmdTab,
    cmdTabsStorageKey,
    defaultCmdTabState,
    parseCmdTabs,
    readCmdTabs,
    selectCmdTab,
    serializeCmdTabs,
    writeCmdTabs,
} from '../src/v2/mcc/cmd/cmdTabsState.ts';

function storage() {
    const map = new Map();
    return {
        map,
        getItem: (key) => (map.has(key) ? map.get(key) : null),
        setItem: (key, value) => map.set(key, String(value)),
        removeItem: (key) => map.delete(key),
    };
}

test('Terminal is the default mode and ?tab=cmd selects Cmd', () => {
    assert.equal(terminalModeFromSearch(new URLSearchParams('')), 'terminal');
    assert.equal(terminalModeFromSearch(new URLSearchParams('tab=terminal')), 'terminal');
    assert.equal(terminalModeFromSearch(new URLSearchParams('tab=cmd')), 'cmd');
    assert.equal(terminalModeFromSearch(new URLSearchParams('tab=other')), 'terminal');
});

test('mode switch preserves other query params and uses tab=cmd only for Cmd', () => {
    const base = new URLSearchParams('terminal=abc&tab=cmd&foo=1');
    const terminal = withTerminalMode(base, 'terminal');
    assert.equal(terminal.get('tab'), null);
    assert.equal(terminal.get('terminal'), 'abc');
    assert.equal(terminal.get('foo'), '1');
    const cmd = withTerminalMode(terminal, 'cmd');
    assert.equal(cmd.get('tab'), 'cmd');
    assert.equal(cmd.get('terminal'), 'abc');
});

test('a project dir wins over home; without a project home is the working dir', () => {
    assert.equal(terminalWorkDir('/repo/wt', '/Users/x'), '/repo/wt');
    assert.equal(terminalWorkDir('', '/Users/x'), '/Users/x');
    assert.equal(terminalWorkDir('  ', '/Users/x'), '/Users/x');
    assert.equal(terminalWorkDir('', ''), '');
});

test('Cmd tabs add increasing serials, activate the new tab and close to a neighbour', () => {
    assert.deepEqual(defaultCmdTabState, { serials: [1], active: 1 });
    let state = addCmdTab(defaultCmdTabState);
    assert.deepEqual(state, { serials: [1, 2], active: 2 });
    state = addCmdTab(state);
    assert.deepEqual(state, { serials: [1, 2, 3], active: 3 });
    assert.deepEqual(selectCmdTab(state, 1), { serials: [1, 2, 3], active: 1 });
    assert.deepEqual(closeCmdTab(state, 3), { serials: [1, 2], active: 2 });
    assert.deepEqual(closeCmdTab({ serials: [1, 2], active: 1 }, 1), { serials: [2], active: 2 });
    assert.deepEqual(closeCmdTab({ serials: [2], active: 2 }, 2), { serials: [], active: 0 });
});

test('persisted Cmd tabs round-trip per directory and malformed data falls back', () => {
    const store = storage();
    const dir = '/repo';
    writeCmdTabs(store, dir, { serials: [1, 3], active: 3 });
    assert.deepEqual(readCmdTabs(store, dir), { serials: [1, 3], active: 3 });
    assert.equal(store.map.has(cmdTabsStorageKey(dir)), true);
    writeCmdTabs(store, dir, { serials: [], active: 0 });
    assert.equal(store.map.has(cmdTabsStorageKey(dir)), false);
    assert.deepEqual(readCmdTabs(store, dir), { serials: [1], active: 1 });
    assert.deepEqual(parseCmdTabs('{bad json'), { serials: [1], active: 1 });
    assert.deepEqual(parseCmdTabs(serializeCmdTabs({ serials: [2, 2, 0], active: 9 })), { serials: [2], active: 2 });
    assert.deepEqual(readCmdTabs(undefined, dir), { serials: [1], active: 1 });
});
