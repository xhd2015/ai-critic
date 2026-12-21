package tccgate

import (
	"bytes"
	"sync"
)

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
