package downloads

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/server/auth"
	"github.com/xhd2015/ai-critic/server/config"
)

const sessionToken = "session-token"

type world struct {
	t   *testing.T
	dir string
	h   *Handler
}

// newWorld writes the downloads directory and config, and points the server's
// credentials at a file holding sessionToken (an empty file leaves the server
// uninitialized).
func newWorld(t *testing.T, configJSON string, files map[string]string, creds string) *world {
	t.Helper()
	dir := t.TempDir()
	if configJSON != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(configJSON), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	credFile := filepath.Join(t.TempDir(), "server-credentials")
	body := ""
	if creds == "session" {
		body = sessionToken + "\n"
	}
	if err := os.WriteFile(credFile, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	restore := config.CredentialsFile
	auth.SetCredentialsFile(credFile)
	t.Cleanup(func() { auth.SetCredentialsFile(restore) })
	return &world{t: t, dir: dir, h: &Handler{Dir: dir}}
}

func (w *world) get(path string, headers map[string]string) *httptest.ResponseRecorder {
	w.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, req)
	return rec
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func TestDownloadFollowsSessionAuthByDefault(t *testing.T) {
	cfg := `{"files":[{"name":"notes.md"}]}`
	files := map[string]string{"notes.md": "hello"}

	w := newWorld(t, cfg, files, "session")
	if rec := w.get("/download/notes.md", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credentials: %d, want 401", rec.Code)
	}
	if rec := w.get("/download/notes.md", bearer("wrong")); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d, want 401", rec.Code)
	}
	if rec := w.get("/download/notes.md", bearer(sessionToken)); rec.Code != http.StatusOK {
		t.Fatalf("session token: %d, want 200", rec.Code)
	} else if rec.Body.String() != "hello" {
		t.Fatalf("body = %q, want the file content", rec.Body.String())
	}

	// A session cookie works the same way.
	req := httptest.NewRequest(http.MethodGet, "/download/notes.md", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName(), Value: sessionToken})
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("session cookie: %d, want 200", rec.Code)
	}
}

func TestDownloadAuthRulesPerFile(t *testing.T) {
	cases := []struct {
		name    string
		entry   string
		path    string
		headers map[string]string
		creds   string
		want    int
		body    string
	}{
		{name: "public", entry: `{"name":"f.txt","auth":false}`, path: "/download/f.txt", want: 200},
		{name: "public ignores token", entry: `{"name":"f.txt","auth":false,"token":"adhoc"}`, path: "/download/f.txt", want: 200},
		{name: "explicit true needs session", entry: `{"name":"f.txt","auth":true}`, path: "/download/f.txt", creds: "session", want: 401},
		{name: "explicit true with session", entry: `{"name":"f.txt","auth":true}`, path: "/download/f.txt", creds: "session", headers: bearer(sessionToken), want: 200},
		{name: "adhoc needs something", entry: `{"name":"f.txt","token":"adhoc"}`, path: "/download/f.txt", creds: "session", want: 401},
		{name: "adhoc bearer", entry: `{"name":"f.txt","token":"adhoc"}`, path: "/download/f.txt", creds: "session", headers: bearer("adhoc"), want: 200},
		{name: "adhoc query", entry: `{"name":"f.txt","token":"adhoc"}`, path: "/download/f.txt?token=adhoc", creds: "session", want: 200},
		{name: "wrong adhoc", entry: `{"name":"f.txt","token":"adhoc"}`, path: "/download/f.txt", creds: "session", headers: bearer("nope"), want: 401},
		{name: "adhoc still takes session", entry: `{"name":"f.txt","token":"adhoc"}`, path: "/download/f.txt", creds: "session", headers: bearer(sessionToken), want: 200},
		{name: "uninitialized", entry: `{"name":"f.txt"}`, path: "/download/f.txt", want: 401, body: "not_initialized"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t, `{"files":[`+tc.entry+`]}`, map[string]string{"f.txt": "data"}, tc.creds)
			rec := w.get(tc.path, tc.headers)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.body != "" && !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("body = %q, want it to name %q", rec.Body.String(), tc.body)
			}
		})
	}
}

