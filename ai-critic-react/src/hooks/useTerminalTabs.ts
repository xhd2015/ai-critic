import { useState, useRef } from 'react';
import { deleteTerminalSession, createTerminalSession } from '../api/terminal';
import { useCurrent } from './useCurrent';
import {
    restoreTabs,
    tabFromCreatedSession,
    mergeRestoredTabs,
    pickActiveAfterLoad,
    type TerminalTab,
} from './terminalTabsCore';

export type { TerminalTab } from './terminalTabsCore';

/** What the initial load decided, so the view can offer Retry instead of Create. */
export type TerminalLoadState = 'loading' | 'ready' | 'failed';

function messageOf(err: unknown, fallback: string): string {
    return err instanceof Error && err.message ? err.message : fallback;
}

interface UseTerminalTabsOptions {
    /** Async function to load initial sessions. Required: a tab must always map
     * to a real backend session, so there is no local-only fallback. */
    loadSessions: () => Promise<Array<{ id: string; name: string; cwd?: string }>>;
    /** Default working directory for new tabs */
    defaultCwd?: string;
    /** URL-selected backend session, applied after initial loading. */
    selectedSessionId?: string;
}

interface UseTerminalTabsReturn {
    tabs: TerminalTab[];
    activeTabId: string | null;
    loading: boolean;
    error: string | null;
    loadState: TerminalLoadState;
    setActiveTabId: (id: string) => void;
    /** Create the backend session first, then add a tab that already owns it. */
    createTab: (options?: { name?: string; cwd?: string; initialCommand?: string; autoFocus?: boolean }) => Promise<void>;
    closeTab: (id: string) => void;
    setTabSessionId: (tabId: string, sessionId: string) => void;
    clearAutoFocus: (tabId: string) => void;
    /** Retry a failed initial load. */
    retryLoad: () => void;
    /** Trigger loading sessions (idempotent — only loads once) */
    ensureLoaded: () => void;
}

export function useTerminalTabs(options: UseTerminalTabsOptions): UseTerminalTabsReturn {
    const { loadSessions, defaultCwd } = options;
    const selectionRef = useCurrent(options.selectedSessionId);

    const [tabs, setTabs] = useState<TerminalTab[]>([]);
    const [activeTabId, setActiveTabId] = useState<string | null>(null);
    const [loading, setLoading] = useState(true);
    const [loadState, setLoadState] = useState<TerminalLoadState>('loading');
    const [error, setError] = useState<string | null>(null);
    const loadedRef = useRef(false);
    const creatingRef = useRef(false);
    // Names must be unique against the newest tab list, not a stale render.
    const tabsRef = useCurrent(tabs);
    const activeTabIdRef = useCurrent(activeTabId);

    const load = () => {
        setLoading(true);
        setLoadState('loading');
        loadSessions()
            .then(sessions => {
                setError(null);
                const restored = restoreTabs(sessions);
                // Zero sessions restores zero tabs: creating is a user action.
                // Merge rather than replace: a tab created while the list was in
                // flight (SSH openTab fires on a timer) must survive, since its
                // PTY already exists.
                // Merge rather than replace, then keep focus unless the URL
                // names a session. Both decisions are pure and unit-tested.
                const merged = mergeRestoredTabs(restored, tabsRef.current);
                const activeId = pickActiveAfterLoad(merged, selectionRef.current, activeTabIdRef.current);
                setTabs(merged);
                setActiveTabId(activeId);
                setLoadState('ready');
                setLoading(false);
            })
            .catch(err => {
                // A failed list request must not create a replacement shell, and
                // must not look like "no terminals" — offer Retry instead.
                setError(messageOf(err, 'Failed to load sessions'));
                setLoadState('failed');
                setTabs([]);
                setActiveTabId(null);
                setLoading(false);
            });
    };

    const ensureLoaded = () => {
        if (loadedRef.current) return;
        loadedRef.current = true;
        load();
    };

    const retryLoad = () => {
        if (loading) return;
        load();
    };

    const createTab = async (opts?: { name?: string; cwd?: string; initialCommand?: string; autoFocus?: boolean }) => {
        // Coalesce double taps: two POSTs would mint two permanent shells.
        if (creatingRef.current) return;
        creatingRef.current = true;
        const cwd = opts?.cwd || defaultCwd;
        try {
            // Only an explicit name is sent; otherwise the server assigns the
            // next free "Terminal N" from every session it holds, which this
            // client cannot see.
            const info = await createTerminalSession(opts?.name, cwd);
            const newTab = tabFromCreatedSession(info, { ...opts, cwd });
            setTabs(prev => [...prev, newTab]);
            setActiveTabId(newTab.id);
            setError(null);
            setLoadState('ready');
        } catch (err) {
            // No tab, no socket. Surface the failure so the view can retry.
            setError(messageOf(err, 'Failed to create terminal'));
            setLoadState('failed');
        } finally {
            creatingRef.current = false;
        }
    };

    const closeTab = (id: string) => {
        setTabs(prev => {
            const tab = prev.find(t => t.id === id);
            // Closing the tab deletes the session: the X button is the explicit
            // delete, distinct from a socket close (which only detaches).
            if (tab?.sessionId) {
                deleteTerminalSession(tab.sessionId).catch(() => { /* ignore */ });
            }

            const next = prev.filter(t => t.id !== id);
            if (next.length === 0) {
                setActiveTabId(null);
                return [];
            }

            // If we're closing the active tab, switch to an adjacent one
            if (activeTabId === id) {
                const closedIndex = prev.findIndex(t => t.id === id);
                const newActive = next[Math.min(closedIndex, next.length - 1)];
                setActiveTabId(newActive.id);
            }
            return next;
        });
    };

    const setTabSessionId = (tabId: string, sessionId: string) => {
        setTabs(prev => prev.map(t =>
            t.id === tabId ? { ...t, sessionId } : t
        ));
    };

    const clearAutoFocus = (tabId: string) => {
        setTabs(prev => prev.map(t =>
            t.id === tabId ? { ...t, autoFocus: false } : t
        ));
    };

    return {
        tabs,
        activeTabId,
        loading,
        error,
        loadState,
        setActiveTabId,
        createTab,
        closeTab,
        setTabSessionId,
        clearAutoFocus,
        retryLoad,
        ensureLoaded,
    };
}
