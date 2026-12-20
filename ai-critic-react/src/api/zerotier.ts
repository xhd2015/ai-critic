import { consumeSSEStream } from './sse';

export type ZeroTierAccess = 'locked' | 'ready' | string;

export interface ZeroTierDaemon {
    running: boolean;
    online?: boolean;
    version?: string;
    nodeId?: string;
    port?: number;
    tcpFallback?: boolean;
    autoStart: boolean;
}

export interface ZeroTierNetwork {
    id: string;
    name?: string;
    status?: string;
    type?: string;
    assignments: string[];
    interface?: string;
    allowDNS: boolean;
    dnsServers?: string[];
    peerCount?: number;
}

export interface ZeroTierPeer {
    id: string;
    role?: string;
    path?: string;
    latencyMs?: number;
    version?: string;
}

export interface ZeroTierStatus {
    installed: boolean;
    access: ZeroTierAccess;
    tokenMasked?: string;
    daemon: ZeroTierDaemon;
    networks: ZeroTierNetwork[];
    peers: ZeroTierPeer[];
    lastError?: string;
}

export interface ZeroTierAccessResponse {
    access: ZeroTierAccess;
    tokenMasked?: string;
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

export async function fetchZeroTierStatus(): Promise<ZeroTierStatus> {
    return jsonResp(await fetch('/api/zerotier/status'));
}

export async function unlockZeroTierToken(password: string): Promise<ZeroTierAccessResponse> {
    return jsonResp(await fetch('/api/zerotier/access', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password }),
    }));
}

export async function leaveZeroTierNetwork(networkId: string): Promise<void> {
    await jsonResp(await fetch('/api/zerotier/leave', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ networkId }),
    }));
}

export interface ZeroTierJoinResult {
    networkId: string;
    status: string;
    ip: string;
    assignments: string[];
}

export async function joinZeroTierNetwork(
    networkId: string,
    waitSeconds: number,
    onProgress?: (status: string, detail?: string) => void,
): Promise<ZeroTierJoinResult> {
    const resp = await fetch('/api/zerotier/join/stream', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
        body: JSON.stringify({ networkId, waitSeconds }),
    });
    if (!resp.ok) throw await jsonError(resp);
    const doneRef: { value: Record<string, unknown> | null } = { value: null };
    let errorMsg: string | null = null;
    const gotDone = await consumeSSEStream(resp, {
        onLog: () => {},
        onError: (line) => { errorMsg = line.text; },
        onDone: (_msg, data) => { doneRef.value = data; },
        onCustom: (data) => {
            if (data.type === 'progress') {
                onProgress?.(String(data.status ?? ''), data.detail ? String(data.detail) : undefined);
            }
        },
    });
    if (errorMsg) throw new Error(errorMsg);
    if (!gotDone) throw new Error('join stream ended without completion event');
    const data = doneRef.value ?? {};
    return {
        networkId: String(data['networkId'] ?? networkId),
        status: String(data['status'] ?? ''),
        ip: String(data['ip'] ?? ''),
        assignments: Array.isArray(data['assignments']) ? (data['assignments'] as unknown[]).map(String) : [],
    };
}

export type ZeroTierDaemonAction = 'start' | 'stop' | 'restart' | 'enable-autostart' | 'disable-autostart';

export async function runZeroTierDaemonAction(action: ZeroTierDaemonAction, password: string): Promise<void> {
    const resp = await fetch('/api/zerotier/daemon/stream', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
        body: JSON.stringify({ action, password }),
    });
    if (!resp.ok) throw await jsonError(resp);
    let errorMsg: string | null = null;
    const gotDone = await consumeSSEStream(resp, {
        onLog: () => {},
        onError: (line) => { errorMsg = line.text; },
        onDone: () => {},
    });
    if (errorMsg) throw new Error(errorMsg);
    if (!gotDone) throw new Error('daemon stream ended without completion event');
}
