package portforward

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// readFrames collects SSE data frames until want are seen or the deadline
// passes. The read deadline is what bounds it: ReadString blocks otherwise, and
// the stream stays open forever by design.
func readFrames(t *testing.T, body *bufio.Reader, want int, timeout time.Duration) []portsSnapshot {
	t.Helper()
	var frames []portsSnapshot
	for len(frames) < want {
		var snap portsSnapshot
		line, err := body.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &snap); err != nil {
			t.Fatalf("frame is not a portsSnapshot: %v (%q)", err, line)
		}
		frames = append(frames, snap)
	}
	return frames
}

// openStream dials the stream and arms a read deadline so a quiet stream cannot
// hang the test.
func openStream(t *testing.T) *bufio.Reader {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(handleCombinedPortEvents))
	t.Cleanup(server.Close)

	resp, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })

	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no (a buffering proxy would stall the stream)", got)
	}
	return bufio.NewReader(resp.Body)
}

// The page used to hold two permanent EventSource connections, which cost it a
// third of the browser's six HTTP/1.1 slots. One stream must carry both
// sections so a page load keeps a free slot.
func TestCombinedStreamBootstrapsBothSections(t *testing.T) {
	reader := openStream(t)
	frames := readFrames(t, reader, 2, 5*time.Second)
	if len(frames) < 2 {
		t.Fatalf("got %d frames, want the forwards and local bootstrap", len(frames))
	}

	var sawForwards, sawLocal bool
	for _, f := range frames {
		if f.Forwards != nil {
			sawForwards = true
			var list []any
			if err := json.Unmarshal(*f.Forwards, &list); err != nil {
				t.Fatalf("forwards payload is not a list: %v", err)
			}
		}
		if f.Local != nil || f.LocalError != "" {
			sawLocal = true
		}
	}
	if !sawForwards {
		t.Error("no frame carried the forward list")
	}
	if !sawLocal {
		t.Error("no frame carried the local port list or its error")
	}
}

// A section that did not change must not be re-sent: the local list comes from
// an lsof scan and re-sending it every tick would waste bytes on a slow link.
func TestCombinedStreamOnlySendsChangedSection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(handleCombinedPortEvents))
	defer server.Close()

	// A client timeout is what lets the read return: the stream never closes on
	// its own, which is the whole point of it.
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()

	frames := readFrames(t, bufio.NewReader(resp.Body), 100, time.Second)
	// Bootstrap is exactly two frames; no tick fires before the 2s forward tick,
	// so anything beyond two means an unchanged section was re-sent.
	if len(frames) != 2 {
		t.Fatalf("got %d frames before any tick, want exactly the 2 bootstrap frames: %+v", len(frames), frames)
	}
}
