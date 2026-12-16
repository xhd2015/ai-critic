package toolinfo

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

// streamFrames runs handler against a recorder and returns the decoded SSE
// frames plus the raw body.
func streamFrames(t *testing.T, handler func(*progress.Writer) error) ([]map[string]any, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	pw := progress.NewWriter(recorder)
	if pw == nil {
		t.Fatal("the recorder should support streaming")
	}
	if err := handler(pw); err != nil {
		t.Fatalf("handler: %v", err)
	}
	body := recorder.Body.String()
	var frames []map[string]any
	for _, line := range strings.Split(body, "\n") {
		payload, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if !ok {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &frame); err != nil {
			t.Fatalf("frame %q: %v", payload, err)
		}
		frames = append(frames, frame)
	}
	return frames, body
}

// TestOSInfoStreamsStaticSections: the static sections arrive as their own log
// frames and the document closes the stream. Sampling is skipped so this test
// does not depend on /proc.
func TestOSInfoStreamsStaticSections(t *testing.T) {
	frames, body := streamFrames(t, func(pw *progress.Writer) error {
		return OSInfoStream(pw, OSInfoOptions{IntervalMS: 0})
	})

	if !strings.Contains(body, `"verbatim":true`) {
		t.Fatalf("section lines must be verbatim so the CLI prints them as rendered:\n%s", body)
	}
	var logs []string
	var done map[string]any
	for _, frame := range frames {
		switch frame["type"] {
		case "log":
			logs = append(logs, frame["message"].(string))
		case "done":
			done = frame
		}
	}
	for _, want := range []string{"host", "os", "kernel", "virt", "cpu", "memory", "limits", "state"} {
		found := false
		for _, line := range logs {
			if strings.HasPrefix(line, want) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("no %q line in:\n%s", want, strings.Join(logs, "\n"))
		}
	}
	// A static-only run says so instead of pretending the machine was idle.
	last := logs[len(logs)-1]
	if !strings.Contains(last, "--interval 0") {
		t.Fatalf("last line = %q, want the static-only notice", last)
	}
	if done == nil {
		t.Fatal("no done frame")
	}
	doc, ok := done["document"].(map[string]any)
	if !ok {
		t.Fatalf("done has no document: %+v", done)
	}
	if doc["kind"] != "os.info" || doc["schema"] != float64(1) {
		t.Fatalf("document header = %v / %v", doc["kind"], doc["schema"])
	}
	for _, key := range []string{"host", "os", "kernel", "virt", "cpu", "memory", "cgroup", "limits", "time"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("document is missing %q: %+v", key, doc)
		}
	}
}

// TestCollectStreamsScopesAndDocument: the inventory streams a scope line, one
// line per installed tool, and closes with the document a later restore reads.
func TestCollectStreamsScopesAndDocument(t *testing.T) {
	frames, _ := streamFrames(t, func(pw *progress.Writer) error {
		return CollectStream(pw, CollectOptions{})
	})

	var done map[string]any
	var lines []string
	for _, frame := range frames {
		switch frame["type"] {
		case "log":
			lines = append(lines, frame["message"].(string))
		case "done":
			done = frame
		}
	}
	if done == nil {
		t.Fatalf("no done frame in:\n%s", strings.Join(lines, "\n"))
	}
	doc, ok := done["document"].(map[string]any)
	if !ok || doc["kind"] != "tools.collect" {
		t.Fatalf("document = %+v", done["document"])
	}
	scopes, ok := doc["scopes"].([]any)
	if !ok || len(scopes) == 0 {
		t.Fatalf("scopes = %+v", doc["scopes"])
	}
	scope := scopes[0].(map[string]any)
	if scope["user"] == "" {
		t.Fatalf("scope has no user: %+v", scope)
	}
	if _, ok := scope["path_dirs"]; !ok {
		t.Fatalf("scope has no path_dirs: %+v", scope)
	}
	// The state line closes the human view with counts that match the document.
	stateLine := lines[len(lines)-1]
	if !strings.HasPrefix(stateLine, "state") || !strings.Contains(stateLine, "scope(s)") {
		t.Fatalf("last line = %q", stateLine)
	}
}

// TestHandleStreamRejectsGet: both endpoints are POST-only, and the error is a
// JSON body rather than an empty 405.
func TestHandleStreamRejectsGet(t *testing.T) {
	mux := http.NewServeMux()
	RegisterAPI(mux)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/remote-agent/tools/os-info/stream", nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "method not allowed") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

// TestHandleStreamReportsErrors: once the stream is open a failure is a frame,
// because the client already started printing.
func TestHandleStreamReportsErrors(t *testing.T) {
	mux := http.NewServeMux()
	RegisterAPI(mux)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/remote-agent/tools/collect/stream",
		strings.NewReader(`{"users":["no-such-user-gitp2p"]}`))
	mux.ServeHTTP(recorder, request)
	if !strings.Contains(recorder.Body.String(), `"type":"error"`) {
		t.Fatalf("body = %s", recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "no user") {
		t.Fatalf("the error does not name the problem: %s", recorder.Body.String())
	}
}

// TestFormatToolLine: one line carries name, version, path and the restore
// details, which is the whole point of the inventory.
func TestFormatToolLine(t *testing.T) {
	line := formatTool(Tool{
		Name: "git", Version: "2.45.2", Path: "/usr/local/bin/git",
		Manager: "rpm", Package: "git-2.45.2-1.el8",
		Duplicates: []Duplicate{{Path: "/usr/bin/git", Version: "2.30.2", Package: "git-2.30.2.el8"}},
	})
	for _, want := range []string{"git", "2.45.2", "/usr/local/bin/git", "rpm git-2.45.2-1.el8", "also /usr/bin/git 2.30.2"} {
		if !strings.Contains(line, want) {
			t.Fatalf("line %q is missing %q", line, want)
		}
	}
	if line := formatTool(Tool{Name: "go", Version: "go1.25.3", Path: "/usr/local/go/bin/go",
		GOROOT: "/usr/local/go", GOPATH: "/root/go"}); !strings.Contains(line, "GOROOT=/usr/local/go") {
		t.Fatalf("go line lost GOROOT: %q", line)
	}
}
