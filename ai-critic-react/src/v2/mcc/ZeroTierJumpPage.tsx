import { useEffect, useState } from 'react';
import {
    fetchZeroTierJumpStatus,
    runZeroTierJumpCheck,
    updateZeroTierJumpZones,
    zeroTierJumpCAURL,
    zeroTierJumpProfileURL,
    type ZeroTierJumpCheckResult,
    type ZeroTierJumpStatus,
} from '../../api/zerotierJump';
import { restartService, startService, stopService } from '../../api/services';
import './ZeroTierJumpPage.css';

const POLL_MS = 2000;

type ServerAction = 'start' | 'stop' | 'restart';

/** ZeroTierJumpPage is the detail view for the DoT + SNI iPhone jump service. */
export function ZeroTierJumpPage() {
    const [status, setStatus] = useState<ZeroTierJumpStatus | null>(null);
    const [error, setError] = useState<string | null>(null);
    const [setupOpen, setSetupOpen] = useState(false);
    const [busy, setBusy] = useState<ServerAction | null>(null);
    const [editingZones, setEditingZones] = useState(false);
    const [zonesText, setZonesText] = useState('');
    const [savingZones, setSavingZones] = useState(false);
    const [check, setCheck] = useState<ZeroTierJumpCheckResult | null>(null);
    const [checking, setChecking] = useState(false);

    const refresh = async () => {
        try {
            const next = await fetchZeroTierJumpStatus();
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
                const next = await fetchZeroTierJumpStatus();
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

    const runServerAction = async (action: ServerAction) => {
        if (busy) return;
        setBusy(action);
        setError(null);
        try {
            if (action === 'start') {
                await startService('sys-zerotier-jump');
            } else if (action === 'stop') {
                await stopService('sys-zerotier-jump');
            } else {
                await restartService('sys-zerotier-jump');
            }
            await refresh();
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setBusy(null);
        }
    };

    const beginEditZones = () => {
        setZonesText((status?.zones ?? []).join('\n'));
        setEditingZones(true);
    };

    const saveZones = async () => {
        if (savingZones) return;
        const zones = zonesText.split(/[\s,]+/).map((z) => z.trim().toLowerCase()).filter(Boolean);
        setSavingZones(true);
        setError(null);
        try {
            await updateZeroTierJumpZones(zones);
            await refresh();
            setEditingZones(false);
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setSavingZones(false);
        }
    };

    const runCheck = async () => {
        if (checking) return;
        setChecking(true);
        try {
            setCheck(await runZeroTierJumpCheck());
        } catch (err) {
            setError(err instanceof Error ? err.message : String(err));
        } finally {
            setChecking(false);
        }
    };

    const running = !!status?.running;
    const zones = status?.zones ?? [];
    const overlayIP = status?.overlayIp ?? '';
    const activity = status?.activity ?? [];
    const counters = status?.counters;

    return (
        <div className="mcc-ws-page">
            <div className="mcc-crumb"><span>Services</span><span className="mcc-crumb-sep">/</span><span>ZeroTier Jump</span></div>
            <div className="mcc-headerbar">
                <h2>ZeroTier Jump</h2>
                <span className={`mcc-pill ${running ? 'run' : 'stop'}`}>{running ? 'running' : 'stopped'}</span>
            </div>
            {error && <div className="mcc-svc-detail-error">{error}</div>}

            <div className="mcc-grid2">
                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>Status</div>
                    <div className="mcc-kv"><span className="k">Overlay IP</span><span className="mcc-mono">{overlayIP || '—'}</span></div>
                    <div className="mcc-kv"><span className="k">DoT</span><span>{listenerLabel(status?.dotAddr, running, ':853')}</span></div>
                    <div className="mcc-kv"><span className="k">SNI proxy</span><span>{listenerLabel(status?.sniAddr, running, ':443')}</span></div>
                    <div className="mcc-kv"><span className="k">Resolver</span><span className="mcc-mono">{status?.resolver || '—'}</span></div>
                </div>
                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>Certificate</div>
                    <div className="mcc-kv"><span className="k">Root CA</span><span>{formatDate(status?.certificates.rootExpires) || 'not generated'}</span></div>
                    <div className="mcc-kv"><span className="k">DoT leaf</span><span>{formatDate(status?.certificates.leafExpires) || 'not generated'}</span></div>
                    <div className="mcc-svc-detail-hint">
                        ServerName <span className="mcc-mono">{status?.serverName || 'dns.zt-jump.internal'}</span> · leaf rotates before expiry.
                    </div>
                </div>
            </div>

            {status?.lastError && (
                <div className="mcc-zt-warning">warning: {status.lastError}</div>
            )}

            <div className="mcc-grid2">
                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>Zones</div>
                    {!editingZones && (
                        <>
                            <div className="mcc-zone-list">
                                {zones.map((z) => <span key={z} className="mcc-zone-chip">{z}</span>)}
                            </div>
                            <div className="mcc-svc-detail-actions">
                                <button className="mcc-btn" type="button" onClick={beginEditZones}>Edit zones</button>
                            </div>
                        </>
                    )}
                    {editingZones && (
                        <>
                            <textarea
                                className="mcc-zt-textarea"
                                rows={8}
                                value={zonesText}
                                onChange={(e) => setZonesText(e.target.value)}
                                placeholder="one zone per line"
                                aria-label="Zones"
                            />
                            <div className="mcc-svc-detail-actions">
                                <button className="mcc-btn mcc-btn-primary" type="button" onClick={() => void saveZones()} disabled={savingZones}>
                                    {savingZones ? 'Saving…' : 'Save'}
                                </button>
                                <button className="mcc-btn" type="button" onClick={() => setEditingZones(false)} disabled={savingZones}>Cancel</button>
                            </div>
                            <div className="mcc-svc-detail-hint">Saving restarts a running Jump service so the new zones take effect.</div>
                        </>
                    )}
                    <div className="mcc-svc-detail-hint">Only these zones use DoT + SNI proxy; all other domains stay on the iPhone&apos;s normal DNS.</div>
                </div>
                <div className="mcc-card">
                    <div className="mcc-sect" style={{ marginTop: 0 }}>
                        Activity
                        {counters && <span className="mcc-conn-summary">{counters.dotQueries} DNS · {counters.sniConnections} SNI</span>}
                    </div>
                    {activity.length === 0 && <div className="mcc-empty">No queries or proxy connections yet.</div>}
                    {activity.length > 0 && (
                        <div className="mcc-zt-activity">
                            {activity.map((entry, i) => (
                                <div key={`${entry.time}-${i}`} className="mcc-zt-activity-row">
                                    <span className="mcc-zt-activity-kind">{entry.kind}</span>
                                    <span className="mcc-zt-activity-host">{entry.host || entry.detail || '—'}</span>
                                    <span className={entry.ok ? 'mcc-zt-activity-ok' : 'mcc-zt-activity-fail'}>{entry.ok ? 'ok' : 'failed'}</span>
                                </div>
                            ))}
                        </div>
                    )}
                    <div className="mcc-svc-detail-actions">
                        <button className="mcc-btn" type="button" onClick={() => void runCheck()} disabled={checking}>
                            {checking ? 'Checking…' : 'Run diagnostics'}
                        </button>
                    </div>
                    {check && (
                        <div className="mcc-zt-checks">
                            {check.checks.map((item) => (
                                <div key={item.name} className={item.ok ? 'mcc-zt-check ok' : 'mcc-zt-check fail'}>
                                    <span>[{item.ok ? 'ok' : 'fail'}] {item.name}</span>
                                    <span>{item.detail}</span>
                                </div>
                            ))}
                        </div>
                    )}
                </div>
            </div>

            <div className="mcc-card">
                <button
                    className="mcc-zt-collapse-header"
                    type="button"
                    aria-expanded={setupOpen}
                    onClick={() => setSetupOpen((open) => !open)}
                >
                    <span className="mcc-sect">iPhone setup</span>
                    <span className="mcc-zt-collapse-header-right">
                        <span className="mcc-zt-collapse-summary">Profile ready · CA + DoT · {zones.length} zones</span>
                        <span className="mcc-zt-chevron" aria-hidden="true">{setupOpen ? '▾' : '▸'}</span>
                    </span>
                </button>
                {setupOpen && (
                    <div className="mcc-zt-collapse-body">
                        <div className="mcc-download-row">
                            <div className="mcc-download-main">
                                <div className="mcc-download-title">Server for iPhone domains</div>
                                <div className="mcc-download-sub">
                                    DoT {listenerLabel(status?.dotAddr, running, ':853')} · SNI {listenerLabel(status?.sniAddr, running, ':443')} · {zones.length} zones · overlay {overlayIP || '—'}
                                </div>
                            </div>
                            <span className={`mcc-pill ${running ? 'run' : 'stop'}`}>{running ? 'running' : 'stopped'}</span>
                        </div>
                        <div className="mcc-zt-server-actions">
                            <button className="mcc-btn" type="button" disabled={!!busy || running} onClick={() => void runServerAction('start')}>
                                {busy === 'start' ? 'Starting…' : 'Start'}
                            </button>
                            <button className="mcc-btn mcc-btn-danger" type="button" disabled={!!busy || !running} onClick={() => void runServerAction('stop')}>
                                {busy === 'stop' ? 'Stopping…' : 'Stop'}
                            </button>
                            <button className="mcc-btn" type="button" disabled={!!busy} onClick={() => void runServerAction('restart')}>
                                {busy === 'restart' ? 'Restarting…' : 'Restart'}
                            </button>
                        </div>
                        <div className="mcc-svc-detail-hint">
                            Yes — this server (ZeroTier Jump) is required for iPhone domain DNS/proxy. To add another iPhone domain, edit Zones and Restart; no extra server is needed. Only TLS/SNI domains are supported.
                        </div>
                        {!overlayIP && <div className="mcc-zt-warning">No ZeroTier overlay IP yet. Join a network in ZeroTier Detail first.</div>}

                        <div className="mcc-download-group">
                            <div className="mcc-download-group-title">All-in-one · 1 profile (recommended)</div>
                            <div className="mcc-download-row">
                                <div className="mcc-download-main">
                                    <div className="mcc-download-title">zt-jump.mobileconfig</div>
                                    <div className="mcc-download-sub">ZT Jump CA + DoT DNS · {zones.length} zones · serverName {status?.serverName || 'dns.zt-jump.internal'}</div>
                                </div>
                                <a className="mcc-btn mcc-btn-primary" href={zeroTierJumpProfileURL('all-in-one')} download>Download profile</a>
                            </div>
                        </div>

                        <div className="mcc-download-group">
                            <div className="mcc-download-group-title">Separate downloads · install both</div>
                            <div className="mcc-download-row">
                                <div className="mcc-download-main">
                                    <div className="mcc-download-title">zt-jump-ca.crt</div>
                                    <div className="mcc-download-sub">Root CA certificate · expires {formatDate(status?.certificates.rootExpires) || 'not generated'}</div>
                                </div>
                                <a className="mcc-btn" href={zeroTierJumpCAURL()} download>Download CA certificate</a>
                            </div>
                            <div className="mcc-download-row">
                                <div className="mcc-download-main">
                                    <div className="mcc-download-title">zt-jump-dot.mobileconfig</div>
                                    <div className="mcc-download-sub">DoT DNS only · {zones.length} zones · serverName {status?.serverName || 'dns.zt-jump.internal'}</div>
                                </div>
                                <a className="mcc-btn" href={zeroTierJumpProfileURL('dot')} download>Download DoT profile</a>
                            </div>
                            <div className="mcc-svc-detail-hint">Separate mode: install the CA certificate first, then the DoT profile. The all-in-one profile embeds the CA for you.</div>
                        </div>

                        <ul className="connect-steps" style={{ marginTop: 10 }}>
                            <li><span className="who">1 · Install profile</span><code>Open the downloaded profile on the iPhone → Install Profile</code></li>
                            <li><span className="who">2 · Trust the CA</span><code>Settings → General → About → Certificate Trust Settings → enable ZT Jump CA</code></li>
                            <li><span className="who">3 · Safari</span><code>https://{zones[0] || '<zone domain>'}</code></li>
                            <li><span className="who">4 · remove when done</span><code>Settings → General → VPN &amp; Device Management → Remove Profile</code></li>
                        </ul>
                        <div className="mcc-svc-detail-hint">Do not set DNS in ZeroTier Central: iOS 26 requires this DoT profile. All traffic for listed zones goes through this Mac.</div>
                    </div>
                )}
            </div>
        </div>
    );
}

function listenerLabel(addr: string | undefined, running: boolean, fallback: string): string {
    if (!running) return 'stopped';
    if (!addr) return `${fallback} running`;
    const idx = addr.lastIndexOf(':');
    return `${idx >= 0 ? addr.slice(idx) : addr} running`;
}

function formatDate(value: string | undefined): string {
    if (!value) return '';
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return value;
    return d.toLocaleDateString('en-GB', { day: '2-digit', month: 'short', year: 'numeric' });
}
