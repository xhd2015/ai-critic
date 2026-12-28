package agentcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/server/tunnel"
	"github.com/xhd2015/ai-critic/server/tunnelauth"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// tunnelDialWorld is an alias's server (the Tunnel Service owner) plus the
// server a dialled byte stream lands on (the pod). A run through the alias's
// tunnel reaches the pod; a run without a tunnel reaches the owner. The legacy
// /api/tunnel/exec route is recorded too: nothing may use it any more.
type tunnelDialWorld struct {
	owner *httptest.Server
	pod   *httptest.Server
	mgr   *tunnel.Manager

	mu          sync.Mutex
	ownerExecs  []client.ExecRequest
	ownerPaths  []string
	podExecs    []client.ExecRequest
	podWSExecs  [][]string
	podPaths    []string
	podFactsReq [][]byte
	pings       int
	podPings    int
	legacyExecs int
	dials       int
}

func newTunnelDialWorld(t *testing.T, gitRoot string) *tunnelDialWorld {
	t.Helper()
	w := &tunnelDialWorld{}
	w.mgr = tunnel.NewManager(filepath.Join(t.TempDir(), "tunnel.json"))
	t.Cleanup(func() { _ = w.mgr.Stop() })

	// The pod: the peer's own ai-critic server.
	podMux := http.NewServeMux()
	podMux.HandleFunc("/api/exec", func(rw http.ResponseWriter, r *http.Request) {
		var req client.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode pod exec request: %v", err)
			return
		}
		w.mu.Lock()
		w.podExecs = append(w.podExecs, req)
		w.mu.Unlock()
		writeTestExecEvent(t, rw, client.ExecEvent{Type: "stdout", Data: "executed\n"})
		writeTestExecEvent(t, rw, client.ExecEvent{Type: "exit"})
	})
	podMux.HandleFunc("/api/exec/ws", func(rw http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := upgrader.Upgrade(rw, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var req struct {
			Argv []string `json:"argv"`
		}
		_ = json.Unmarshal(data, &req)
		w.mu.Lock()
		w.podWSExecs = append(w.podWSExecs, req.Argv)
		w.mu.Unlock()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"exit","code":0}`))
	})
	podMux.HandleFunc("/ping", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.podPings++
		w.mu.Unlock()
		_, _ = rw.Write([]byte("pong"))
	})
	// Minimal files API so download and upload (HTTP chunk fallback) can be
	// driven through the tunnel: only the transport is under test.
	podMux.HandleFunc("/api/files/check", func(rw http.ResponseWriter, r *http.Request) {
		var req struct {
			Path string `json:"path"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"exists": true, "path": req.Path, "size": 5, "is_dir": false,
		})
	})
	podMux.HandleFunc("/api/files/download", func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write([]byte("hello"))
	})
	podMux.HandleFunc("/api/files/upload/ws", func(rw http.ResponseWriter, r *http.Request) {
		http.Error(rw, "no upload websocket on this server", http.StatusNotFound)
	})
	podMux.HandleFunc("/api/files/upload/init", func(rw http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(rw).Encode(map[string]any{"upload_id": "up-1", "received_chunks": []int{}})
	})
	podMux.HandleFunc("/api/files/upload/chunk", func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		rw.WriteHeader(http.StatusOK)
	})
	podMux.HandleFunc("/api/files/upload/complete", func(rw http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(rw).Encode(map[string]any{"status": "ok", "path": "/pod/uploaded.txt", "size": 5})
	})
	podMux.HandleFunc("/api/remote-agent/qemu/status/stream", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(rw, "data: {\"type\":\"progress\",\"name\":\"qemu_alive\",\"status\":\"ok\",\"detail\":\"yes\"}\n\n")
		fmt.Fprint(rw, "data: {\"type\":\"done\"}\n\n")
	})
	podMux.HandleFunc("/api/tunnel/status", func(rw http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(rw).Encode(map[string]any{})
	})
	podMux.HandleFunc("/api/event-bus/ws", func(rw http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := upgrader.Upgrade(rw, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"id":"evt-1","ts":"2026-01-01T00:00:00Z","type":"test.event","payload":{"ok":true}}`))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	if gitRoot != "" {
		gitHandler := gitp2p.NewHTTPHandler(gitp2p.HTTPOptions{
			Repos:     []string{gitRoot},
			CacheRoot: filepath.Join(t.TempDir(), "cache"),
		})
		podMux.Handle("/api/gitp2p/", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/facts") && r.Method == http.MethodPost {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				w.mu.Lock()
				w.podFactsReq = append(w.podFactsReq, body)
				w.mu.Unlock()
			}
			gitHandler.ServeHTTP(rw, r)
		}))
	}
	w.pod = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.podPaths = append(w.podPaths, r.URL.Path)
		w.mu.Unlock()
		podMux.ServeHTTP(rw, r)
	}))
	t.Cleanup(w.pod.Close)

	// The owner: the alias's server, carrying the Tunnel Service.
	ownerMux := http.NewServeMux()
	tunnel.RegisterAPIWithManager(ownerMux, w.mgr)
	ownerMux.HandleFunc("/ping", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.pings++
		w.mu.Unlock()
		_, _ = rw.Write([]byte("pong"))
	})
	ownerMux.HandleFunc("/api/exec", func(rw http.ResponseWriter, r *http.Request) {
		var req client.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode owner exec request: %v", err)
			return
		}
		w.mu.Lock()
		w.ownerExecs = append(w.ownerExecs, req)
		w.mu.Unlock()
		writeTestExecEvent(t, rw, client.ExecEvent{Type: "stdout", Data: "executed\n"})
		writeTestExecEvent(t, rw, client.ExecEvent{Type: "exit"})
	})
	ownerMux.HandleFunc("/api/tunnel/exec", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.legacyExecs++
		w.mu.Unlock()
		http.Error(rw, "legacy tunnel exec must not be used", http.StatusGone)
	})
	w.owner = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.ownerPaths = append(w.ownerPaths, r.URL.Path)
		w.mu.Unlock()
		ownerMux.ServeHTTP(rw, r)
	}))
	t.Cleanup(w.owner.Close)

	// A fake peer: forwards every dialled stream to the pod.
	tok, err := w.mgr.Store().Sign("work.dev", 0, false)
	if err != nil {
		t.Fatalf("sign peer: %v", err)
	}
	regURL, err := tunnel.BuildSignedURL(strings.Replace(w.owner.URL, "http", "ws", 1), tok.Token, "work.dev")
	if err != nil {
		t.Fatalf("build register url: %v", err)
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
	for w.mgr.PeerCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("peer not visible to owner")
		}
		time.Sleep(5 * time.Millisecond)
	}
	podURL, err := url.Parse(w.pod.URL)
	if err != nil {
		t.Fatal(err)
	}
	go w.runPeer(peerConn, podURL.Host)
	return w
}

// runPeer serves the dial frames of the fake peer: each stream connects to the
// pod and copies bytes both ways.
func (w *tunnelDialWorld) runPeer(conn *websocket.Conn, podAddr string) {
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
			w.mu.Lock()
			w.dials++
			w.mu.Unlock()
			pc, err := net.Dial("tcp", podAddr)
			if err != nil {
				send(tunnel.Frame{Type: tunnel.FrameDialErr, ID: f.ID, Message: err.Error()})
				continue
			}
			streams[f.ID] = pc
			send(tunnel.Frame{Type: tunnel.FrameDialOK, ID: f.ID})
			go func(id string, pc net.Conn) {
				buf := make([]byte, 32<<10)
				for {
					n, err := pc.Read(buf)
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
			}(f.ID, pc)
		case tunnel.FrameData:
			if pc := streams[f.ID]; pc != nil {
				_, _ = pc.Write(f.Payload)
			}
		case tunnel.FrameReset:
			if pc := streams[f.ID]; pc != nil {
				_ = pc.Close()
				delete(streams, f.ID)
			}
		}
	}
}

func (w *tunnelDialWorld) snapshot() (ownerExecs, podExecs []client.ExecRequest, podPaths []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]client.ExecRequest(nil), w.ownerExecs...),
		append([]client.ExecRequest(nil), w.podExecs...),
		append([]string(nil), w.podPaths...)
}

func (w *tunnelDialWorld) dialCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dials
}

func (w *tunnelDialWorld) pingCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pings
}

func (w *tunnelDialWorld) podPingCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.podPings
}

func (w *tunnelDialWorld) ownerPathList() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.ownerPaths...)
}

func (w *tunnelDialWorld) podPathList() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.podPaths...)
}

func (w *tunnelDialWorld) wsExecs() [][]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([][]string(nil), w.podWSExecs...)
}

func (w *tunnelDialWorld) legacyCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.legacyExecs
}

// seedTunnelAliases gives a subtest its own HOME and one owner server with two
// aliases: "work" records tunnel work.dev, "plain" records none. The server's
// token is saved, so neither alias warns.
func seedTunnelAliases(t *testing.T) (*tunnelDialWorld, string) {
	t.Helper()
	return seedTunnelAliasesWith(t, "")
}

func seedTunnelAliasesWith(t *testing.T, gitRoot string) (*tunnelDialWorld, string) {
	t.Helper()
	aliasTestEnv(t)
	world := newTunnelDialWorld(t, gitRoot)
	if res := runAliasCLIStdin(t, "tok\n", "config", "set", "--server", world.owner.URL, "--token-stdin"); res.err != nil {
		t.Fatalf("config set token error = %v (stderr=%s)", res.err, res.stderr)
	}
	if res := runAliasCLI(t, "alias", "add", "work", "--server", world.owner.URL, "--tunnel", "work.dev"); res.err != nil {
		t.Fatalf("alias add work error = %v (stderr=%s)", res.err, res.stderr)
	}
	if res := runAliasCLI(t, "alias", "add", "plain", "--server", world.owner.URL); res.err != nil {
		t.Fatalf("alias add plain error = %v (stderr=%s)", res.err, res.stderr)
	}
	return world, world.owner.URL
}
