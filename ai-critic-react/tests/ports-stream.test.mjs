import assert from 'node:assert/strict';
import { test } from 'node:test';

// The module under test holds module-level state (one EventSource for the whole
// page), so each test imports a fresh copy via a cache-busting query string.
let generation = 0;
async function freshModule() {
    generation += 1;
    return import(`../src/hooks/portsStream.ts?gen=${generation}`);
}

/** Minimal EventSource stand-in that records construction and close calls. */
class FakeEventSource {
    static instances = [];
    static URLS = [];
    constructor(url) {
        this.url = url;
        this.closed = false;
        this.onmessage = null;
        this.onerror = null;
        FakeEventSource.instances.push(this);
        FakeEventSource.URLS.push(url);
    }
    close() { this.closed = true; }
    emit(payload) { this.onmessage?.({ data: JSON.stringify(payload) }); }
    fail() { this.onerror?.({}); }
}

function reset() {
    FakeEventSource.instances = [];
    FakeEventSource.URLS = [];
    globalThis.EventSource = FakeEventSource;
}

// Two permanent streams consumed two of the browser's six HTTP/1.1 slots per
// origin. Over h2 that is invisible, but a phone on ZeroTier speaks HTTP/1.1 to
// the origin and the rest of the page queued behind them.
test('both port sections ride one EventSource', async () => {
    reset();
    const { subscribePortsStream } = await freshModule();

    const seenA = [];
    const seenB = [];
    const offA = subscribePortsStream(s => seenA.push(s));
    const offB = subscribePortsStream(s => seenB.push(s));

    assert.equal(FakeEventSource.URLS.length, 1, 'a single connection serves every subscriber');
    assert.equal(FakeEventSource.URLS[0], '/api/ports/stream');

    // One frame carrying both sections reaches both subscribers.
    FakeEventSource.instances[0].emit({ forwards: [{ localPort: 8422 }], local: [{ port: 8422 }] });
    assert.equal(seenA.length, 1);
    assert.equal(seenB.length, 1);
    assert.equal(seenA[0].forwards[0].localPort, 8422);
    assert.equal(seenB[0].local[0].port, 8422);

    offA();
    offB();
});

test('one section changing does not require the other to be present', async () => {
    reset();
    const { subscribePortsStream } = await freshModule();
    const frames = [];
    const off = subscribePortsStream(s => frames.push(s));

    const es = FakeEventSource.instances[0];
    es.emit({ forwards: [{ localPort: 1 }] });
    es.emit({ local: [{ port: 2 }] });
    assert.equal(frames.length, 2);
    assert.ok(frames[0].forwards && frames[0].local === undefined);
    assert.ok(frames[1].local && frames[1].forwards === undefined);

    off();
});

test('the connection is released when the last subscriber unmounts', async () => {
    reset();
    const { subscribePortsStream, portsStreamListenerCount } = await freshModule();
    const offA = subscribePortsStream(() => {});
    const offB = subscribePortsStream(() => {});
    const es = FakeEventSource.instances[0];

    assert.equal(portsStreamListenerCount(), 2);
    offA();
    assert.equal(es.closed, false, 'a remaining subscriber keeps the stream open');
    offB();
    assert.equal(es.closed, true, 'the last unsubscribe must free the HTTP/1.1 slot');
    assert.equal(portsStreamListenerCount(), 0);
});

test('a dropped stream reconnects with backoff and only once', async t => {
    reset();
    t.mock.timers.enable({ apis: ['setTimeout'] });
    const { subscribePortsStream } = await freshModule();
    const off = subscribePortsStream(() => {});

    assert.equal(FakeEventSource.URLS.length, 1);
    FakeEventSource.instances[0].fail();
    t.mock.timers.tick(1000);
    assert.equal(FakeEventSource.URLS.length, 2, 'reconnects after the first backoff');

    // A second failure doubles the delay: 1000 -> 2000.
    FakeEventSource.instances[0].fail();
    t.mock.timers.tick(1999);
    assert.equal(FakeEventSource.URLS.length, 2, 'honours the doubled delay');
    t.mock.timers.tick(1);
    assert.equal(FakeEventSource.URLS.length, 3);

    off();
});

test('malformed frames do not tear the stream down', async () => {
    reset();
    const { subscribePortsStream } = await freshModule();
    const frames = [];
    const off = subscribePortsStream(s => frames.push(s));

    const es = FakeEventSource.instances[0];
    // Bypass JSON.stringify to send something unparseable.
    es.onmessage({ data: '{not json' });
    assert.equal(frames.length, 0);
    assert.equal(es.closed, false);
    es.emit({ local: [{ port: 3 }] });
    assert.equal(frames.length, 1);

    off();
});

test('a fatal local-scan failure is surfaced, not silently dropped', async () => {
    reset();
    const { subscribePortsStream } = await freshModule();
    const frames = [];
    const off = subscribePortsStream(s => frames.push(s));

    FakeEventSource.instances[0].emit({ localError: 'lsof not found', localFatal: true });
    assert.equal(frames.length, 1);
    assert.equal(frames[0].localFatal, true);
    assert.equal(frames[0].localError, 'lsof not found');

    off();
});
