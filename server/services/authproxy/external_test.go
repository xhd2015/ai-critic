package authproxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

// externalFixture is one hop in front of a backend, with a fake verifier.
type externalFixture struct {
	hop      http.Handler
	backend  *httptest.Server
	verifier *httptest.Server
	calls    atomic.Int64
	// seen is what the backend received on its last request.
	seen atomic.Value
	// secret reports the service secret the verifier last received.
	secret func() string
}

func newExternalFixture(t *testing.T, verdict map[string]any) *externalFixture {
	t.Helper()
	f := &externalFixture{}
	f.backend = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.seen.Store(map[string]string{
			"user":          r.Header.Get(UserHeader),
			"authorization": r.Header.Get("Authorization"),
		})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(f.backend.Close)

	var secret string
	f.verifier = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		secret = r.Header.Get("X-Eluc-Packed-Secret")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(verdict)
	}))
	t.Cleanup(f.verifier.Close)

	backendURL, err := url.Parse(f.backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg := normalizeConfig(Config{
		BackendURL:       backendURL.String(),
		AuthServer:       f.verifier.URL,
		AuthServerSecret: "hop-secret",
	})
	hop, err := newHandler(cfg, backendURL)
	if err != nil {
		t.Fatal(err)
	}
	f.hop = hop
	f.secret = func() string { return secret }
	return f
}

func (f *externalFixture) do(method, target, token string, extra http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for name, values := range extra {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	rec := httptest.NewRecorder()
	f.hop.ServeHTTP(rec, req)
	return rec
}

func (f *externalFixture) lastSeen() map[string]string {
	raw, _ := f.seen.Load().(map[string]string)
	return raw
}

func TestExternalAuthForwardsTheVerifiedUser(t *testing.T) {
	f := newExternalFixture(t, map[string]any{"valid": true, "user": "alice", "expiresAt": "2026-12-16T09:19:29Z"})

	rec := f.do(http.MethodGet, "/v1/models", "token-1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	seen := f.lastSeen()
	if seen["user"] != "alice" {
		t.Fatalf("%s = %q, want alice", UserHeader, seen["user"])
	}
	if seen["authorization"] != "" {
		t.Fatalf("the token reached the backend: %q", seen["authorization"])
	}
	if got := f.secret(); got != "hop-secret" {
		t.Fatalf("verifier saw secret %q", got)
	}
}

func TestExternalAuthRejectsAndNeverForwards(t *testing.T) {
	f := newExternalFixture(t, map[string]any{"valid": false, "state": "expired"})
	// A browser GET with no Accept is sent to the login page; a client that
	// asks for JSON gets the status. Both are the same decision.
	if rec := f.do(http.MethodGet, "/v1/models", "stale", nil); rec.Code != http.StatusFound {
		t.Fatalf("browser: status = %d, want a redirect to the login page", rec.Code)
	}
	rec := f.do(http.MethodGet, "/v1/models", "stale", http.Header{"Accept": {"application/json"}})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if f.lastSeen() != nil {
		t.Fatal("an unverified request reached the backend")
	}

	// No token at all is the login-page path, not the verifier's business.
	before := f.calls.Load()
	rec = f.do(http.MethodGet, "/v1/models", "", http.Header{"Accept": {"application/json"}})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token: status = %d, want 401", rec.Code)
	}
	if f.calls.Load() != before {
		t.Fatal("a request with no token called the verifier")
	}
}

func TestExternalAuthFailureIsUnavailableNotOpen(t *testing.T) {
	f := newExternalFixture(t, map[string]any{"valid": true, "user": "alice"})
	f.verifier.Close()
	rec := f.do(http.MethodGet, "/v1/models", "token-1", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 when the verifier cannot be reached", rec.Code)
	}
	if f.lastSeen() != nil {
		t.Fatal("the backend was reached without a verdict")
	}
}

func TestExternalAuthCachesVerdicts(t *testing.T) {
	f := newExternalFixture(t, map[string]any{"valid": true, "user": "alice"})
	for i := 0; i < 5; i++ {
		if rec := f.do(http.MethodGet, "/v1/models", "token-1", nil); rec.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i, rec.Code)
		}
	}
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("verifier calls = %d, want 1 within the cache window", got)
	}
	if rec := f.do(http.MethodGet, "/v1/models", "token-2", nil); rec.Code != http.StatusOK {
		t.Fatalf("another token: %d", rec.Code)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("verifier calls = %d, want a separate verdict per token", got)
	}
}

// A client must not be able to choose the identity the backend sees.
func TestExternalAuthOverwritesAClientSuppliedUser(t *testing.T) {
	f := newExternalFixture(t, map[string]any{"valid": true, "user": "alice"})
	rec := f.do(http.MethodGet, "/v1/models", "token-1", http.Header{UserHeader: {"root"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if seen := f.lastSeen(); seen["user"] != "alice" {
		t.Fatalf("%s = %q, want the verified alice", UserHeader, seen["user"])
	}
}

// A mapping that checks tokens locally does not know who the caller is, so it
// must not invent an identity for the upstream.
func TestLocalAuthForwardsNoUser(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get(UserHeader); got != "" {
			t.Errorf("%s = %q, a local mapping must not forward an identity", UserHeader, got)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	backendURL, _ := url.Parse(backend.URL)
	cfg := normalizeConfig(Config{BackendURL: backendURL.String(), TokenMode: TokenModeCustom, CustomToken: "local-token"})
	hop, err := newHandler(cfg, backendURL)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer local-token")
	req.Header.Set(UserHeader, "root")
	rec := httptest.NewRecorder()
	hop.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}
