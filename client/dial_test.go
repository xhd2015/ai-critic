package client

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/server/tunnel"
	"github.com/xhd2015/ai-critic/server/tunnelauth"
)

// tunnelTestWorld is an owner server (the Tunnel Service), a fake peer that
// forwards a dial to a target server, and the target itself. It exists to prove
// the client seam: UseTunnel replaces nothing but the dialer, and HTTP, SSE and
// a WebSocket upgrade all arrive on the target.
type tunnelTestWorld struct {
	owner *Client
}

func newTunnelTestWorld(t *testing.T, target http.Handler) *tunnelTestWorld {
	t.Helper()

	targetSrv := httptest.NewServer(target)
	t.Cleanup(targetSrv.Close)

	m := tunnel.NewManager(t.TempDir() + "/tunnel.json")
	t.Cleanup(func() { _ = m.Stop() })
	mux := http.NewServeMux()
	tunnel.RegisterAPIWithManager(mux, m)
	ownerSrv := httptest.NewServer(mux)
	t.Cleanup(ownerSrv.Close)

	// Sign a peer name and connect a fake peer that forwards to the target.
	body, _ := json.Marshal(tunnel.SignRequest{Name: "work.dev", BaseURL: "https://owner.example"})
	resp, err := http.Post(ownerSrv.URL+"/api/tunnel/sign", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	var signed tunnel.SignResponse
	if err := json.NewDecoder(resp.Body).Decode(&signed); err != nil {
		t.Fatalf("decode sign: %v", err)
	}
	resp.Body.Close()

	regURL, err := tunnel.BuildSignedURL(strings.Replace(ownerSrv.URL, "http", "ws", 1), signed.Token, "work.dev")
	if err != nil {
		t.Fatalf("build signed url: %v", err)
	}
	fp, err := tunnelauth.New(time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := tunnelauth.Encode(fp)
	if err != nil {
		t.Fatal(err)
	}
	hdr := http.Header{}
	hdr.Set(tunnelauth.HeaderName, enc)
	peerConn, _, err := websocket.DefaultDialer.Dial(regURL, hdr)
	if err != nil {
		t.Fatalf("register peer: %v", err)
	}
	t.Cleanup(func() { _ = peerConn.Close() })
	if err := peerConn.WriteJSON(tunnel.Frame{Type: tunnel.FrameHello, Name: "work.dev", Host: "peer", Caps: []string{tunnel.CapDial}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for m.PeerCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("peer not visible to owner")
		}
		time.Sleep(5 * time.Millisecond)
	}

	targetURL, _ := url.Parse(targetSrv.URL)
	go runFakeForwardingPeer(peerConn, targetURL.Host)

	c := New(ownerSrv.URL, "owner-token")
	c.UseTunnel("work.dev")
	return &tunnelTestWorld{owner: c}
}

// runFakeForwardingPeer reads tunnel frames and pipes each dial stream to the
// target host, which is what a real peer does with its --forward address.
func runFakeForwardingPeer(conn *websocket.Conn, targetAddr string) {
	var mu sync.Mutex
	send := func(f tunnel.Frame) {
		mu.Lock()
		defer mu.Unlock()
		_ = conn.WriteJSON(f)
	}
	streams := map[string]net.Conn{}
	for {
		var f tunnel.Frame
		if err := conn.ReadJSON(&f); err != nil {
			return
		}
		switch f.Type {
		case tunnel.FrameDial:
			conn, err := net.Dial("tcp", targetAddr)
			if err != nil {
				send(tunnel.Frame{Type: tunnel.FrameDialErr, ID: f.ID, Message: err.Error()})
				continue
			}
			streams[f.ID] = conn
			send(tunnel.Frame{Type: tunnel.FrameDialOK, ID: f.ID})
			go func(id string, conn net.Conn) {
				buf := make([]byte, 32<<10)
				for {
					n, err := conn.Read(buf)
					if n > 0 {
						payload := make([]byte, n)
						copy(payload, buf[:n])
						send(tunnel.Frame{Type: tunnel.FrameData, ID: id, Payload: payload})
					}
					if err != nil {
						send(tunnel.Frame{Type: tunnel.FrameEOF, ID: id})
						return
					}
				}
			}(f.ID, conn)
		case tunnel.FrameData:
			if conn := streams[f.ID]; conn != nil {
				_, _ = conn.Write(f.Payload)
			}
		case tunnel.FrameReset:
			if conn := streams[f.ID]; conn != nil {
				_ = conn.Close()
				delete(streams, f.ID)
			}
		}
	}
}

func TestUseTunnel_CarriesHTTP(t *testing.T) {
	w := newTunnelTestWorld(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/status" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "initialized": true})
	}))
	status, err := w.owner.AuthStatus()
	if err != nil {
		t.Fatalf("auth status through tunnel: %v", err)
	}
	if status.Status != "ok" || !status.Initialized {
		t.Fatalf("status = %+v", status)
	}
	if w.owner.Tunnel() != "work.dev" {
		t.Fatalf("Tunnel() = %q", w.owner.Tunnel())
	}
}

