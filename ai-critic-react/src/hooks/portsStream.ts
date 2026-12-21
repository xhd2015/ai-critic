import type { PortForwardData, LocalPortInfo } from '../api/ports';

/**
 * One EventSource for both port sections.
 *
 * Two permanent streams cost the page a third of the browser's six HTTP/1.1
 * connections per origin. Over the Cloudflare tunnel that is invisible (the
 * edge speaks h2, so the page multiplexes), but a phone reaching the origin
 * directly over ZeroTier gets HTTP/1.1: the two streams held two of six slots
 * and the remaining requests queued behind them, which measured 200-500ms of
 * avoidable wait per request at ~160ms RTT.
 *
 * The server sends each section independently, so a forward change does not
 * resend the local port list (that one comes from an lsof scan).
 */

export interface PortsStreamSnapshot {
    /** Managed port forwards, present only when this section changed. */
    forwards?: PortForwardData[];
    /** Local listening ports, present only when this section changed. */
    local?: LocalPortInfo[];
    /** Why the local scan failed, e.g. lsof is missing. */
    localError?: string;
    /** The local scan failure is permanent; stop expecting data. */
    localFatal?: boolean;
}

type Listener = (snapshot: PortsStreamSnapshot) => void;

const STREAM_URL = '/api/ports/stream';

let source: EventSource | null = null;
let retryTimer: ReturnType<typeof setTimeout> | null = null;
let retryDelay = 1000;
const listeners = new Set<Listener>();

function dispatch(snapshot: PortsStreamSnapshot) {
    for (const listener of listeners) listener(snapshot);
}

function connect() {
    if (source || typeof EventSource === 'undefined') return;
    const es = new EventSource(STREAM_URL);
    source = es;

    es.onmessage = event => {
        try {
            dispatch(JSON.parse(event.data) as PortsStreamSnapshot);
            retryDelay = 1000;
        } catch {
            // A malformed frame must not tear the stream down.
        }
    };

    es.onerror = () => {
        // EventSource reconnects on its own, but it also retries a 401 forever
        // and holds the slot while doing it. Take over the retry so the delay
        // backs off and the connection is released between attempts.
        es.close();
        source = null;
        if (listeners.size === 0 || retryTimer !== null) return;
        retryTimer = setTimeout(() => {
            retryTimer = null;
            connect();
        }, retryDelay);
        retryDelay = Math.min(retryDelay * 2, 30000);
    };
}

/** Subscribe to the shared port stream. Returns an unsubscribe function. */
export function subscribePortsStream(listener: Listener): () => void {
    listeners.add(listener);
    connect();
    return () => {
        listeners.delete(listener);
        if (listeners.size > 0) return;
        // Last subscriber left: release the connection and any pending retry so
        // an unmounted page does not keep an HTTP/1.1 slot open.
        source?.close();
        source = null;
        if (retryTimer !== null) {
            clearTimeout(retryTimer);
            retryTimer = null;
        }
        retryDelay = 1000;
    };
}

/** Test seam: how many subscribers currently share the connection. */
export function portsStreamListenerCount(): number {
    return listeners.size;
}
