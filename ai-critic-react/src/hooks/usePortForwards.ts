import { useState, useEffect } from 'react';
import { useCurrent } from './useCurrent';
import { subscribePortsStream } from './portsStream';
import {
    fetchProviders as apiFetchProviders,
    addPort as apiAddPort,
    removePort as apiRemovePort,
} from '../api/ports';
import type { ProviderInfo as ApiProviderInfo, AddPortRequest, OriginTarget, PortForwardData } from '../api/ports';

// Port forward status
export const PortStatuses = {
    Active: 'active',
    Connecting: 'connecting',
    Error: 'error',
    Stopped: 'stopped',
} as const;

export type PortStatus = typeof PortStatuses[keyof typeof PortStatuses];

// Tunnel providers
export const TunnelProviders = {
    Localtunnel: 'localtunnel',
    CloudflareQuick: 'cloudflare_quick',
    CloudflareTunnel: 'cloudflare_tunnel',
    CloudflareOwned: 'cloudflare_owned',
} as const;

export type TunnelProvider = typeof TunnelProviders[keyof typeof TunnelProviders];

// Port forward type matching the backend API
export type PortForwardType = 'port_forward' | 'domain' | 'exposed_url' | 'opencode' | 'extra';

export interface PortForward {
    id?: string;
    target?: OriginTarget;
    localPort: number;
    label: string;
    publicUrl: string;
    status: PortStatus;
    provider: TunnelProvider;
    error?: string;
    bootstrap?: boolean; // true if started during server bootstrap (e.g., domain tunnels)
    type?: PortForwardType; // source type
    auth?: {
        required?: boolean;
        ephemeral?: boolean;
        tokenMode?: string;
        user?: string;
    };
}

export type ProviderInfo = ApiProviderInfo;

export interface UsePortForwardsReturn {
    ports: PortForward[];
    providers: ProviderInfo[];
    loading: boolean;
    error: string | null;
    addPort: (req: AddPortRequest) => Promise<PortForwardData>;
    removePort: (port: number | string) => Promise<void>;
}

export function usePortForwards(): UsePortForwardsReturn {
    const [ports, setPorts] = useState<PortForward[]>([]);
    const [providers, setProviders] = useState<ProviderInfo[]>([]);
    const [loading, setLoading] = useState(true);
    const [error, setError] = useState<string | null>(null);
    const portsRef = useCurrent(ports);

    // Fetch available providers once on mount
    useEffect(() => {
        apiFetchProviders()
            .then((data) => setProviders(data))
            .catch(() => { /* ignore provider fetch errors */ });
    }, []);

    // Ports arrive on the shared stream (see portsStream.ts): one connection for
    // both port sections instead of two, so a direct HTTP/1.1 client keeps its
    // connection slots for the page's own requests.
    useEffect(() => subscribePortsStream(snapshot => {
        if (!snapshot.forwards) return;
        // The stream carries the API document; the view model narrows the
        // status/provider strings the same way the previous SSE parse did.
        setPorts(snapshot.forwards as unknown as PortForward[]);
        setError(null);
        setLoading(false);
    }), []);

    const addPort = async (req: AddPortRequest) => {
        // SSE will push the update; return diagnostics to the form immediately.
        return apiAddPort(req);
    };

    const removePort = async (port: number | string) => {
        await apiRemovePort(port);
        // Optimistic update - remove from local state immediately; SSE will confirm
        setPorts(portsRef.current.filter(p => typeof port === 'string' ? p.id !== port : p.localPort !== port));
    };

    return {
        ports,
        providers,
        loading,
        error,
        addPort,
        removePort,
    };
}
