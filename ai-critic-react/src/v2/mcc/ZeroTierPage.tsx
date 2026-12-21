import { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
    fetchZeroTierStatus,
    joinZeroTierNetwork,
    leaveZeroTierNetwork,
    unlockZeroTierToken,
    type ZeroTierNetwork,
    type ZeroTierStatus,
} from '../../api/zerotier';
import { SudoPasswordModal } from './SudoPasswordModal';
import './ZeroTierPage.css';

const POLL_MS = 2000;

function bareIP(cidr: string): string {
    const slash = cidr.indexOf('/');
    return slash >= 0 ? cidr.slice(0, slash) : cidr;
}

function firstIP(networks: ZeroTierNetwork[] | undefined): string {
    for (const nw of networks ?? []) {
        if (nw.assignments && nw.assignments.length > 0) return bareIP(nw.assignments[0]);
    }
    return '';
}

/** ZeroTierPage is the detail view for the ZeroTier system service. */
export function ZeroTierPage() {
    const navigate = useNavigate();
    const [status, setStatus] = useState<ZeroTierStatus | null>(null);
    const [error, setError] = useState<string | null>(null);
    const [networkID, setNetworkID] = useState('');
    const [busy, setBusy] = useState(false);
    const [joinMessage, setJoinMessage] = useState<string | null>(null);
    const [copied, setCopied] = useState<string | null>(null);
    const [unlockOpen, setUnlockOpen] = useState(false);

    const refresh = async () => {
        try {
            const next = await fetchZeroTierStatus();
            setStatus(next);
            setError(null);
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        }
    };

    useEffect(() => {
        let cancelled = false;
        const tick = async () => {
            try {
                const next = await fetchZeroTierStatus();
                if (cancelled) return;
                setStatus(next);
                setError(null);
            } catch (err) {
                if (cancelled) return;
                setError(err instanceof Error ? err.message : String(err));
            }
        };
        void tick();
        const timer = window.setInterval(() => { void tick(); }, POLL_MS);
        return () => {
            cancelled = true;
            window.clearInterval(timer);
        };
    }, []);

    const join = async () => {
        const id = networkID.trim();
        if (!id || busy) return;
        setBusy(true);
        setJoinMessage(null);
        try {
            const result = await joinZeroTierNetwork(id, 30, (st, detail) => {
                setJoinMessage(detail ? `${st}: ${detail}` : st);
            });
            if (result.status === 'OK' && result.ip) {
                setJoinMessage(`joined ${result.networkId} · ${result.ip}`);
                setNetworkID('');
            } else if (result.status === 'ACCESS_DENIED') {
                setJoinMessage('joined; authorize this node in ZeroTier Central');
            } else {
                setJoinMessage(`joined; status ${result.status || 'pending'}`);
            }
            await refresh();
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setBusy(false);
        }
    };

    const leave = async (id: string) => {
        if (busy) return;
        setBusy(true);
        try {
            await leaveZeroTierNetwork(id);
            await refresh();
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setBusy(false);
        }
    };

    const copy = async (text: string) => {
        try {
            await navigator.clipboard.writeText(text);
            setCopied(text);
            window.setTimeout(() => setCopied((cur) => (cur === text ? null : cur)), 1500);
        } catch {
            /* clipboard may be blocked */
        }
    };

    const networks = status?.networks ?? [];
    const peers = status?.peers ?? [];
    const running = !!status?.installed && !!status?.daemon.running;
    const ip = firstIP(networks);

    return (
        <div className="mcc-ws-page">
            <div className="mcc-crumb"><span>Services</span><span className="mcc-crumb-sep">/</span><span>ZeroTier</span></div>
            <div className="mcc-headerbar">
                <h2>ZeroTier</h2>
                <span className={`mcc-pill ${running ? 'run' : 'stop'}`}>
                    {running ? 'running' : 'stopped'}
                </span>
            </div>
            {error && <div className="mcc-svc-detail-error">{error}</div>}

            {status && !status.installed && (
                <div className="mcc-card" style={{ marginBottom: 12 }}>
                    <div className="mcc-sect" style={{ marginTop: 0 }}>ZeroTier</div>
                    <div className="mcc-empty">ZeroTier is not installed on this host.</div>
                </div>
            )}

            {status && status.installed && (
                <>
                    <div className="mcc-grid2">
                        <div className="mcc-card">
                            <div className="mcc-sect" style={{ marginTop: 0 }}>Status</div>
                            <div className="mcc-kv"><span className="k">Node ID</span><span className="mcc-mono">{status.daemon.nodeId || '—'}</span></div>
                            <div className="mcc-kv"><span className="k">Version</span><span className="mcc-mono">{status.daemon.version || '—'}</span></div>
                            <div className="mcc-kv"><span className="k">Daemon</span><span>{status.daemon.running ? 'running' : 'stopped'}</span></div>
                            <div className="mcc-kv"><span className="k">Auto-start</span><span>{status.daemon.autoStart ? 'on' : 'off'}</span></div>
                        </div>
                        <div className="mcc-card">
                            <div className="mcc-sect" style={{ marginTop: 0 }}>Access</div>
                            {status.access === 'ready' ? (
                                <>
                                    <div className="mcc-kv"><span className="k">Token</span><span className="mcc-mono">{status.tokenMasked || '••••'}</span></div>
                                    <div className="mcc-kv"><span className="k">Source</span><span>memory only</span></div>
                                    <div className="mcc-kv"><span className="k">Network API</span><span className="mcc-mono">127.0.0.1:{status.daemon.port || 9993}</span></div>
                                    <div className="mcc-svc-detail-hint">Server-masked token; the full value never reaches the browser.</div>
                                </>
                            ) : (
                                <>
                                    <div className="mcc-kv"><span className="k">Token</span><span>locked</span></div>
                                    <div className="mcc-kv"><span className="k">Network API</span><span className="mcc-mono">127.0.0.1:{status.daemon.port || 9993}</span></div>
                                    <div className="mcc-svc-detail-hint">The token is read only when you click Unlock token.</div>
                                    <div className="mcc-svc-detail-actions">
                                        <button className="mcc-btn mcc-btn-primary" type="button" onClick={() => setUnlockOpen(true)}>Unlock token</button>
                                    </div>
                                </>
                            )}
                        </div>
                    </div>

                    {status.lastError && (
                        <div className="mcc-zt-warning">warning: {status.lastError}</div>
                    )}

                    <div className="mcc-grid2">
                        <div className="mcc-card">
                            <div className="mcc-sect" style={{ marginTop: 0 }}>Network</div>
                            {networks.length === 0 && (
                                <>
                                    <div className="mcc-empty">No network joined.</div>
                                    <input
                                        className="mcc-zt-input"
                                        type="text"
                                        placeholder="16-hex network ID"
                                        aria-label="Network ID"
                                        value={networkID}
                                        onChange={(e) => setNetworkID(e.target.value)}
                                        onKeyDown={(e) => { if (e.key === 'Enter') void join(); }}
                                        disabled={busy}
                                    />
                                    <div className="mcc-svc-detail-actions">
                                        <button className="mcc-btn mcc-btn-primary" type="button" onClick={() => void join()} disabled={busy || !networkID.trim()}>
                                            {busy ? 'Joining…' : 'Join'}
                                        </button>
                                    </div>
                                    <div className="mcc-svc-detail-hint">Joining assigns an overlay IP only; DNS servers and routes are not changed.</div>
                                </>
                            )}
                            {networks.map((nw) => (
                                <div key={nw.id} className="mcc-zt-network">
                                    <div className="mcc-kv"><span className="k">Network</span><span className="mcc-mono">{nw.id}</span></div>
                                    <div className="mcc-kv"><span className="k">Status</span><span>{nw.status || '—'}</span></div>
                                    <div className="mcc-kv"><span className="k">Managed IP</span><span className="mcc-mono">{nw.assignments.length ? nw.assignments.join(', ') : '—'}</span></div>
                                    <div className="mcc-kv"><span className="k">Interface</span><span className="mcc-mono">{nw.interface || '—'}</span></div>
                                    <div className="mcc-kv"><span className="k">Managed DNS</span><span>{nw.allowDNS ? 'on' : 'off (phase 1)'}</span></div>
                                    {(nw.dnsServers ?? []).length > 0 && (
                                        <div className="mcc-zt-warning">
                                            Network advertises DNS server {nw.dnsServers?.join(', ')}; phase 1 ignores it and does not generate an iPhone DNS profile.
                                        </div>
                                    )}
                                    <div className="mcc-svc-detail-actions">
                                        <button className="mcc-btn" type="button" onClick={() => void copy(nw.id)}>
                                            {copied === nw.id ? 'Copied' : 'Copy network ID'}
                                        </button>
                                        <button className="mcc-btn mcc-btn-danger" type="button" onClick={() => void leave(nw.id)} disabled={busy}>Leave</button>
                                    </div>
                                </div>
                            ))}
                            {joinMessage && <div className="mcc-svc-detail-hint">{joinMessage}</div>}
                        </div>

                        <div className="mcc-card">
                            <div className="mcc-sect" style={{ marginTop: 0 }}>Peers</div>
                            {peers.length === 0 && <div className="mcc-empty">No peers connected.</div>}
                            {peers.length > 0 && (
                                <table className="mcc-conn-table">
                                    <thead>
                                        <tr><th>Peer</th><th>Role</th><th>Path</th><th>Latency</th></tr>
                                    </thead>
                                    <tbody>
                                        {peers.map((p) => (
                                            <tr key={p.id}>
                                                <td className="mcc-mono">{p.id}</td>
                                                <td>{p.role || '—'}</td>
                                                <td>{p.path || '—'}</td>
                                                <td className="mcc-mono">{p.latencyMs ? `${p.latencyMs} ms` : '—'}</td>
                                            </tr>
                                        ))}
                                    </tbody>
                                </table>
                            )}
                            <div className="mcc-svc-detail-hint">RELAY means TCP fallback; throughput is lower but connectivity still works.</div>
                        </div>
                    </div>

                    <div className="mcc-card" style={{ marginBottom: 12 }}>
                        <div className="mcc-sect" style={{ marginTop: 0 }}>iPhone DNS &amp; Proxy</div>
                        <div className="mcc-svc-detail-hint">Run ZeroTier Jump to resolve and proxy the listed zones for the iPhone (DoT + SNI).</div>
                        <div className="mcc-svc-detail-actions">
                            <button className="mcc-btn mcc-btn-primary" type="button" onClick={() => navigate('../zerotier-jump')}>Open ZeroTier Jump</button>
                        </div>
                    </div>

                    <div className="mcc-card">
                        <div className="mcc-sect" style={{ marginTop: 0 }}>Connect an iPhone</div>
                        <ul className="connect-steps">
                            <li><span className="who">1 · iPhone</span><code>Install ZeroTier One from the App Store</code></li>
                            <li><span className="who">2 · network</span><code>{networks[0]?.id || '<network ID>'}</code></li>
                            <li><span className="who">3 · authorize</span><code>ZeroTier Central → Members → Authorized</code></li>
                            <li><span className="who">4 · Safari</span><code>http://{ip || '<this host\'s overlay IP>'}:23712/ping</code></li>
                        </ul>
                        <div className="mcc-svc-detail-hint">IP-only in this phase. No DNS profile is generated.</div>
                    </div>
                </>
            )}

            {unlockOpen && (
                <SudoPasswordModal
                    title="Unlock ZeroTier token"
                    description="ai-critic needs authtoken.secret to read ZeroTier status. Enter your sudo password once; it is used for this request only."
                    confirmLabel="Unlock"
                    onSubmit={async (password) => {
                        await unlockZeroTierToken(password);
                        await refresh();
                    }}
                    onClose={() => setUnlockOpen(false)}
                />
            )}
        </div>
    );
}
