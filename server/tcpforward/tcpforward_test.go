package tcpforward

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/server/auth"
	"github.com/xhd2015/ai-critic/server/config"
)

// echoTarget starts a TCP listener that echoes everything it reads.
func echoTarget(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// tunnelServer mounts the endpoint the way the server does (a mux, optionally
// behind the bearer-token middleware).
func tunnelServer(t *testing.T, withAuth bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	RegisterAPI(mux)
	var h http.Handler = mux
	if withAuth {
		creds := filepath.Join(t.TempDir(), "credentials")
		if err := os.WriteFile(creds, []byte("test-token\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		auth.SetCredentialsFile(creds)
		t.Cleanup(func() { auth.SetCredentialsFile(config.CredentialsFile) })
		h = auth.Middleware(mux, nil)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func wsEndpoint(base, target string) string {
	ws := strings.Replace(base, "http://", "ws://", 1)
	return ws + Endpoint + "?target=" + url.QueryEscape(target)
}

func dialTunnel(t *testing.T, base, target string, hdr http.Header) *websocket.Conn {
	t.Helper()
	ws, resp, err := websocket.DefaultDialer.Dial(wsEndpoint(base, target), hdr)
	if err != nil {
		status := 0
		body := ""
		if resp != nil {
			status = resp.StatusCode
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			body = string(b)
		}
		t.Fatalf("dial tunnel: %v (status %d, body %q)", err, status, body)
	}
	t.Cleanup(func() { _ = ws.Close() })
	return ws
}

// readN reads binary frames until n bytes arrived.
func readN(t *testing.T, ws *websocket.Conn, n int) []byte {
	t.Helper()
	out := make([]byte, 0, n)
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for len(out) < n {
		mt, data, err := ws.ReadMessage()
		if err != nil {
			t.Fatalf("read %d of %d bytes: %v", len(out), n, err)
		}
		if mt != websocket.BinaryMessage {
			t.Fatalf("unexpected message type %d", mt)
		}
		out = append(out, data...)
	}
	return out
}

// TestTCPForwardSplicesBytes: both directions carry the payload unchanged,
// including a chunk bigger than one read buffer.
func TestTCPForwardSplicesBytes(t *testing.T) {
	srv := tunnelServer(t, false)
	target := echoTarget(t)
	ws := dialTunnel(t, srv.URL, target, nil)

	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if got := string(readN(t, ws, 4)); got != "ping" {
		t.Fatalf("echo = %q", got)
	}

	big := make([]byte, 64*1024)
	for i := range big {
		big[i] = byte(i % 251)
	}
	if err := ws.WriteMessage(websocket.BinaryMessage, big); err != nil {
		t.Fatal(err)
	}
	got := readN(t, ws, len(big))
	if string(got) != string(big) {
		t.Fatalf("64 KiB round trip differs (%d bytes back)", len(got))
	}
}

// TestTCPForwardHalfClose: a text "end" is the client's FIN. The target only
// answers once it has read everything, so the reply proves the half-close
// reached it without tearing down the other direction.
func TestTCPForwardHalfClose(t *testing.T) {
	srv := tunnelServer(t, false)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		data, _ := io.ReadAll(c) // waits for the FIN
		_, _ = c.Write([]byte("reply:" + string(data)))
	}()

	ws := dialTunnel(t, srv.URL, ln.Addr().String(), nil)
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, []byte(endFrame)); err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got strings.Builder
	sawEnd := false
	for {
		mt, data, err := ws.ReadMessage()
		if err != nil {
			break
		}
		switch mt {
		case websocket.BinaryMessage:
			got.Write(data)
		case websocket.TextMessage:
			if string(data) != endFrame {
				t.Fatalf("unexpected control message %q", data)
			}
			sawEnd = true
		}
		if sawEnd {
			break
		}
	}
	if got.String() != "reply:ping" {
		t.Fatalf("reply = %q, want reply:ping", got.String())
	}
	if !sawEnd {
		t.Fatal("the server never sent its own end frame")
	}
}

// TestTCPForwardDialFailure: a target that refuses is a plain 502 with the dial
// error in it — no upgrade, so the client can print the reason.
func TestTCPForwardDialFailure(t *testing.T) {
	srv := tunnelServer(t, false)

	// grab a port and close it, so nothing is listening there
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	_, resp, err := websocket.DefaultDialer.Dial(wsEndpoint(srv.URL, addr), nil)
	if err == nil {
		t.Fatal("expected the dial to fail")
	}
	if resp == nil {
		t.Fatalf("no HTTP response: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	var body struct {
		Error string `json:"error"`
	}
	if derr := json.NewDecoder(resp.Body).Decode(&body); derr != nil {
		t.Fatalf("decode body: %v", derr)
	}
	if !strings.Contains(body.Error, "dial tcp") {
		t.Fatalf("error = %q, want the dial error", body.Error)
	}
}

// TestTCPForwardBadTarget: the shape is checked before anything dials.
func TestTCPForwardBadTarget(t *testing.T) {
	srv := tunnelServer(t, false)
	for _, target := range []string{"", "nope", "127.0.0.1:0", "127.0.0.1:70000", "127.0.0.1:abc", "127.0.0.1 :80", ":80"} {
		resp, err := http.Get(srv.URL + Endpoint + "?target=" + url.QueryEscape(target))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("target %q: status = %d, want 400 (%s)", target, resp.StatusCode, body)
		}
	}
}

// TestTCPForwardNeedsToken: the endpoint sits under /api/, so the bearer-token
// middleware guards it like every other remote-agent call.
func TestTCPForwardNeedsToken(t *testing.T) {
	srv := tunnelServer(t, true)
	target := echoTarget(t)

	resp, err := http.Get(srv.URL + Endpoint + "?target=" + url.QueryEscape(target))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", resp.StatusCode)
	}

	ws := dialTunnel(t, srv.URL, target, http.Header{"Authorization": {"Bearer test-token"}})
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if got := string(readN(t, ws, 2)); got != "hi" {
		t.Fatalf("echo = %q", got)
	}
}

// TestTCPForwardWSCloseClosesTarget: closing the socket ends the target
// connection instead of leaving it parked on the server.
func TestTCPForwardWSCloseClosesTarget(t *testing.T) {
	srv := tunnelServer(t, false)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	closed := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			closed <- err
			return
		}
		_, copyErr := io.Copy(io.Discard, c)
		_ = c.Close()
		closed <- copyErr
	}()

	ws := dialTunnel(t, srv.URL, ln.Addr().String(), nil)
	if err := ws.WriteMessage(websocket.BinaryMessage, []byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = ws.Close()

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("the target connection stayed open after the WebSocket closed")
	}
}

// TestValidateTarget pins the accepted shape.
func TestValidateTarget(t *testing.T) {
	ok := []string{"127.0.0.1:80", "db.uat:5432", "[::1]:8080", "host.example:65535"}
	for _, target := range ok {
		if err := validateTarget(target); err != nil {
			t.Fatalf("target %q rejected: %v", target, err)
		}
	}
	bad := []string{"", "nope", "127.0.0.1:0", "127.0.0.1:65536", ":80", "127.0.0.1:80 ", "a b:80", strings.Repeat("h", 254) + ":80"}
	for _, target := range bad {
		if err := validateTarget(target); err == nil {
			t.Fatalf("target %q accepted, want an error", target)
		}
	}
}
