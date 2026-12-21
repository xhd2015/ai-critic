import { useState, useRef, useEffect, forwardRef, useImperativeHandle } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useCurrent } from '../../../hooks/useCurrent';
import '@xterm/xterm/css/xterm.css';
import { useTerminalTabs } from '../../../hooks/useTerminalTabs';
import { useTerminalSelection } from '../../../hooks/useTerminalSelection';
import { appendMountedTabId } from '../../../hooks/terminalTabsCore';
import type { TerminalConnectionState } from '../../../hooks/usePureTerminal';
import { useProjectDir } from '../../../hooks/project/useProjectDir';
import { TerminalInstance, type TerminalInstanceHandle } from './TerminalInstance';
import { TerminalEmptyState } from './TerminalEmptyState';
import './TerminalManager.css';

export type { TerminalInstanceHandle };

interface TerminalManagerProps {
    isVisible: boolean;
    /** Async function to load initial sessions. If provided, sessions will be loaded via this function. */
    loadSessions: () => Promise<Array<{ id: string; name: string; cwd?: string }>>;
    /** Default working directory for new terminal tabs. */
    defaultCwd?: string;
    /** Opens the dedicated Cmd workspace; absent hides the Cmd button. */
    onOpenCmd?: () => void;
}

export interface TerminalManagerHandle {
    /** Create a new terminal tab */
    createTab: (options?: { name?: string; cwd?: string; initialCommand?: string; autoFocus?: boolean }) => void;
    /** Open a new terminal tab (alias for createTab with specific params) */
    openTab: (name: string, cwd?: string, initialCommand?: string) => void;
    /** Refit the active terminal. Call this when the terminal container becomes visible. */
    fitActive: () => void;
}

