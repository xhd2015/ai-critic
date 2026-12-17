package idlestream

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The middleware is tested with test-sized durations: idle 300ms, keepalive 60ms.

// TestActiveWriteIsNeverCut: a handler that keeps writing outlives the idle
// window many times over — the deadline rolls forward on every write.
func TestActiveWriteIsNeverCut(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/active", func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 8; i++ {
			if _, err := w.Write([]byte("tick\n")); err != nil {
				t.Errorf("write %d failed: %v", i, err)
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond) // 8*50ms = 400ms > 300ms idle window
		}
	})
	srv := httptest.NewServer(Wrap(mux, 300*time.Millisecond, 0))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/active")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := bufio.NewReader(resp.Body).ReadString('\x00')
	if got := strings.Count(body, "tick"); got != 8 {
		t.Fatalf("body = %q", body)
	}
}

// TestSilentHandlerIsCut: a response that writes nothing for the whole idle
// window is given up on — that is the only thing the deadline still does.
func TestSilentHandlerIsCut(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/silent", func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte("start\n")); err != nil {
			return
		}
		w.(http.Flusher).Flush()
		time.Sleep(700 * time.Millisecond) // > 300ms idle, nothing written
		if _, err := w.Write([]byte("late\n")); err != nil {
			t.Logf("write after the idle window failed as expected: %v", err)
		}
	})
	srv := httptest.NewServer(Wrap(mux, 300*time.Millisecond, 0))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/silent")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := bufio.NewReader(resp.Body).ReadString('\x00')
	if strings.Contains(body, "late") {
		t.Fatalf("a silent response outlived the idle window: %q", body)
	}
}

// TestSSEKeepaliveFrame: an SSE stream that goes quiet gets a progress keepalive
// frame, so the wire shows activity while the work is still running.
func TestSSEKeepaliveFrame(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond) // several keepalive intervals
		_, _ = w.Write([]byte("data: {\"type\":\"done\"}\n\n"))
		w.(http.Flusher).Flush()
	})
	srv := httptest.NewServer(Wrap(mux, 2*time.Second, 40*time.Millisecond))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/sse")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := bufio.NewReader(resp.Body).ReadString('\x00')
	if !strings.Contains(body, `"status":"keepalive"`) {
		t.Fatalf("no keepalive frame in %q", body)
	}
	if !strings.Contains(body, `"type":"progress"`) {
		t.Fatalf("the keepalive is not a progress frame: %q", body)
	}
	if !strings.Contains(body, "done") {
		t.Fatalf("the real frame is missing: %q", body)
	}
}

// TestBusySSEGetsNoKeepalive: a stream that keeps talking is not filled with
// keepalive frames.
func TestBusySSEGetsNoKeepalive(t *testing.T) {
	var mu sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("/busy", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 6; i++ {
			_, _ = w.Write([]byte("data: {\"type\":\"log\",\"message\":\"line\"}\n\n"))
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond) // well under the 40ms keepalive interval
		}
	})
	srv := httptest.NewServer(Wrap(mux, 2*time.Second, 40*time.Millisecond))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/busy")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := bufio.NewReader(resp.Body).ReadString('\x00')
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(body, "keepalive") {
		t.Fatalf("a busy stream got a keepalive frame: %q", body)
	}
}

// TestJSONGetsNoKeepalive: only SSE responses are filled; a JSON response is
// left exactly as the handler wrote it.
func TestJSONGetsNoKeepalive(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
		time.Sleep(150 * time.Millisecond)
	})
	srv := httptest.NewServer(Wrap(mux, 2*time.Second, 40*time.Millisecond))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := bufio.NewReader(resp.Body).ReadString('\x00')
	if body != `{"ok":true}` {
		t.Fatalf("body = %q", body)
	}
}

// TestWriterKeepsFlusherAndUnwrap: the wrapper must stay transparent for the
// flush assertions handlers make and for http.ResponseController.
func TestWriterKeepsFlusherAndUnwrap(t *testing.T) {
	var gotFlusher, gotSetDeadline bool
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, gotFlusher = w.(http.Flusher)
		rc := http.NewResponseController(w)
		err := rc.SetWriteDeadline(time.Now().Add(time.Second))
		gotSetDeadline = err == nil
		_, _ = w.Write([]byte("ok"))
	})
	srv := httptest.NewServer(Wrap(mux, time.Second, 0))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !gotFlusher {
		t.Fatal("the handler lost the http.Flusher assertion")
	}
	if !gotSetDeadline {
		t.Fatal("http.ResponseController could not reach the underlying writer")
	}
}