func TestDownloadNeverServesConfigOrDotfiles(t *testing.T) {
	cfg := `{"files":[
		{"name":".hidden","auth":false},
		{"name":"config.json","auth":false},
		{"name":"notes.md","auth":false}
	]}`
	w := newWorld(t, cfg, map[string]string{".hidden": "secret", "notes.md": "ok"}, "session")

	for _, path := range []string{
		"/download/.hidden",
		"/download/config.json",
		"/download/",
		"/download",
		"/download/../config.json",
		"/download/%2e%2e/config.json",
		"/download/./notes.md",
		"/download/sub/notes.md",
		"/download/unknown.md",
		"/download/",
		"/download/notes.md.bak",
	} {
		if rec := w.get(path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}
	if rec := w.get("/download/notes.md", nil); rec.Code != http.StatusOK {
		t.Errorf("notes.md: status = %d, want 200", rec.Code)
	}
}

func TestDownloadRefusesDirectoriesAndLinks(t *testing.T) {
	w := newWorld(t, `{"files":[{"name":"sub","auth":false},{"name":"link.txt","auth":false}]}`,
		map[string]string{}, "session")
	if err := os.Mkdir(filepath.Join(w.dir, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(w.dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if rec := w.get("/download/sub", nil); rec.Code != http.StatusNotFound {
		t.Errorf("directory: status = %d, want 404", rec.Code)
	}
	if rec := w.get("/download/link.txt", nil); rec.Code != http.StatusNotFound {
		t.Errorf("symlink: status = %d, want 404", rec.Code)
	}
}

func TestUnreadableConfigServesNothing(t *testing.T) {
	cases := map[string]string{
		"missing":       "",
		"not json":      "not json",
		"unknown field": `{"whitelist":["f.txt"]}`,
		"misspelt auth": `{"files":[{"name":"f.txt","authh":false}]}`,
		"misspelt key":  `{"files":[{"name":"f.txt","desciption":"x"}]}`,
		"trailing":      `{"files":[{"name":"f.txt","auth":false}]} {}`,
		"no files":      `{}`,
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, cfg, map[string]string{"f.txt": "data"}, "session")
			// Even a valid session token is not enough: the file was never
			// allowed by a config the server could read.
			if rec := w.get("/download/f.txt", bearer(sessionToken)); rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", rec.Code)
			}
		})
	}
}

func TestConfigEntriesAreValidated(t *testing.T) {
	cfg := `{"files":[
		{"name":"../escape.txt","auth":false},
		{"name":"f.txt","auth":false,"description":"first"},
		{"name":"f.txt"},
		{"name":"other.txt","auth":false}
	]}`
	w := newWorld(t, cfg, map[string]string{"f.txt": "data", "other.txt": "more"}, "session")
	if rec := w.get("/download/f.txt", nil); rec.Code != http.StatusOK {
		t.Fatalf("f.txt: status = %d, want 200 from the first entry", rec.Code)
	}
	if rec := w.get("/download/other.txt", nil); rec.Code != http.StatusOK {
		t.Fatalf("other.txt: status = %d, want 200 despite the bad entry", rec.Code)
	}
	if rec := w.get("/download/escape.txt", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("escape.txt: status = %d, want 404", rec.Code)
	}
}

func TestDownloadShapesTheResponse(t *testing.T) {
	w := newWorld(t, `{"files":[{"name":"notes.md","description":"for QA","auth":false}]}`,
		map[string]string{"notes.md": "0123456789"}, "session")

	rec := w.get("/download/notes.md", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename=notes.md` {
		t.Errorf("Content-Disposition = %q", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}

	head := httptest.NewRequest(http.MethodHead, "/download/notes.md", nil)
	hrec := httptest.NewRecorder()
	w.h.ServeHTTP(hrec, head)
	if hrec.Code != http.StatusOK || hrec.Body.Len() != 0 {
		t.Errorf("HEAD: status = %d, body = %d bytes", hrec.Code, hrec.Body.Len())
	}
	if got := hrec.Header().Get("Content-Length"); got != "10" {
		t.Errorf("HEAD Content-Length = %q, want 10", got)
	}

	rng := httptest.NewRequest(http.MethodGet, "/download/notes.md", nil)
	rng.Header.Set("Range", "bytes=2-5")
	rrec := httptest.NewRecorder()
	w.h.ServeHTTP(rrec, rng)
	if rrec.Code != http.StatusPartialContent || rrec.Body.String() != "2345" {
		t.Errorf("Range: status = %d body = %q", rrec.Code, rrec.Body.String())
	}

	post := httptest.NewRequest(http.MethodPost, "/download/notes.md", nil)
	prec := httptest.NewRecorder()
	w.h.ServeHTTP(prec, post)
	if prec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status = %d, want 405", prec.Code)
	}
	if got := prec.Header().Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q", got)
	}
}

func TestUnauthorizedBodyMatchesTheMiddleware(t *testing.T) {
	w := newWorld(t, `{"files":[{"name":"f.txt"}]}`, map[string]string{"f.txt": "x"}, "session")
	rec := w.get("/download/f.txt", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "unauthorized" {
		t.Fatalf("body = %q, want {\"error\":\"unauthorized\"}", rec.Body.String())
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
		t.Errorf("WWW-Authenticate = %q", got)
	}
}

// TestRouteIsNotBehindTheAPIGate: the auth middleware only guards /api, so a
// public download is reachable without a session and the handler itself is the
// only gate.
func TestRouteIsNotBehindTheAPIGate(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "downloads"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "downloads", "config.json"),
		[]byte(`{"files":[{"name":"f.txt","auth":false}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "downloads", "f.txt"), []byte("hi"), 0644); err != nil {
		t.Fatal(err)
	}
	restoreDir := config.DataDir
	config.DataDir = root
	t.Cleanup(func() { config.DataDir = restoreDir })

	mux := http.NewServeMux()
	Register(mux)
	handler := auth.Middleware(mux, nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/download/f.txt", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "hi" {
		t.Fatalf("public download through the middleware: status = %d body = %q", rec.Code, rec.Body.String())
	}
}
