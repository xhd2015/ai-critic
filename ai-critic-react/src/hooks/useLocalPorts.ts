import { useState, useEffect } from 'react';
import type { LocalPortInfo } from '../api/ports';
import { subscribePortsStream } from './portsStream';

export interface UseLocalPortsReturn {
    ports: LocalPortInfo[];
    loading: boolean;
    error: string | null;
}

/** Local listening ports, fed by the shared port stream (see portsStream.ts). */
export function useLocalPorts(): UseLocalPortsReturn {
    const [ports, setPorts] = useState<LocalPortInfo[]>([]);
    const [loading, setLoading] = useState(true);
    const [error, setError] = useState<string | null>(null);

    useEffect(() => subscribePortsStream(snapshot => {
        if (snapshot.localFatal || snapshot.localError) {
            setError(snapshot.localError ?? 'Failed to scan local ports');
            setLoading(false);
            return;
        }
        if (snapshot.local) {
            setPorts(snapshot.local);
            setError(null);
            setLoading(false);
        }
    }), []);

    return { ports, loading, error };
}
