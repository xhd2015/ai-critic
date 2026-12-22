package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestConsumeEventStreamDecodesFrames: the shared SSE decoder hands every frame
// to onEvent in order, drops keepalives and returns the done frame's fields.
// It is what the gitp2p tunnel transport reads a peer's buffered stream with.
func TestConsumeEventStreamDecodesFrames(t *testing.T) {
	body := strings.Join([]string{
		`data: {"type":"step","step":"discard"}`,
		`data: {"type":"progress","status":"keepalive"}`,
		`data: {"type":"log","message":"backup done","verbatim":true}`,
		`data: {"type":"done","response":{"paths":2}}`,
	}, "\n\n") + "\n\n"

	var seen []string
	done, err := ConsumeEventStream(strings.NewReader(body), func(ev StreamEvent, raw map[string]any) error {
		seen = append(seen, ev.Type+":"+ev.Message)
		return nil
	})
	if err != nil {
		t.Fatalf("ConsumeEventStream: %v", err)
	}
	want := []string{"step:", "log:backup done", "done:"}
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Fatalf("events = %v, want %v", seen, want)
	}
	resp, ok := done["response"].(map[string]any)
	if !ok || resp["paths"] != float64(2) {
		t.Fatalf("done = %v", done)
	}
}

// TestConsumeEventStreamRejectsATruncatedStream: a body that stops before its
// done frame is an error, so a cut connection is never read as a finished run.
func TestConsumeEventStreamRejectsATruncatedStream(t *testing.T) {
	body := `data: {"type":"step","step":"applied"}` + "\n\n"
	if _, err := ConsumeEventStream(strings.NewReader(body), nil); err == nil || !strings.Contains(err.Error(), "without completion event") {
		t.Fatalf("truncated stream err = %v", err)
	}
}

// TestConsumeEventStreamPropagatesTheHandlerError: a frame the caller refuses
// (a conflict, for instance) stops the stream and keeps its own error.
func TestConsumeEventStreamPropagatesTheHandlerError(t *testing.T) {
	body := `data: {"type":"error","message":"remote has work"}` + "\n\n" +
		`data: {"type":"done"}` + "\n\n"
	sentinel := fmt.Errorf("stop here")
	if _, err := ConsumeEventStream(strings.NewReader(body), func(ev StreamEvent, raw map[string]any) error {
		if ev.Type == "error" {
			return sentinel
		}
		return nil
	}); err != sentinel {
		t.Fatalf("err = %v, want the handler's error", err)
	}
}

// TestConsumeRawStreamPostsTheBodyWithItsContentType: the multipart gitp2p
// uploads go through ConsumeRawStream, which must not re-encode them as JSON.
func TestConsumeRawStreamPostsTheBodyWithItsContentType(t *testing.T) {
	var gotBody, gotType, gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/gitp2p/x/sync/stream" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(r.Body)
		gotBody, gotType, gotAccept = string(data), r.Header.Get("Content-Type"), r.Header.Get("Accept")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"progress\",\"status\":\"keepalive\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"done\",\"response\":{\"paths\":3}}\n\n")
	}))
	defer server.Close()

	cli := New(server.URL, "tok")
	done, err := cli.ConsumeRawStream(context.Background(), http.MethodPost, "/api/gitp2p/x/sync/stream", "multipart/form-data; boundary=abc", strings.NewReader("--abc--"), nil)
	if err != nil {
		t.Fatalf("ConsumeRawStream: %v", err)
	}
	if gotBody != "--abc--" {
		t.Fatalf("body = %q", gotBody)
	}
	if gotType != "multipart/form-data; boundary=abc" {
		t.Fatalf("content type = %q", gotType)
	}
	if gotAccept != "text/event-stream" {
		t.Fatalf("accept = %q", gotAccept)
	}
	if resp, _ := done["response"].(map[string]any); resp["paths"] != float64(3) {
		t.Fatalf("done = %v", done)
	}
}

// TestErrorFromResponseNamesWhatFailed: JSON answers carry their message, other
// bodies a trimmed snippet, and the tunnel transport builds the same error.
func TestErrorFromResponseNamesWhatFailed(t *testing.T) {
	err := ErrorFromResponse(http.StatusConflict, "409 Conflict", []byte(`{"error":"remote worktree belongs to another checkout"}`))
	if err == nil || err.Error() != "409 Conflict: remote worktree belongs to another checkout" {
		t.Fatalf("json err = %v", err)
	}
	err = ErrorFromResponse(http.StatusNotFound, "", []byte("not found\n"))
	if err == nil || err.Error() != "404: not found" {
		t.Fatalf("plain err = %v", err)
	}
	err = ErrorFromResponse(http.StatusBadGateway, "502 Bad Gateway", nil)
	if err == nil || err.Error() != "502 Bad Gateway" {
		t.Fatalf("empty err = %v", err)
	}
}
