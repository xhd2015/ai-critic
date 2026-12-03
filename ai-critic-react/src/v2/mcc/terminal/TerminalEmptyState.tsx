import './TerminalManager.css';

interface TerminalEmptyStateProps {
    /** True when the session list request failed — offer Retry, never Create:
     * the server may be holding sessions we simply failed to read. */
    failed: boolean;
    error?: string | null;
    creating?: boolean;
    onCreate: () => void;
    onRetry: () => void;
}

/**
 * The only place a terminal can be created from the UI. Creating is an explicit
 * POST; there is no implicit shell behind an empty or failed list.
 */
export function TerminalEmptyState({ failed, error, creating, onCreate, onRetry }: TerminalEmptyStateProps) {
    if (failed) {
        return (
            <div className="terminal-empty-state">
                <p className="terminal-error">Couldn't load terminals: {error || 'request failed'}</p>
                <button className="terminal-empty-state-btn" onClick={onRetry}>
                    Retry
                </button>
            </div>
        );
    }
    return (
        <div className="terminal-empty-state">
            <p>No terminal sessions</p>
            <button className="terminal-empty-state-btn" onClick={onCreate} disabled={creating}>
                {creating ? 'Creating…' : 'Create New Terminal'}
            </button>
        </div>
    );
}
