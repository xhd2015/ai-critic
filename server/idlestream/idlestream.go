// Package idlestream turns the write deadline of a streaming response into an
// idle deadline: as long as the handler — or the process behind it — keeps
// writing, the connection stays open; only a response that writes nothing for
// the whole window is given up on.
//
// It also fills the silent gaps of a Server-Sent Events stream with a keepalive
// frame, so "the work is still running" is visible as activity on the wire (and
// through proxies with their own idle timeouts) even when the work has nothing to
// say for minutes.
package idlestream

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Defaults for the server's own wiring.
const (
	// IdleWriteTimeout is how long a response may go without a single write
	// before the connection is dropped.
	IdleWriteTimeout = 15 * time.Minute
	// KeepaliveInterval is the silent gap after which an SSE stream gets a
	// keepalive frame.
	KeepaliveInterval = 30 * time.Second
)

// keepaliveFrame is an ordinary progress frame with status "keepalive": clients
// that print progress lines skip it, and it is harmless to parsers that know
// nothing about it.
const keepaliveFrame = "data: {\"type\":\"progress\",\"name\":\"keepalive\",\"status\":\"keepalive\"}\n\n"

// Wrap returns a handler whose responses carry an idle write deadline of idle and,
// when the response is an SSE stream, a keepalive frame after keepalive of
// silence.
func Wrap(next http.Handler, idle, keepalive time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		iw := &idleWriter{ResponseWriter: w, idle: idle, keepalive: keepalive}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		iw.startKeepalive(ctx)
		defer iw.stopKeepalive()
		next.ServeHTTP(iw, r.WithContext(ctx))
	})
}

// idleWriter is the ResponseWriter handed to the handler: every write pushes the
// write deadline forward, and an SSE stream gains a keepalive frame when it has
// been silent for keepalive.
type idleWriter struct {
	http.ResponseWriter
	idle      time.Duration
	keepalive time.Duration

	mu         sync.Mutex
	wroteAt    time.Time
	isSSE      bool
	sseKnown   bool
	keepaliveC chan struct{}
	started    bool
}

// startKeepalive runs the ticker while the response is alive.
func (w *idleWriter) startKeepalive(ctx context.Context) {
	if w.keepalive <= 0 {
		return
	}
	w.keepaliveC = make(chan struct{})
	w.started = true
	go func() {
		ticker := time.NewTicker(w.keepalive)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.keepaliveC:
				return
			case <-ticker.C:
				w.maybeKeepalive()
			}
		}
	}()
}

func (w *idleWriter) stopKeepalive() {
	if w.started {
		close(w.keepaliveC)
		w.started = false
	}
}

// maybeKeepalive writes one keepalive frame when the response is an SSE stream
// that has been silent for the whole interval.
func (w *idleWriter) maybeKeepalive() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.sse() {
		return
	}
	if time.Since(w.wroteAt) < w.keepalive {
		return
	}
	if _, err := w.ResponseWriter.Write([]byte(keepaliveFrame)); err != nil {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
	w.wroteAt = time.Now()
	w.extendLocked()
}

// sse reports whether the response announced a Server-Sent Events stream. The
// header may not have been set on the first call, so it is re-read until it is.
func (w *idleWriter) sse() bool {
	if w.sseKnown && !w.isSSE {
		// A header that was set to something else stays that way; only an unset
		// Content-Type is worth re-reading.
		return w.isSSE
	}
	ct := w.Header().Get("Content-Type")
	switch {
	case ct == "":
		return false
	case len(ct) >= len("text/event-stream") && ct[:len("text/event-stream")] == "text/event-stream":
		w.isSSE, w.sseKnown = true, true
		return true
	default:
		w.isSSE, w.sseKnown = false, true
		return false
	}
}

// extendLocked pushes the write deadline to now+idle, but only while the response
// is active: a write that arrives after a silence longer than the window must not
// revive the deadline, or nothing would ever be given up on.
func (w *idleWriter) extendLocked() {
	if !w.wroteAt.IsZero() && time.Since(w.wroteAt) > w.idle {
		return
	}
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetWriteDeadline(time.Now().Add(w.idle))
}

func (w *idleWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.extendLocked()
	w.wroteAt = time.Now()
	n, err := w.ResponseWriter.Write(p)
	return n, err
}

func (w *idleWriter) WriteHeader(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ResponseWriter.WriteHeader(status)
	w.wroteAt = time.Now()
	w.extendLocked()
}

// Flush forwards a flush and keeps the connection alive.
func (w *idleWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		w.wroteAt = time.Now()
		w.extendLocked()
		f.Flush()
	}
}

// FlushError lets handlers that flush through http.ResponseController see an
// error instead of a panic.
func (w *idleWriter) FlushError() error {
	f, ok := w.ResponseWriter.(http.Flusher)
	if !ok {
		return fmt.Errorf("streaming not supported")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wroteAt = time.Now()
	w.extendLocked()
	f.Flush()
	return nil
}

// Hijack forwards to the underlying writer, for the WebSocket routes.
func (w *idleWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijacking not supported")
}

// ReadFrom forwards io.Copy fast paths (file downloads) and keeps the deadline.
func (w *idleWriter) ReadFrom(src io.Reader) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wroteAt = time.Now()
	w.extendLocked()
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *idleWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
