import { useRef, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { PureTerminalView, type PureTerminalViewHandle } from '../../../components/pure-terminal/PureTerminalView';
import { createTerminalSession } from '../../../api/terminal';
import { TerminalEmptyState } from './TerminalEmptyState';
import { terminalPageTheme } from './terminalThemes';
import './TerminalPage.css';

/**
 * TerminalPage - A standalone single-terminal page at the /terminal route.
 *
 * A web attachment never creates a PTY, so this page either attaches to the
 * session named in `?terminal=<id>` or creates one explicitly with POST and then
 * attaches. It never opens a socket without an id: that path is what leaked
 * duplicate shells. Creating on mount is avoided on purpose — StrictMode's
 * double effect would mint two sessions instead of one.
 */
export function TerminalPage() {
    const navigate = useNavigate();
    const [searchParams] = useSearchParams();
    const attachedId = searchParams.get('terminal') ?? undefined;
    const terminalRef = useRef<PureTerminalViewHandle>(null);
    const [connected, setConnected] = useState(false);
    const [sessionId, setSessionId] = useState<string | undefined>(attachedId);
    const [creating, setCreating] = useState(false);
    const [error, setError] = useState<string | null>(null);

    const handleBack = () => {
        navigate(-1);
    };

    const handleCreate = async () => {
        if (creating) return;
        setCreating(true);
        setError(null);
        try {
            // No name: the server assigns the next free "Terminal N" from every
            // session it holds. Hardcoding one here produced duplicate tabs.
            const info = await createTerminalSession();
            setSessionId(info.id);
        } catch (err) {
            setError(err instanceof Error && err.message ? err.message : 'Failed to create terminal');
        } finally {
            setCreating(false);
        }
    };

    return (
        <div className="terminal-page">
            <div className="terminal-page-header">
                <button className="terminal-page-back" onClick={handleBack}>
                    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                        <path d="M19 12H5M12 19l-7-7 7-7"/>
                    </svg>
                    <span>Back</span>
                </button>
                <span className="terminal-page-title">Terminal</span>
                {sessionId && connected ? (
                    <div className="terminal-page-status connected">
                        <span className="status-dot">●</span>
                        <span className="status-text">Connected</span>
                    </div>
                ) : (
                    <button
                        className="terminal-page-status disconnected clickable"
                        onClick={() => terminalRef.current?.reconnect()}
                        disabled={!sessionId}
                        title="Click to reconnect"
                    >
                        <span className="status-dot">○</span>
                        <span className="status-text">{sessionId ? 'Reconnect' : 'Unavailable'}</span>
                    </button>
                )}
            </div>
            <div className="terminal-page-content">
                {sessionId ? (
                    <PureTerminalView
                        ref={terminalRef}
                        theme={terminalPageTheme}
                        sessionId={sessionId}
                        onConnectionChange={setConnected}
                        autoFocus
                    />
                ) : (
                    <TerminalEmptyState
                        failed={!!error}
                        error={error}
                        creating={creating}
                        onCreate={handleCreate}
                        onRetry={handleCreate}
                    />
                )}
            </div>
        </div>
    );
}

export default TerminalPage;
