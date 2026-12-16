package gitp2p

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dpgitp2p "github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

func stubGitVersionLevel(t *testing.T, level, message string) {
	t.Helper()
	orig := gitVersionLevel
	gitVersionLevel = func() (string, string, dpgitp2p.GitVersion) {
		return level, message, dpgitp2p.GitVersion{}
	}
	t.Cleanup(func() { gitVersionLevel = orig })
}

// TestGitVersionGuardRefusesAnOldGit: below the minimum the request is answered
// with 412 and the handler never runs.
func TestGitVersionGuardRefusesAnOldGit(t *testing.T) {
	stubGitVersionLevel(t, "fail", "git 2.16.0 is older than the minimum required 2.17")
	called := false
	h := gitVersionGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/gitp2p/abc/sync", nil))
	if called {
		t.Fatal("the handler ran although git is too old")
	}
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("status = %d, want 412", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "older than the minimum") {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

// TestGitVersionGuardRefusesAStreamWithAnErrorFrame: a streaming request gets
// one SSE error frame instead of an HTTP error status.
func TestGitVersionGuardRefusesAStreamWithAnErrorFrame(t *testing.T) {
	stubGitVersionLevel(t, "fail", "git 2.16.0 is older than the minimum required 2.17")
	h := gitVersionGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("the handler ran although git is too old")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/gitp2p/abc/sync/stream", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type = %q", ct)
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, "data: ") || !strings.Contains(body, `"type":"error"`) {
		t.Fatalf("body = %q, want an SSE error frame", body)
	}
}

// TestGitVersionGuardWarnsBelowRecommended: an old-but-supported git lets the
// request through with a warning: a response header on JSON, the first SSE
// frame on a stream.
func TestGitVersionGuardWarnsBelowRecommended(t *testing.T) {
	stubGitVersionLevel(t, "warn", "git 2.30.1 is older than the recommended 2.30.2")

	// JSON endpoint: the warning rides on a header.
	h := gitVersionGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/gitp2p/abc/facts", nil))
	if got := rec.Header().Get(gitWarningHeader); !strings.Contains(got, "recommended 2.30.2") {
		t.Fatalf("warning header = %q", got)
	}
	if !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("the handler's response was altered: %q", rec.Body.String())
	}

	// Streaming endpoint: the warning is the first frame, the handler's frame
	// follows unchanged.
	sh := gitVersionGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"step\",\"step\":\"applied\"}\n\n"))
	}))
	srec := httptest.NewRecorder()
	sh.ServeHTTP(srec, httptest.NewRequest(http.MethodPost, "/api/gitp2p/abc/sync/stream", nil))
	body := srec.Body.String()
	first := strings.SplitN(body, "\n\n", 2)[0]
	if !strings.Contains(first, `"type":"warning"`) {
		t.Fatalf("first frame = %q, want the warning", first)
	}
	if !strings.Contains(body, `"type":"step"`) {
		t.Fatalf("the handler's frame is missing: %q", body)
	}
}

// TestGitVersionGuardLeavesASupportedGitAlone: nothing extra on a good version.
func TestGitVersionGuardLeavesASupportedGitAlone(t *testing.T) {
	stubGitVersionLevel(t, "ok", "")
	h := gitVersionGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/gitp2p/abc/facts", nil))
	if rec.Header().Get(gitWarningHeader) != "" {
		t.Fatal("a supported git must not carry a warning")
	}
	if rec.Body.String() != `{"ok":true}` {
		t.Fatalf("body = %q", rec.Body.String())
	}
}