func TestUseTunnel_CarriesSSE(t *testing.T) {
	w := newTunnelTestWorld(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, msg := range []string{"one", "two"} {
			_, _ = io.WriteString(w, "data: "+msg+"\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	resp, err := w.owner.Do(mustRequest(t, w.owner, "/api/stream"))
	if err != nil {
		t.Fatalf("sse request: %v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read sse: %v", err)
	}
	if !strings.Contains(string(data), "data: one") || !strings.Contains(string(data), "data: two") {
		t.Fatalf("sse body = %q", data)
	}
}

func TestUseTunnel_CarriesWebSocketUpgrade(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	w := newTunnelTestWorld(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_ = conn.WriteMessage(mt, append([]byte("ws:"), data...))
		}
	}))
	wsURL, err := w.owner.wsEndpointURL("/api/ws")
	if err != nil {
		t.Fatalf("ws url: %v", err)
	}
	conn, _, err := w.owner.WSDialer().Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial through tunnel: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ws read: %v", err)
	}
	if string(data) != "ws:hi" {
		t.Fatalf("ws echo = %q", data)
	}
}

// TestUseTunnel_PlainClientStillDirect checks the seam is one-way: a client
// without UseTunnel keeps dialling its server directly.
func TestUseTunnel_PlainClientStillDirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "initialized": true})
	}))
	defer srv.Close()
	c := New(srv.URL, "t")
	if c.Tunnel() != "" {
		t.Fatalf("Tunnel() = %q, want empty", c.Tunnel())
	}
	if _, err := c.AuthStatus(); err != nil {
		t.Fatalf("direct auth status: %v", err)
	}
}

func mustRequest(t *testing.T, c *Client, path string) *http.Request {
	t.Helper()
	req, err := c.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	return req
}

// TestWSURLFollowsTunnel: a WebSocket URL built for a client carries the
// tunnel's scheme and host rules, so commands that dial their own socket do
// not have to rewrite Server.
func TestWSURLFollowsTunnel(t *testing.T) {
	query := url.Values{"replay": {"1"}}

	direct := New("https://owner.example", "tok")
	got, err := direct.WSURL("/api/event-bus/ws", query)
	if err != nil {
		t.Fatalf("direct WSURL: %v", err)
	}
	if want := "wss://owner.example/api/event-bus/ws?replay=1"; got != want {
		t.Fatalf("direct WSURL = %q, want %q", got, want)
	}

	tunnelled := New("https://owner.example", "tok")
	if err := tunnelled.UseTunnel("work.dev"); err != nil {
		t.Fatalf("UseTunnel: %v", err)
	}
	got, err = tunnelled.WSURL("/api/event-bus/ws", query)
	if err != nil {
		t.Fatalf("tunnelled WSURL: %v", err)
	}
	if want := "ws://owner.example/api/event-bus/ws?replay=1"; got != want {
		t.Fatalf("tunnelled WSURL = %q, want %q", got, want)
	}
}
