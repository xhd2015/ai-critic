package tccgate

import (
	"bytes"
	"context"
	"sync"
	"time"
)

// probeInterval is how often the watcher re-checks the gate while it is unknown
// or waiting for a decision. Six open/close calls per tick is cheap enough to
// run unconditionally, and it is the only detector that covers detached
// services: their output never reaches a stream this process owns.
const probeInterval = 30 * time.Second

// StartWatcher probes the gate periodically until ctx is done.
//
// The probe runs as the server process itself. Because every child — terminal
// PTY, cron task, managed service, action script — is attributed to the same
// responsible process, a denial observed here is a denial every spawn site would
// hit, and a grant observed here unblocks all of them. That is why one watcher
// can serve the whole app instead of one per spawn point.
func (m *Manager) StartWatcher(ctx context.Context) {
	if len(m.targets) == 0 {
		return
	}
	go func() {
		// Probe once immediately: a user who already granted FDA should never
		// see the hint, and a fresh start should not wait 30s to learn that.
		m.pollOnce()
		ticker := time.NewTicker(probeInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.pollOnce()
			}
		}
	}()
}

// pollOnce probes and records a transition only when it changes the answer the
// UI would give, so an open gate does not get re-reported every 30 seconds.
func (m *Manager) pollOnce() {
	st := m.store.Get()
	if st.Status == StatusPending {
		return // an authorize run owns the state right now
	}
	blocked := Probe(m.targets, m.probe)

	switch {
	case len(blocked) == 0:
		// Gate is open. A confirmed grant is the steady state; anything else
		// (unknown, needs_auth, failed) becomes granted so the hints retract.
		if st.Status != StatusGranted {
			m.store.Finish(nil, nil)
		}
	case st.Status == StatusUnknown:
		m.store.NoteBlocked(blocked)
	default:
		// Already known-blocked: refresh the evidence list without changing a
		// decline's cooldown.
		m.store.NoteBlocked(blocked)
	}
}

// TapWriter forwards written bytes to Observe, so a stream this process owns
// (a cron task's log file) feeds detection without a second reader.
//
// It buffers partial lines: one errno line can arrive split across two writes.
type TapWriter struct {
	m *Manager

	mu  sync.Mutex
	buf bytes.Buffer
}

// NewTapWriter returns a writer that also feeds m.Observe.
func NewTapWriter(m *Manager) *TapWriter {
	return &TapWriter{m: m}
}

// maxTapBuffer caps the retained partial line so a stream without newlines
// cannot grow without bound.
const maxTapBuffer = 64 << 10

// Write implements io.Writer.
func (t *TapWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf.Write(p)
	// Only hand complete lines to detection; a partial path would never match.
	for {
		idx := bytes.IndexByte(t.buf.Bytes(), '\n')
		if idx < 0 {
			break
		}
		line := make([]byte, idx)
		copy(line, t.buf.Bytes()[:idx])
		t.buf.Next(idx + 1)
		t.m.Observe(string(line))
	}
	if t.buf.Len() > maxTapBuffer {
		t.buf.Reset()
	}
	t.mu.Unlock()
	return len(p), nil
}