export const TerminalManager = forwardRef<TerminalManagerHandle, TerminalManagerProps>(function TerminalManager({ isVisible, loadSessions, defaultCwd, onOpenCmd }, ref) {
    const { projectDir: resolvedProjectDir } = useProjectDir();
    const [zenMode, setZenMode] = useState(false);
    const [searchParams] = useSearchParams();

    // Use the unified terminal tabs hook
    const {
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
    } = useTerminalTabs({
        loadSessions,
        defaultCwd: defaultCwd || resolvedProjectDir,
        selectedSessionId: searchParams.get('terminal') ?? undefined,
    });

    // Trigger loading when component becomes visible
    useEffect(() => {
        if (isVisible) {
            ensureLoaded();
        }
    // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [isVisible]);

    const selectionNotice = useTerminalSelection({ tabs, activeTabId, loading, isVisible, setActiveTabId });
    const [states, setStates] = useState<Record<string, TerminalConnectionState>>({});
    // A tab can exist long before it is ever shown: the server lists every
    // session on this machine, and each mounted TerminalInstance opens its own
    // WebSocket that replays that session's scrollback (up to 256 KiB). Mounting
    // them all made /terminal?terminal=<one> transfer every session — four
    // sockets and 763 KiB measured for one named session. Dial only what has
    // been shown. The set never shrinks: unmounting on switch-away would
    // reconnect, re-replay and drop that tab's scroll position.
    const [mountedTabIds, setMountedTabIds] = useState<string[]>([]);
    useEffect(() => {
        setMountedTabIds(prev => appendMountedTabId(prev, activeTabId));
    }, [activeTabId]);
    const activeState = (activeTabId && states[activeTabId]) || 'connecting';
    const activeConnected = activeState === 'connected';
    const statusText = { connecting: 'Connecting', connected: 'Connected', reconnecting: 'Reconnecting', exited: 'Exited', unavailable: 'Unavailable' }[activeState];
    const retryable = activeState === 'connecting' || activeState === 'reconnecting';
    const cmdButton = onOpenCmd ? (
        <button type="button" className="terminal-cmd-btn" onClick={onOpenCmd}>Cmd</button>
    ) : null;

    // Store refs to terminal instances for imperative fit calls
    const terminalRefsMap = useRef<Record<string, TerminalInstanceHandle | null>>({});

    // Ref for imperative handle
    const activeTabIdRef = useCurrent(activeTabId);

    useEffect(() => {
        if (!isVisible || !activeTabId) return;

        const fitActiveTerminal = () => {
            terminalRefsMap.current[activeTabId]?.fit();
        };
        const timeouts = [
            window.setTimeout(fitActiveTerminal, 0),
            window.setTimeout(fitActiveTerminal, 50),
            window.setTimeout(fitActiveTerminal, 150),
        ];
        document.querySelector('.terminal-tab-item.active')?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
        return () => {
            timeouts.forEach(window.clearTimeout);
        };
    }, [zenMode, isVisible, activeTabId]);

    useImperativeHandle(ref, () => ({
        createTab: (options) => { void createTab(options); },
        openTab: (name: string, cwd?: string, initialCommand?: string) => {
            void createTab({ name, cwd, initialCommand });
        },
        fitActive: () => {
            const activeId = activeTabIdRef.current;
            if (activeId) {
                terminalRefsMap.current[activeId]?.fit();
            }
        },
    }));

    const handleAddTab = () => {
        void createTab();
    };

    // Show loading state while sessions are being fetched
    if (loading) {
        return (
            <div className="terminal-manager">
                <div className="terminal-manager-header">
                    <div className="terminal-tabs-container">
                        <div className="terminal-tab-item active">
                            <span className="terminal-tab-name">Loading...</span>
                        </div>
                    </div>
                    <div className="terminal-connection-status disconnected">
                        <span className="status-dot">○</span>
                        <span className="status-text">Loading</span>
                    </div>
                    {cmdButton}
                </div>
            </div>
        );
    }

    // No tabs: either the load failed (Retry) or there are genuinely no
    // sessions (Create). Neither path opens a socket on its own.
    if (tabs.length === 0) {
        return (
            <div className="terminal-manager">
                <div className="terminal-manager-header">
                    <div className="terminal-tabs-container">
                        {loadState !== 'failed' && (
                            <button className="terminal-tab-add" onClick={handleAddTab} title="New Terminal">
                                + New Terminal
                            </button>
                        )}
                    </div>
                    <div className="terminal-connection-status disconnected">
                        <span className="status-dot">○</span>
                        <span className="status-text">{loadState === 'failed' ? 'Unavailable' : 'No terminals'}</span>
                    </div>
                    {cmdButton}
                </div>
                <TerminalEmptyState
                    failed={loadState === 'failed'}
                    error={error}
                    onCreate={handleAddTab}
                    onRetry={retryLoad}
                />
            </div>
        );
    }

    return (
        <div className={`terminal-manager ${zenMode ? 'zen-mode' : ''}`}>
            <div className="terminal-manager-header">
                <div className="terminal-tabs-container">
                    {tabs.map(tab => (
                        <div
                            key={tab.id}
                            className={`terminal-tab-item ${activeTabId === tab.id ? 'active' : ''}`}
                            onClick={() => {
                                setActiveTabId(tab.id);
                                // Refit terminal when switching tabs
                                terminalRefsMap.current[tab.id]?.fit();
                            }}
                        >
                            <span className="terminal-tab-name">{tab.name}</span>
                            {tabs.length > 1 && (
                                <button
                                    className="terminal-tab-close"
                                    onClick={(e) => {
                                        e.stopPropagation();
                                        closeTab(tab.id);
                                    }}
                                >
                                    ×
                                </button>
                            )}
                        </div>
                    ))}
                    <button className="terminal-tab-add" onClick={handleAddTab}>
                        +
                    </button>
                </div>
                {activeConnected ? (
                    <div className="terminal-connection-status connected">
                        <span className="status-dot">●</span>
                        <span className="status-text">Connected</span>
                    </div>
                ) : (
                    <button
                        className="terminal-connection-status disconnected clickable"
                        onClick={() => activeTabId && terminalRefsMap.current[activeTabId]?.reconnect()}
                        disabled={!retryable}
                        title="Click to reconnect"
                    >
                        <span className="status-dot">○</span>
                        <span className="status-text">{statusText}</span>
                    </button>
                )}
                <button
                    className="terminal-zen-btn"
                    onClick={() => setZenMode(!zenMode)}
                    title={zenMode ? "Exit Zen Mode" : "Enter Zen Mode"}
                >
                    {zenMode ? 'Exit Zen' : 'Zen'}
                </button>
                {cmdButton}
            </div>
            {selectionNotice && <div role="status" className="terminal-selection-notice">{selectionNotice}</div>}
            <div className="terminal-instances-container">
                {tabs.filter(tab => mountedTabIds.includes(tab.id)).map(tab => (
                    <TerminalInstance
                        key={tab.id}
                        ref={(handle) => { terminalRefsMap.current[tab.id] = handle; }}
                        id={tab.id}
                        isActive={activeTabId === tab.id}
                        cwd={tab.cwd}
                        name={tab.name}
                        initialCommand={tab.initialCommand}
                        sessionId={tab.sessionId}
                        sendInitialCommandOnAttach={tab.sendInitialCommandOnAttach}
                        autoFocus={tab.autoFocus}
                        onConnectionChange={() => { /* Per-session state below is authoritative. */ }}
                        onStateChange={state => setStates(prev => prev[tab.id] === state ? prev : { ...prev, [tab.id]: state })}
                        onSessionId={(sid) => setTabSessionId(tab.id, sid)}
                        onCloseTab={() => closeTab(tab.id)}
                        onAutoFocusHandled={() => clearAutoFocus(tab.id)}
                    />
                ))}
            </div>
        </div>
    );
});
