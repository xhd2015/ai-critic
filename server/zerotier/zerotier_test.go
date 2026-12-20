package zerotier

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "0123456789abcdef01234567"

type fakeDaemon struct {
	mu          sync.Mutex
	joinBody    string
	joined      bool
	lease       string
	authHeader  string
	requestHits int
	srv         *httptest.Server
	port        int
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	f := &fakeDaemon{
		joined: true,
		lease:  "10.200.241.196/24",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requestHits++
		f.authHeader = r.Header.Get("X-ZT1-Auth")
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"address":           "07b0c2eb4c",
			"version":           "1.16.2",
			"online":            true,
			"tcpFallbackActive": false,
			"port":              9993,
		})
	})
	mux.HandleFunc("/network", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.joined {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"nwid":              "a581878f7da405a1",
			"name":              "mac-mini",
			"status":            "OK",
			"type":              "PRIVATE",
			"assignedAddresses": []string{f.lease},
			"portDeviceName":    "feth1234",
			"allowDNS":          false,
			"dnsServers":        []string{"10.53.2.3"},
		}})
	})
	mux.HandleFunc("/network/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := strings.TrimPrefix(r.URL.Path, "/network/")
		switch r.Method {
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			f.joinBody = string(body)
			f.joined = true
			_, _ = w.Write([]byte("{}"))
		case http.MethodDelete:
			f.joined = false
			_, _ = w.Write([]byte("{}"))
		case http.MethodGet:
			if !f.joined || id != "a581878f7da405a1" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"nwid":              id,
				"status":            "OK",
				"assignedAddresses": []string{f.lease},
				"allowDNS":          false,
			})
		}
	})
	mux.HandleFunc("/peer", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"address": "c93e5a1b02",
			"role":    "LEAF",
			"version": "1.16.2",
			"paths": []map[string]any{{
				"address":   "1.2.3.4/9993",
				"active":    true,
				"preferred": true,
				"latency":   34,
				"relay":     false,
			}},
		}})
	})
	f.srv = httptest.NewServer(mux)
	host, portStr, err := net.SplitHostPort(strings.TrimPrefix(f.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	if host != "127.0.0.1" {
		t.Fatalf("httptest host = %q", host)
	}
	f.port, _ = strconv.Atoi(portStr)
	t.Cleanup(f.srv.Close)
	return f
}

func newTestManager(t *testing.T, daemon *fakeDaemon, tokenReadable bool) *Manager {
	t.Helper()
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "authtoken.secret")
	if tokenReadable {
		if err := os.WriteFile(tokenPath, []byte(testToken+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	portPath := filepath.Join(dir, "zerotier-one.port")
	if daemon != nil {
		if err := os.WriteFile(portPath, []byte(strconv.Itoa(daemon.port)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	m := NewManager(tokenPath, portPath)
	m.pollInterval = time.Millisecond
	m.joinWaitCap = 100 * time.Millisecond
	return m
}

func TestStatusLockedDoesNotRunSudoOrContactDaemon(t *testing.T) {
	daemon := newFakeDaemon(t)
	m := newTestManager(t, daemon, false)
	m.store.read = func(context.Context, string, string) (string, error) {
		t.Fatal("status must not read the token with sudo")
		return "", ErrTokenUnreadable
	}
	st, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !st.Installed || st.Access != AccessLocked {
		t.Fatalf("status = %#v", st)
	}
	if st.TokenMasked != "" {
		t.Fatalf("locked status leaked token mask: %q", st.TokenMasked)
	}
	daemon.mu.Lock()
	hits := daemon.requestHits
	daemon.mu.Unlock()
	if hits != 0 {
		t.Fatalf("locked status contacted daemon %d times", hits)
	}
}

func TestUnlockReadsTokenOnlyOnExplicitCallAndMasksIt(t *testing.T) {
	daemon := newFakeDaemon(t)
	m := newTestManager(t, daemon, false)
	var gotPassword string
	m.store.read = func(_ context.Context, path, password string) (string, error) {
		gotPassword = password
		if !strings.HasSuffix(path, "authtoken.secret") {
			t.Fatalf("token path = %q", path)
		}
		return testToken, nil
	}
	if _, err := m.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotPassword != "" {
		t.Fatal("Status() must not unlock")
	}
	masked, err := m.Unlock(context.Background(), "secret-password")
	if err != nil {
		t.Fatalf("Unlock() error = %v", err)
	}
	if gotPassword != "secret-password" {
		t.Fatalf("password passed to reader = %q", gotPassword)
	}
	if !strings.HasSuffix(masked, testToken[len(testToken)-4:]) || strings.Contains(masked, testToken) {
		t.Fatalf("masked token = %q", masked)
	}
	st, err := m.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Access != AccessReady || st.TokenMasked != masked {
		t.Fatalf("status after unlock = %#v", st)
	}
	if st.TokenMasked == testToken || strings.Contains(st.TokenMasked, testToken) {
		t.Fatalf("full token leaked: %q", st.TokenMasked)
	}
	if daemon.authHeader != testToken {
		t.Fatalf("auth header = %q, want token", daemon.authHeader)
	}
}

func TestSudoRejectedKeepsTokenLocked(t *testing.T) {
	daemon := newFakeDaemon(t)
	m := newTestManager(t, daemon, false)
	m.store.read = func(context.Context, string, string) (string, error) {
		return "", ErrSudoPasswordRejected
	}
	if _, err := m.Unlock(context.Background(), "wrong"); !errors.Is(err, ErrSudoPasswordRejected) {
		t.Fatalf("Unlock() error = %v", err)
	}
	if _, _, ready := m.store.Access(); ready {
		t.Fatal("token became ready after rejected sudo")
	}
}

func TestStatusParsesNetworksPeersAndDaemon(t *testing.T) {
	daemon := newFakeDaemon(t)
	m := newTestManager(t, daemon, true)
	st, err := m.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Installed || st.Access != AccessReady {
		t.Fatalf("status = %#v", st)
	}
	if !st.Daemon.Running || st.Daemon.NodeID != "07b0c2eb4c" || st.Daemon.Version != "1.16.2" {
		t.Fatalf("daemon = %#v", st.Daemon)
	}
	if len(st.Networks) != 1 {
		t.Fatalf("networks = %#v", st.Networks)
	}
	nw := st.Networks[0]
	if nw.ID != "a581878f7da405a1" || len(nw.Assignments) != 1 || nw.Assignments[0] != "10.200.241.196/24" || nw.Interface != "feth1234" {
		t.Fatalf("network = %#v", nw)
	}
	if len(nw.DNSServers) != 1 || nw.DNSServers[0] != "10.53.2.3" {
		t.Fatalf("dns servers = %#v", nw.DNSServers)
	}
	if len(st.Peers) != 1 || st.Peers[0].Path != "DIRECT" || st.Peers[0].LatencyMs != 34 {
		t.Fatalf("peers = %#v", st.Peers)
	}
}

func TestJoinStreamSetsAllowDNSFalseAndReturnsIP(t *testing.T) {
	daemon := newFakeDaemon(t)
	daemon.joined = false
	m := newTestManager(t, daemon, true)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/zerotier/join/stream", strings.NewReader(`{"networkId":"a581878f7da405a1","waitSeconds":1}`))
	req.Header.Set("Content-Type", "application/json")
	m.handleJoinStream(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"type":"section"`, `"type":"progress"`, `"type":"done"`, `"networkId":"a581878f7da405a1"`, `"ip":"10.200.241.196/24"`, `"allowDNS":false`} {
		if !strings.Contains(body, want) {
			t.Fatalf("stream body missing %s:\n%s", want, body)
		}
	}
	daemon.mu.Lock()
	joinBody := daemon.joinBody
	daemon.mu.Unlock()
	if !strings.Contains(joinBody, `"allowDNS":false`) || !strings.Contains(joinBody, `"allowManaged":true`) {
		t.Fatalf("join body = %q", joinBody)
	}
}

func TestJoinRejectsInvalidIDAndLockedToken(t *testing.T) {
	daemon := newFakeDaemon(t)
	m := newTestManager(t, daemon, false)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/zerotier/join/stream", strings.NewReader(`{"networkId":"not-a-network"}`))
	m.handleJoinStream(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/zerotier/join/stream", strings.NewReader(`{"networkId":"a581878f7da405a1"}`))
	m.handleJoinStream(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "token_locked") {
		t.Fatalf("locked status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLeaveAndDaemonStream(t *testing.T) {
	daemon := newFakeDaemon(t)
	m := newTestManager(t, daemon, true)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/zerotier/leave", strings.NewReader(`{"networkId":"a581878f7da405a1"}`))
	m.handleLeave(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("leave status = %d body=%s", rec.Code, rec.Body.String())
	}
	daemon.mu.Lock()
	joined := daemon.joined
	daemon.mu.Unlock()
	if joined {
		t.Fatal("leave did not call daemon DELETE")
	}

	var gotAction, gotPassword string
	m.runPrivileged = func(_ context.Context, password, action string) (string, error) {
		gotAction, gotPassword = action, password
		return "", nil
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/zerotier/daemon/stream", strings.NewReader(`{"action":"restart","password":"pw"}`))
	req.RemoteAddr = "192.0.2.10:5000"
	req.Header.Set("X-Forwarded-Proto", "https")
	m.handleDaemonStream(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":"done"`) {
		t.Fatalf("daemon stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotAction != "restart" || gotPassword != "pw" {
		t.Fatalf("privileged call = (%q,%q)", gotAction, gotPassword)
	}
}

func TestAccessRequiresSecureTransportAndReturnsMaskOnly(t *testing.T) {
	daemon := newFakeDaemon(t)
	m := newTestManager(t, daemon, false)
	m.store.read = func(context.Context, string, string) (string, error) { return testToken, nil }

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/zerotier/access", strings.NewReader(`{"password":"pw"}`))
	req.RemoteAddr = "192.0.2.10:5000"
	m.handleAccess(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("insecure access status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/zerotier/access", strings.NewReader(`{"password":"pw"}`))
	req.Header.Set("X-Forwarded-Proto", "https")
	m.handleAccess(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("access status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), testToken) {
		t.Fatalf("access response leaked full token: %s", rec.Body.String())
	}
	var out accessResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Access != AccessReady || out.TokenMasked == "" {
		t.Fatalf("access response = %#v", out)
	}
}

func recordSudoCalls(t *testing.T, results map[string]struct {
	out string
	err error
}) *[]string {
	t.Helper()
	old := sudoRunFixed
	var calls []string
	sudoRunFixed = func(_ context.Context, _ string, name string, args ...string) (string, error) {
		key := name + " " + strings.Join(args, " ")
		calls = append(calls, key)
		if r, ok := results[key]; ok {
			return r.out, r.err
		}
		return "", nil
	}
	t.Cleanup(func() { sudoRunFixed = old })
	return &calls
}

func TestDarwinStartEnablesAndBootstrapsDisabledJob(t *testing.T) {
	calls := recordSudoCalls(t, nil)
	if _, err := darwinZeroTierStart(context.Background(), "pw"); err != nil {
		t.Fatalf("darwinZeroTierStart() error = %v", err)
	}
	got := strings.Join(*calls, " | ")
	want := "launchctl enable " + darwinZeroTierLabel + " | launchctl bootstrap system " + darwinZeroTierPlist
	if got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestDarwinStartFallsBackToKickstartWhenAlreadyBootstrapped(t *testing.T) {
	calls := recordSudoCalls(t, map[string]struct {
		out string
		err error
	}{
		"launchctl bootstrap system " + darwinZeroTierPlist: {out: "service already loaded", err: errors.New("exit status 5")},
	})
	if _, err := darwinZeroTierStart(context.Background(), "pw"); err != nil {
		t.Fatalf("darwinZeroTierStart() error = %v", err)
	}
	got := strings.Join(*calls, " | ")
	if !strings.HasSuffix(got, "launchctl kickstart "+darwinZeroTierLabel) {
		t.Fatalf("calls = %q, want kickstart fallback", got)
	}
}

func TestDarwinStartStopsOnSudoRejection(t *testing.T) {
	calls := recordSudoCalls(t, map[string]struct {
		out string
		err error
	}{
		"launchctl enable " + darwinZeroTierLabel: {err: ErrSudoPasswordRejected},
	})
	if _, err := darwinZeroTierStart(context.Background(), "pw"); !errors.Is(err, ErrSudoPasswordRejected) {
		t.Fatalf("error = %v, want ErrSudoPasswordRejected", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls after rejected sudo = %v", *calls)
	}
}
