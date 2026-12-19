package tunnel

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/server/tunnelauth"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	m := NewManager(filepath.Join(t.TempDir(), "tunnel.json"))
	t.Cleanup(func() { _ = m.Stop() })
	return m
}

func newTestServer(t *testing.T, m *Manager) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	RegisterAPIWithManager(mux, m)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func fingerprintHeader(t *testing.T) string {
	t.Helper()
	fp, err := tunnelauth.New(time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := tunnelauth.Encode(fp)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func signURL(t *testing.T, srv *httptest.Server, name string) SignResponse {
	t.Helper()
	body, _ := json.Marshal(SignRequest{Name: name, BaseURL: "https://macmini.example"})
	resp, err := http.Post(srv.URL+"/api/tunnel/sign", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("sign status %d: %s", resp.StatusCode, data)
	}
	var out SignResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func registerWSURL(base string, token, name string) (string, error) {
	u, err := BuildSignedURL(base, token, name)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return "", err
	}
	parsed.Scheme = strings.Replace(parsed.Scheme, "http", "ws", 1)
	return parsed.String(), nil
}

func TestRegisterGatesAndPeerLifecycle(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)
	signed := signURL(t, srv, "work.dev")
	wsBase := strings.Replace(srv.URL, "http", "ws", 1)

	wsURL, err := registerWSURL(wsBase, signed.Token, "work.dev")
	if err != nil {
		t.Fatal(err)
	}

	// Gate 1: no fingerprint -> 403.
	_, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing fingerprint: err=%v resp=%v", err, statusOf(resp))
	}
	// Gate 1: stale date -> 403.
	stale, _ := tunnelauth.New(time.Now().Add(-48*time.Hour), nil)
	staleEnc, _ := tunnelauth.Encode(stale)
	hdr := http.Header{}
	hdr.Set(tunnelauth.HeaderName, staleEnc)
	_, resp, err = websocket.DefaultDialer.Dial(wsURL, hdr)
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("stale fingerprint: err=%v resp=%v", err, statusOf(resp))
	}

	// Gate 2: wrong token -> 401.
	goodHeader := http.Header{}
	goodHeader.Set(tunnelauth.HeaderName, fingerprintHeader(t))
	badURL, _ := registerWSURL(wsBase, strings.Repeat("A", 43), "work.dev")
	_, resp, err = websocket.DefaultDialer.Dial(badURL, goodHeader)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: err=%v resp=%v", err, statusOf(resp))
	}

	// Name bound to another peer -> 401.
	otherURL, _ := registerWSURL(wsBase, signed.Token, "other.peer")
	_, resp, err = websocket.DefaultDialer.Dial(otherURL, goodHeader)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("name mismatch: err=%v resp=%v", err, statusOf(resp))
	}

	// Valid client connects.
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, goodHeader)
	if err != nil {
		t.Fatalf("dial valid: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(Frame{Type: FrameHello, Name: "work.dev", Host: "wd-host", Version: "test"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		peers := m.Peers()
		if len(peers) == 1 && peers[0].Name == "work.dev" && peers[0].Host == "wd-host" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("peer not registered: %+v", peers)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Status endpoint exposes the token URL and the peer.
	resp2, err := http.Get(srv.URL + "/api/tunnel/status?base_url=https://macmini.example")
	if err != nil {
		t.Fatal(err)
	}
	var status StatusResponse
	if err := json.NewDecoder(resp2.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if len(status.Peers) != 1 || status.Peers[0].Name != "work.dev" {
		t.Fatalf("status peers = %+v", status.Peers)
	}
	if len(status.Tokens) != 1 || !strings.Contains(status.Tokens[0].URL, "token="+signed.Token) {
		t.Fatalf("status tokens = %+v", status.Tokens)
	}

	// Closing the connection removes the peer.
	conn.Close()
	deadline = time.Now().Add(3 * time.Second)
	for len(m.Peers()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("peer not removed after close: %+v", m.Peers())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func statusOf(resp *http.Response) int {
	if resp == nil {
		return 0
	}
	return resp.StatusCode
}

func TestExecThroughTunnel(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)
	signed := signURL(t, srv, "work.dev")
	wsURL, err := registerWSURL(strings.Replace(srv.URL, "http", "ws", 1), signed.Token, "work.dev")
	if err != nil {
		t.Fatal(err)
	}
	hdr := http.Header{}
	hdr.Set(tunnelauth.HeaderName, fingerprintHeader(t))
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Fake peer answers every exec frame with one stdout chunk and an exit.
	var writeMu chan struct{} = make(chan struct{}, 1)
	writeMu <- struct{}{}
	go func() {
		for {
			var f Frame
			if err := conn.ReadJSON(&f); err != nil {
				return
			}
			if f.Type != FrameExec {
				continue
			}
			<-writeMu
			_ = conn.WriteJSON(Frame{Type: FrameStdout, ID: f.ID, Data: "hello " + strings.Join(f.Argv, " ")})
			_ = conn.WriteJSON(Frame{Type: FrameExit, ID: f.ID, Code: 3})
			writeMu <- struct{}{}
		}
	}()

	// Wait until the server sees the peer.
	deadline := time.Now().Add(3 * time.Second)
	for m.PeerCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("peer not visible")
		}
		time.Sleep(10 * time.Millisecond)
	}

	body, _ := json.Marshal(ExecRequest{Tunnel: "work.dev", Argv: []string{"echo", "hi"}})
	resp, err := http.Post(srv.URL+"/api/tunnel/exec", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("exec status %d: %s", resp.StatusCode, data)
	}
	scanner := bufio.NewScanner(resp.Body)
	var events []Event
	for scanner.Scan() {
		var ev Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			t.Fatalf("bad event %q: %v", scanner.Text(), err)
		}
		if ev.Type == "heartbeat" {
			continue
		}
		events = append(events, ev)
	}
	if len(events) < 2 || events[0].Type != "stdout" || !strings.Contains(events[0].Data, "echo hi") || events[len(events)-1].Type != "exit" || events[len(events)-1].Code != 3 {
		t.Fatalf("events = %+v", events)
	}
}

