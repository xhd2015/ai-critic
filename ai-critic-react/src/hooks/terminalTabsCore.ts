import type { TerminalSessionInfo } from '../api/terminal';

/** The web terminal attach gate. A web socket may only ever attach to a named
 * session; it must never dial without one, because a web attachment that the
 * server cannot resolve used to mint a brand-new PTY (the duplicate-tab leak).
 * Extracted so the decision is provable without a DOM. */
export function planTerminalAttach(sessionId?: string):
    | { attach: true; sessionId: string }
    | { attach: false; state: 'unavailable' } {
    if (!sessionId) return { attach: false, state: 'unavailable' };
    return { attach: true, sessionId };
}

export interface TerminalTab {
    id: string;
    name: string;
    cwd?: string;
    initialCommand?: string;
    /** Backend session ID. A tab is only ever created for a real session. */
    sessionId?: string;
    /** Whether this tab should auto-focus when connected */
    autoFocus?: boolean;
    /** Run `initialCommand` on the first attach (only for a just-created tab) */
    sendInitialCommandOnAttach?: boolean;
}

export interface CreateTabOptions {
    name?: string;
    cwd?: string;
    initialCommand?: string;
    autoFocus?: boolean;
}

/** Return the next unique "Terminal N" name that doesn't collide with existing names. */
export function getNextTerminalName(existingNames: string[]): string {
    const nameSet = new Set(existingNames);
    let num = 1;
    while (nameSet.has(`Terminal ${num}`)) {
        num++;
    }
    return `Terminal ${num}`;
}

/** Server sessions become tabs 1:1. Zero sessions yields zero tabs — the caller
 * shows an empty state, never a fabricated local shell. */
export function restoreTabs(sessions: Array<{ id: string; name: string; cwd?: string }>): TerminalTab[] {
    return sessions.map(s => ({
        id: `term-${s.id}`,
        name: s.name,
        cwd: s.cwd,
        sessionId: s.id,
    }));
}

/** Build the tab for a session that POST already created, so the tab carries an
 * id from birth and its socket can only ever attach, never create. */
export function tabFromCreatedSession(info: TerminalSessionInfo, opts: CreateTabOptions): TerminalTab {
    return {
        id: `term-${crypto.randomUUID()}`,
        // The server owns the name; do not substitute a client-side guess.
        name: info.name,
        cwd: info.cwd || opts.cwd,
        initialCommand: opts.initialCommand,
        autoFocus: opts.autoFocus,
        sessionId: info.id,
        sendInitialCommandOnAttach: !!opts.initialCommand,
    };
}

/** Pick which restored tab is active, preferring the URL-selected session. */
export function pickActiveTabId(tabs: TerminalTab[], selectedSessionId?: string): string | null {
    if (tabs.length === 0) return null;
    const selected = selectedSessionId ? tabs.find(t => t.sessionId === selectedSessionId) : undefined;
    return (selected ?? tabs[0]).id;
}

/** Restored sessions first, then any local tab the list did not return. A tab
 * created while the list was in flight already owns a live PTY, so dropping it
 * would orphan that shell behind a tab that no longer exists. */
export function mergeRestoredTabs(restored: TerminalTab[], local: TerminalTab[]): TerminalTab[] {
    const known = new Set(restored.map(t => t.sessionId));
    const extra = local.filter(t => !t.sessionId || !known.has(t.sessionId));
    return [...restored, ...extra];
}

/** Which tab keeps focus after an initial load resolves. An explicit URL
 * selection wins; otherwise the currently active tab survives the merge, so a
 * create that landed mid-load is not silently deactivated. */
export function pickActiveAfterLoad(
    merged: TerminalTab[],
    selectedSessionId?: string,
    currentActiveId?: string | null,
): string | null {
    if (selectedSessionId) {
        return pickActiveTabId(merged, selectedSessionId);
    }
    if (currentActiveId && merged.some(t => t.id === currentActiveId)) {
        return currentActiveId;
    }
    return pickActiveTabId(merged, selectedSessionId);
}

/** Record that a tab has been shown, so only that tab dials the server.
 *
 * Every terminal tab owns its own WebSocket, and attaching replays the
 * session's scrollback (up to 256 KiB each). Mounting every listed session
 * therefore made a visit to `/terminal?terminal=<one>` transfer all of them;
 * the measured cost was four sockets and 763 KiB for one named session.
 *
 * The set only grows: dropping an id when the user switches away would
 * reconnect and re-replay that tab, losing its xterm buffer and scroll
 * position. A tab is unmounted solely by closing it.
 *
 * Returns the same array reference when nothing changes, so an effect keyed on
 * `activeTabId` cannot loop on identical state.
 */
export function appendMountedTabId(mounted: string[], activeId: string | null | undefined): string[] {
    if (!activeId) return mounted;
    if (mounted.includes(activeId)) return mounted;
    return [...mounted, activeId];
}
