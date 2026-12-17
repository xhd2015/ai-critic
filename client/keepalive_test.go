package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestConsumeStreamDropsKeepalive: a keepalive frame keeps the connection alive
// between real frames; it never reaches a caller and never ends a stream.
func TestConsumeStreamDropsKeepalive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f, _ := w.(http.Flusher)
		for _, ev := range []map[string]any{
			{"type": "progress", "name": "keepalive", "status": "keepalive"},
			{"type": "log", "message": "real line"},
			{"type": "progress", "layer": "x", "name": "done-item", "status": "ok"},
			{"type": "done", "document": map[string]any{"ok": true}},
		} {
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", data)
			f.Flush()
		}
	}))
	defer srv.Close()

	var kinds []string
	res, err := New(srv.URL, "").Stream(http.MethodPost, "/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range res.Events {
		kinds = append(kinds, ev.Type+"/"+ev.Status)
	}
	if got := fmt.Sprint(kinds); got != "[log/ progress/ok done/]" {
		t.Fatalf("events = %s", got)
	}
	if res.Done == nil {
		t.Fatal("the done frame was lost")
	}
}

// TestConsumeStreamHandlerSkipsKeepalive: the callback form must not see it either.
func TestConsumeStreamHandlerSkipsKeepalive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"progress\",\"status\":\"keepalive\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"log\",\"message\":\"x\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"done\"}\n\n")
	}))
	defer srv.Close()

	seen := 0
	if _, err := New(srv.URL, "").ConsumeStream(http.MethodPost, "/x", nil, func(ev StreamEvent, raw map[string]any) error {
		seen++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if seen != 2 { // the log frame and the done frame; the keepalive never arrives
		t.Fatalf("handler saw %d events, want 2", seen)
	}
}

// TestExecDropsHeartbeat: the exec stream's heartbeat is transport noise.
func TestExecDropsHeartbeat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprint(w, "{\"type\":\"heartbeat\"}\n")
		fmt.Fprint(w, "{\"type\":\"stdout\",\"data\":\"hi\\n\"}\n")
		fmt.Fprint(w, "{\"type\":\"exit\",\"code\":0}\n")
	}))
	defer srv.Close()

	var kinds []string
	code, err := New(srv.URL, "").Exec(ExecRequest{Argv: []string{"sh"}}, func(ev ExecEvent) {
		kinds = append(kinds, ev.Type)
	})
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || len(kinds) != 2 || kinds[0] != "stdout" || kinds[1] != "exit" {
		t.Fatalf("code=%d kinds=%v", code, kinds)
	}
}