func TestExecUnknownPeer(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)
	body, _ := json.Marshal(ExecRequest{Tunnel: "nope", Argv: []string{"echo", "hi"}})
	resp, err := http.Post(srv.URL+"/api/tunnel/exec", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(data), `"type":"error"`) || !strings.Contains(string(data), "not connected") {
		t.Fatalf("body = %s", data)
	}
}

func TestTokenStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tunnel.json")
	s := NewStore(path)
	tok, err := s.Sign("work.dev", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(tok.Token, "work.dev"); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if err := s.Authorize(tok.Token, "other"); err != ErrNameMismatch {
		t.Fatalf("expected name mismatch, got %v", err)
	}
	if err := s.Authorize("short", "work.dev"); err != ErrInvalidToken {
		t.Fatalf("expected invalid token, got %v", err)
	}
	// Rotate drops the old token.
	tok2, err := s.Sign("", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(tok.Token, "work.dev"); err != ErrInvalidToken {
		t.Fatalf("old token should be invalid, got %v", err)
	}
	if err := s.Authorize(tok2.Token, "any.name"); err != nil {
		t.Fatalf("unbound token should allow any name: %v", err)
	}
	// Expiry.
	exp, err := s.Sign("", time.Millisecond, false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := s.Authorize(exp.Token, "work.dev"); err != ErrTokenExpired {
		t.Fatalf("expected expired, got %v", err)
	}
	// Persisted reload sees the same token.
	if err := s.Revoke(""); err != nil {
		t.Fatal(err)
	}
	if err := s.Authorize(tok2.Token, "any.name"); err != ErrInvalidToken {
		t.Fatal("revoke all should drop tokens")
	}
}
