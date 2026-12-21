export interface ZeroTierJumpCertificateStatus {
    rootPresent: boolean;
    leafPresent: boolean;
    rootExpires?: string;
    leafExpires?: string;
}

export interface ZeroTierJumpActivityEntry {
    time: string;
    kind: string;
    client?: string;
    host?: string;
    detail?: string;
    ok: boolean;
    error?: string;
}

export interface ZeroTierJumpCounters {
    dotQueries: number;
    sniConnections: number;
    rejected: number;
    forwarded: number;
}

export interface ZeroTierJumpStatus {
    running: boolean;
    overlayIp: string;
    dotAddr: string;
    sniAddr: string;
    resolver: string;
    serverName: string;
    zones: string[];
    autoStart: boolean;
    certificates: ZeroTierJumpCertificateStatus;
    activity: ZeroTierJumpActivityEntry[];
    counters: ZeroTierJumpCounters;
    startedAt?: string;
    lastError?: string;
}

export interface ZeroTierJumpConfig {
    overlayIp?: string;
    resolver: string;
    serverName: string;
    zones: string[];
    autoStart: boolean;
}

export interface ZeroTierJumpCheckItem {
    name: string;
    ok: boolean;
    detail?: string;
}

export interface ZeroTierJumpCheckResult {
    ok: boolean;
    checks: ZeroTierJumpCheckItem[];
}

async function jsonError(resp: Response): Promise<Error> {
    let msg = `${resp.status} ${resp.statusText}`;
    try {
        const body = await resp.json();
        if (body && typeof body.error === 'string') msg = body.error;
    } catch {
        /* keep status text */
    }
    return new Error(msg);
}

async function jsonResp<T>(resp: Response): Promise<T> {
    if (!resp.ok) throw await jsonError(resp);
    return resp.json() as Promise<T>;
}

export async function fetchZeroTierJumpStatus(): Promise<ZeroTierJumpStatus> {
    return jsonResp(await fetch('/api/zerotier/jump/status'));
}

export async function fetchZeroTierJumpConfig(): Promise<ZeroTierJumpConfig> {
    return jsonResp(await fetch('/api/zerotier/jump/config'));
}

export async function updateZeroTierJumpZones(zones: string[]): Promise<ZeroTierJumpConfig> {
    return jsonResp(await fetch('/api/zerotier/jump/zones', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ zones }),
    }));
}

export async function runZeroTierJumpCheck(): Promise<ZeroTierJumpCheckResult> {
    return jsonResp(await fetch('/api/zerotier/jump/check', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
    }));
}

export function zeroTierJumpProfileURL(mode: 'all-in-one' | 'ca' | 'dot' = 'all-in-one'): string {
    return `/api/zerotier/jump/profile.mobileconfig?mode=${encodeURIComponent(mode)}`;
}

export function zeroTierJumpCAURL(): string {
    return '/api/zerotier/jump/ca.crt';
}
