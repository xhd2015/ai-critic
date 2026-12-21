package tccgate

import (
	"strings"
	"sync"
	"testing"
)

func TestTapWriterFeedsCompleteLinesOnly(t *testing.T) {
	m := New("/home/me", NewStore(t.TempDir()))

	w := NewTapWriter(m)

	// A path split across two writes must not be matched on the first half.
	first := "find: /home/me/Library/Ma"
	if _, err := w.Write([]byte(first)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if m.Status().Status != StatusUnknown {
		t.Fatalf("partial line was matched: %+v", m.Status())
	}

	// Completing the line now yields a hit.
	if _, err := w.Write([]byte("il: Operation not permitted\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	st := m.Status()
	if st.Status != StatusNeedsAuth {
		t.Fatalf("status = %q, want needs_auth", st.Status)
	}
	if len(st.Blocked) != 1 || !strings.HasSuffix(st.Blocked[0], "Library/Mail") {
		t.Fatalf("blocked = %v, want the Mail path", st.Blocked)
	}
}

func TestTapWriterHandlesSeveralLinesInOneWrite(t *testing.T) {
	m := New("/home/me", NewStore(t.TempDir()))
	w := NewTapWriter(m)

	out := strings.Join([]string{
		"starting cron task scan-libs",
		"grep: /home/me/Library/Containers: Operation not permitted",
		"grep: /home/me/Library/Mail: Operation not permitted",
		"exited with error: exit status 2",
		"",
	}, "\n")

	if _, err := w.Write([]byte(out)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := len(m.Status().Blocked); got != 2 {
		t.Fatalf("blocked = %v, want both gated paths", m.Status().Blocked)
	}
}

func TestTapWriterCapsPartialBuffer(t *testing.T) {
	m := New("/home/me", NewStore(t.TempDir()))
	w := NewTapWriter(m)

	// A stream with no newline must not grow the buffer without bound.
	chunk := strings.Repeat("x", 8<<10)
	for i := 0; i < 16; i++ {
		if _, err := w.Write([]byte(chunk)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	w.mu.Lock()
	size := w.buf.Len()
	w.mu.Unlock()
	if size > maxTapBuffer {
		t.Fatalf("buffer grew to %d, want <= %d", size, maxTapBuffer)
	}
}

func TestTapWriterIsSafeForConcurrentWrites(t *testing.T) {
	m := New("/home/me", NewStore(t.TempDir()))
	w := NewTapWriter(m)

	var wg sync.WaitGroup
	line := []byte("find: /home/me/Library/Mail: Operation not permitted\n")
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_, _ = w.Write(line)
			}
		}()
	}
	wg.Wait()

	// The path must appear exactly once no matter how many writers raced.
	if got := m.Status().Blocked; len(got) != 1 {
		t.Fatalf("blocked = %v, want one deduplicated path", got)
	}
}

// TestStalePendingIsClearedOnLoad pins the bug a restart exposed: pending is an
// in-flight marker set by a helper inside the running process. If the process
// dies, the record survives, and the UI would read "Waiting for macOS…" with no
// helper alive and never recover.
func TestStalePendingIsClearedOnLoad(t *testing.T) {
	dir := t.TempDir()

	// Simulate a server killed mid-authorize.
	st := NewStore(dir)
	st.Begin()
	if st.Get().Status != StatusPending {
		t.Fatalf("setup: status = %q, want pending", st.Get().Status)
	}

	// A fresh process loads the same file.
	reloaded := NewStore(dir)
	if got := reloaded.Get().Status; got != StatusNeedsAuth {
		t.Fatalf("status = %q after reload, want needs_auth", got)
	}
}
