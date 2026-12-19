import { useCallback, useEffect, useState } from 'react';
import { fetchTunnelStatus, revokeTunnel, signTunnel, type TunnelStatus } from '../../api/tunnel';

const POLL_MS = 2000;

function formatSince(iso: string): string {
    if (!iso) return '-';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toISOString().slice(11, 19) + ' UTC';
}

/** TunnelPage is the sub-page detail for the Tunnel Service system service. */
export function TunnelPage() {
    const [status, setStatus] = useState<TunnelStatus | null>(null);
    const [error, setError] = useState<string | null>(null);
    const [copied, setCopied] = useState<string | null>(null);
    const [busy, setBusy] = useState(false);

    const refresh = useCallback(async () => {
        try {
            setStatus(await fetchTunnelStatus());
            setError(null);
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        }
    }, []);

    useEffect(() => {
        void refresh();
        const timer = window.setInterval(() => { void refresh(); }, POLL_MS);
        return () => window.clearInterval(timer);
    }, [refresh]);

    const sign = async () => {
        setBusy(true);
        try {
            await signTunnel({});
            await refresh();
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setBusy(false);
        }
    };

    const revokeAll = async () => {
        setBusy(true);
        try {
            await revokeTunnel();
            await refresh();
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setBusy(false);
        }
    };

    const copy = async (url: string) => {
        try {
            await navigator.clipboard.writeText(url);
            setCopied(url);
            window.setTimeout(() => setCopied((cur) => (cur === url ? null : cur)), 1500);
        } catch {
            /* clipboard may be blocked */
        }
    };

    const tokens = status?.tokens ?? [];
    const peers = status?.peers ?? [];

    return (
        <div className="mcc-ws-page">
            <div className="mcc-crumb"><span>Services</span><span className="mcc-crumb-sep">/</span><span>Tunnel Service</span></div>
            <div className="mcc-headerbar">
                <h2>Tunnel Service</h2>
                <span className={`mcc-pill ${status?.running ? 'run' : 'stop'}`}>
                    {status?.running ? 'running' : 'stopped'}
                </span>
            </div>
            {error && <div className="mcc-svc-detail-error">{error}</div>}

            <div className="mcc-grid2">
                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>Status</div>
                    <div className="mcc-kv"><span className="k">Endpoint</span><span className="mcc-mono">{status?.endpoint ?? '/api/tunnel/register'}</span></div>
                    <div className="mcc-kv"><span className="k">Gates</span><span>fingerprint · token</span></div>
                    <div className="mcc-kv"><span className="k">Peers</span><span>{peers.length} connected</span></div>
                </div>

                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>Signed URL</div>
                    {tokens.length === 0 && (
                        <div className="mcc-ports-empty">No signed URL yet.</div>
                    )}
                    {tokens.map((tok) => (
                        <div key={tok.id}>
                            {tok.url && (
                                <div className="mcc-kv">
                                    <span className="k">URL</span>
                                    <span className="mcc-mono" style={{ overflowWrap: 'anywhere' }}>{tok.url}</span>
                                </div>
                            )}
                            <div className="mcc-kv"><span className="k">Expires</span><span>{tok.expiresAt || 'never'}</span></div>
                            {tok.name && <div className="mcc-kv"><span className="k">Name</span><span>{tok.name}</span></div>}
                        </div>
                    ))}
                    <div className="mcc-svc-detail-actions">
                        {tokens.length === 0
                            ? <button className="mcc-btn mcc-btn-primary" onClick={() => void sign()} disabled={busy}>Sign</button>
                            : (
                                <>
                                    {tokens[0].url && (
                                        <button className="mcc-btn" onClick={() => void copy(tokens[0].url as string)}>
                                            {copied === tokens[0].url ? 'Copied' : 'Copy'}
                                        </button>
                                    )}
                                    <button className="mcc-btn" onClick={() => void sign()} disabled={busy}>Rotate</button>
                                    <button className="mcc-btn mcc-btn-danger" onClick={() => void revokeAll()} disabled={busy}>Revoke</button>
                                </>
                            )}
                    </div>
                    <div className="mcc-svc-detail-hint">
                        Clients must send X-Ai-Critic-Client-Fingerprint; a stale or malformed header returns 403 Forbidden.
                    </div>
                </div>
            </div>

            <div className="mcc-grid2">
                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>
                        Peers
                        <span className="mcc-conn-summary">{peers.length ? `${peers.length} connected` : ''}</span>
                    </div>
                    {peers.length === 0 && <div className="mcc-ports-empty">No peers connected.</div>}
                    {peers.length > 0 && (
                        <table className="mcc-conn-table">
                            <thead>
                                <tr><th>Peer</th><th>State</th><th>Remote</th><th>Since</th></tr>
                            </thead>
                            <tbody>
                                {peers.map((p) => (
                                    <tr key={p.name}>
                                        <td>{p.name}</td>
                                        <td>{p.state}</td>
                                        <td className="mcc-mono">{p.host || p.remoteAddr || '-'}</td>
                                        <td className="mcc-mono">{formatSince(p.connectedAt)}</td>
                                    </tr>
                                ))}
                            </tbody>
                        </table>
                    )}
                </div>
                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>Connect a client</div>
                    <div className="mcc-kv"><span className="k">This server</span><span className="mcc-mono">service --sys tunnel sign</span></div>
                    <div className="mcc-kv"><span className="k">Peer</span><span className="mcc-mono">service --sys tunnel register --name NAME &lt;url&gt;</span></div>
                    <div className="mcc-kv"><span className="k">Through tunnel</span><span className="mcc-mono">--tunnel NAME exec &lt;cmd&gt;</span></div>
                </div>
            </div>
        </div>
    );
}
