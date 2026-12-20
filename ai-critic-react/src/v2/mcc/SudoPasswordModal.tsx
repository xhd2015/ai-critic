import { useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import './SudoPasswordModal.css';

export interface SudoPasswordModalProps {
    title: string;
    description: string;
    confirmLabel?: string;
    busyLabel?: string;
    /** Return a promise; a rejection keeps the dialog open and shows the error. */
    onSubmit: (password: string) => Promise<void>;
    onClose: () => void;
}

/** SudoPasswordModal asks for a one-shot sudo password for an explicit UI action. */
export function SudoPasswordModal({ title, description, confirmLabel = 'Unlock', busyLabel = 'Working…', onSubmit, onClose }: SudoPasswordModalProps) {
    const [password, setPassword] = useState('');
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState<string | null>(null);

    useEffect(() => {
        setPassword('');
        setBusy(false);
        setError(null);
    }, [title]);

    const submit = async () => {
        if (busy) return;
        if (!password) {
            setError('sudo password is required');
            return;
        }
        setBusy(true);
        setError(null);
        try {
            await onSubmit(password);
            setPassword('');
            onClose();
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setBusy(false);
        }
    };

    return createPortal(
        <div className="mcc-modal-overlay" onClick={busy ? undefined : onClose}>
            <div className="mcc-modal mcc-sudo-modal" onClick={(e) => e.stopPropagation()}>
                <div className="mcc-modal-header">
                    <h3>{title}</h3>
                    <button className="mcc-modal-close" type="button" onClick={onClose} disabled={busy}>×</button>
                </div>
                <div className="mcc-modal-body">
                    <p>{description}</p>
                    <label className="mcc-sudo-label" htmlFor="mcc-sudo-password">sudo password</label>
                    <input
                        id="mcc-sudo-password"
                        className="mcc-sudo-input"
                        type="password"
                        value={password}
                        onChange={(e) => setPassword(e.target.value)}
                        onKeyDown={(e) => { if (e.key === 'Enter') void submit(); }}
                        autoComplete="off"
                        autoFocus
                        disabled={busy}
                        placeholder="Enter sudo password"
                    />
                    <div className="mcc-sudo-hint">Used once for this request only; never stored or logged.</div>
                    {error && <div className="mcc-modal-error">{error}</div>}
                </div>
                <div className="mcc-modal-footer">
                    <button className="mcc-modal-btn mcc-modal-btn-cancel" type="button" onClick={onClose} disabled={busy}>
                        Cancel
                    </button>
                    <button className="mcc-modal-btn" type="button" onClick={() => void submit()} disabled={busy}>
                        {busy ? busyLabel : confirmLabel}
                    </button>
                </div>
            </div>
        </div>,
        document.body,
    );
}
