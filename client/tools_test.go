package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/server/tools"
)

// TestGetTools: the tool list is the server's catalog with its installed state.
func TestGetTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tools" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(tools.ToolsResponse{
			OS: "linux",
			Tools: []tools.ToolInfo{
				{Name: "git", Category: tools.CategoryFoundation, Installed: true, Version: "2.43.0", Path: "/usr/bin/git"},
				{Name: "kool", Category: tools.CategoryCoding},
			},
		})
	}))
	defer srv.Close()

	resp, err := New(srv.URL, "tok").GetTools()
	if err != nil {
		t.Fatal(err)
	}
	if resp.OS != "linux" || len(resp.Tools) != 2 {
		t.Fatalf("resp = %+v", resp)
	}
	if !resp.Tools[0].Installed || resp.Tools[0].Path != "/usr/bin/git" {
		t.Fatalf("git = %+v", resp.Tools[0])
	}
}

// TestInstallTool: the name travels as a query parameter and the log streams
// through the handler; an error event fails the call.
func TestInstallTool(t *testing.T) {
	var gotName string
	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotName = r.URL.Query().Get("name")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		if gotName == "broken" {
			_, _ = w.Write([]byte("data: {\"type\":\"error\",\"message\":\"boom\"}\n\n"))
			flusher.Flush()
			return
		}
		_, _ = w.Write([]byte("data: {\"type\":\"log\",\"message\":\"installing kool\"}\n\n"))
		flusher.Flush()
		_, _ = w.Write([]byte("data: {\"type\":\"done\",\"message\":\"Installed successfully\"}\n\n"))
		flusher.Flush()
	}))
	defer srv.Close()

	var logs []string
	if err := New(srv.URL, "tok").InstallTool("kool", func(ev ServerStreamEvent) {
		if ev.Type == "log" {
			logs = append(logs, ev.Message)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPost || gotName != "kool" {
		t.Fatalf("request = %s name=%q", gotMethod, gotName)
	}
	if len(logs) != 1 || logs[0] != "installing kool" {
		t.Fatalf("logs = %v", logs)
	}

	err := New(srv.URL, "tok").InstallTool("broken", nil)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the server's error event", err)
	}
}
