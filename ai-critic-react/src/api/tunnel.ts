/**
 * API client for the Tunnel Service (system service sys-tunnel): signed
 * register URLs, connected peers, and signing/revoking tokens. Endpoints live
 * in server/tunnel/api.go.
 */

export interface TunnelTokenStatus {
    id: string;
    name?: string;
    createdAt: string;
    expiresAt?: string;
    url?: string;
}

export interface TunnelPeerStatus {
    name: string;
    state: string;
    connectedAt: string;
    connected: boolean;
    host?: string;
    version?: string;
    remoteAddr?: string;
}

export interface TunnelStatus {
    running: boolean;
    autoStart: boolean;
    endpoint: string;
    tokens: TunnelTokenStatus[];
    peers: TunnelPeerStatus[];
}

export interface TunnelSignRequest {
    name?: string;
    ttl_seconds?: number;
    base_url?: string;
    keep?: boolean;
}

export interface TunnelSignResponse {
    id: string;
    token: string;
    url: string;
    name?: string;
    createdAt: string;
    expiresAt?: string;
}

async function jsonResp<T>(resp: Response): Promise<T> {
    if (!resp.ok) {
        let msg = `${resp.status}`;
        try {
            const body = await resp.json();
            if (body && typeof body.error === 'string') msg = body.error;
        } catch {
            /* keep status text */
        }
        throw new Error(msg);
    }
    return resp.json() as Promise<T>;
}

export async function fetchTunnelStatus(): Promise<TunnelStatus> {
    return jsonResp(await fetch('/api/tunnel/status'));
}

export async function signTunnel(req: TunnelSignRequest = {}): Promise<TunnelSignResponse> {
    return jsonResp(await fetch('/api/tunnel/sign', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(req),
    }));
}

export async function revokeTunnel(id = ''): Promise<void> {
    await jsonResp(await fetch('/api/tunnel/revoke', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id }),
    }));
}
