package tunnel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/server/tunnelauth"
)

// connectPeer registers a fake peer over the real register endpoint and waits
// until the manager sees it.
func connectPeer(t *testing.T, m *Manager, srv *httptest.Server, name string, caps []string) *websocket.Conn {
	t.Helper()
	signed := signURL(t, srv, name)
	wsURL, err := registerWSURL(strings.Replace(srv.URL, "http", "ws", 1), signed.Token, name)
	if err != nil {
		t.Fatal(err)
	}
	hdr := http.Header{}
	hdr.Set(tunnelauth.HeaderName, fingerprintHeader(t))
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("dial peer: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(Frame{Type: FrameHello, Name: name, Host: "peer-host", Version: "test", Caps: caps}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var found bool
		for _, p := range m.Peers() {
			if p.Name == name && p.Host == "peer-host" {
				found = true
			}
		}
		if found {
			return conn
		}
		if time.Now().After(deadline) {
			t.Fatalf("peer %s not visible: %+v", name, m.Peers())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// peerFrameWriter serialises writes to one fake peer connection.
type peerFrameWriter struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func (w *peerFrameWriter) send(f Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.conn.WriteJSON(f)
}

func (w *peerFrameWriter) read() (Frame, error) {
	var f Frame
	err := w.conn.ReadJSON(&f)
	return f, err
}

// TestDialEcho proves the byte channel: bytes written to the streamed conn
// arrive as data frames, and data frames written back arrive on Read, split at
// MaxStreamChunk.
func TestDialEcho(t *testing.T) {
	oldChunk := MaxStreamChunk
	MaxStreamChunk = 8
	t.Cleanup(func() { MaxStreamChunk = oldChunk })

	m := newTestManager(t)
	srv := newTestServer(t, m)
	conn := connectPeer(t, m, srv, "work.dev", []string{CapDial})
	peer := &peerFrameWriter{conn: conn}

	var dataFrames int
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			f, err := peer.read()
			if err != nil {
				return
			}
			switch f.Type {
			case FrameDial:
				_ = peer.send(Frame{Type: FrameDialOK, ID: f.ID})
			case FrameData:
				dataFrames++
				_ = peer.send(Frame{Type: FrameData, ID: f.ID, Payload: f.Payload})
			case FrameReset:
				return
			}
		}
	}()

	stream, err := m.Dial(context.Background(), "work.dev")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	msg := "0123456789abcdefghij" // 20 bytes -> 3 frames at chunk 8
	if _, err := stream.Write([]byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, len(msg))
	for read := 0; read < len(msg); {
		n, err := stream.Read(buf[read:])
		if err != nil {
			t.Fatalf("read at %d: %v", read, err)
		}
		read += n
	}
	if string(buf) != msg {
		t.Fatalf("echo = %q, want %q", buf, msg)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("peer did not see reset after close")
	}
	if dataFrames < 3 {
		t.Fatalf("expected >=3 data frames at 8-byte chunks, got %d", dataFrames)
	}
}

// TestDialEOFAndReset covers the two endings: a clean eof is io.EOF once the
// buffer drains, a reset is an error the caller cannot mistake for a finished
// response.
func TestDialEOFAndReset(t *testing.T) {
	cases := []struct {
		name  string
		last  Frame
		want  string
		isEOF bool
	}{
		{name: "eof", last: Frame{Type: FrameEOF}, isEOF: true},
		{name: "reset", last: Frame{Type: FrameReset, Message: "local server died"}, want: "local server died"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestManager(t)
			srv := newTestServer(t, m)
			conn := connectPeer(t, m, srv, "work.dev", []string{CapDial})
			peer := &peerFrameWriter{conn: conn}
			go func() {
				for {
					f, err := peer.read()
					if err != nil {
						return
					}
					if f.Type != FrameDial {
						continue
					}
					_ = peer.send(Frame{Type: FrameDialOK, ID: f.ID})
					_ = peer.send(Frame{Type: FrameData, ID: f.ID, Payload: []byte("body")})
					last := tc.last
					last.ID = f.ID
					_ = peer.send(last)
					return
				}
			}()

			stream, err := m.Dial(context.Background(), "work.dev")
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer stream.Close()
			data, rerr := io.ReadAll(stream)
			if string(data) != "body" {
				t.Fatalf("data = %q", data)
			}
			if tc.isEOF {
				if rerr != nil {
					t.Fatalf("err = %v, want clean EOF", rerr)
				}
				return
			}
			if rerr == nil || !strings.Contains(rerr.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", rerr, tc.want)
			}
		})
	}
}

// TestDialRefusesOldPeer: a peer registered before the transport layer does not
// advertise CapDial and must not be dialled.
func TestDialRefusesOldPeer(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)
	connectPeer(t, m, srv, "work.dev", nil)

	if _, err := m.Dial(context.Background(), "work.dev"); !errors.Is(err, ErrPeerNoDial) {
		t.Fatalf("err = %v, want ErrPeerNoDial", err)
	}
	if _, err := m.Dial(context.Background(), "nope"); !errors.Is(err, ErrPeerNotConnected) {
		t.Fatalf("err = %v, want ErrPeerNotConnected", err)
	}
	_ = m.Stop()
	if _, err := m.Dial(context.Background(), "work.dev"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want ErrDisabled", err)
	}
}

// TestDialPeerDisconnectFailsStream: a peer that drops while a stream is open
// fails the stream with an error, never a silent EOF.
func TestDialPeerDisconnectFailsStream(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)
	conn := connectPeer(t, m, srv, "work.dev", []string{CapDial})
	peer := &peerFrameWriter{conn: conn}
	go func() {
		for {
			f, err := peer.read()
			if err != nil {
				return
			}
			if f.Type == FrameDial {
				_ = peer.send(Frame{Type: FrameDialOK, ID: f.ID})
				_ = conn.Close()
				return
			}
		}
	}()

	stream, err := m.Dial(context.Background(), "work.dev")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer stream.Close()
	if _, err := io.ReadAll(stream); err == nil {
		t.Fatal("read succeeded after peer disconnect; want an error")
	}
}

// TestDialConcurrentStreams: two streams on one peer are routed by ID and do
// not cross.
func TestDialConcurrentStreams(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)
	conn := connectPeer(t, m, srv, "work.dev", []string{CapDial})
	peer := &peerFrameWriter{conn: conn}
	go func() {
		for {
			f, err := peer.read()
			if err != nil {
				return
			}
			switch f.Type {
			case FrameDial:
				_ = peer.send(Frame{Type: FrameDialOK, ID: f.ID})
			case FrameData:
				// Echo with a per-stream marker so a crossed route is visible.
				_ = peer.send(Frame{Type: FrameData, ID: f.ID, Payload: append([]byte("re:"), f.Payload...)})
			}
		}
	}()

	var wg sync.WaitGroup
	for _, msg := range []string{"alpha", "beta"} {
		wg.Add(1)
		go func(msg string) {
			defer wg.Done()
			stream, err := m.Dial(context.Background(), "work.dev")
			if err != nil {
				t.Errorf("dial %s: %v", msg, err)
				return
			}
			defer stream.Close()
			if _, err := stream.Write([]byte(msg)); err != nil {
				t.Errorf("write %s: %v", msg, err)
				return
			}
			buf := make([]byte, len("re:"+msg))
			if _, err := io.ReadFull(stream, buf); err != nil {
				t.Errorf("read %s: %v", msg, err)
				return
			}
			if string(buf) != "re:"+msg {
				t.Errorf("read %s = %q", msg, buf)
			}
		}(msg)
	}
	wg.Wait()
}

// TestDialEndpointRejectsBadRequests: the dial route answers a non-upgrade
// request and an unknown peer with a JSON error before upgrading.
func TestDialEndpointRejectsBadRequests(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)

	resp, err := http.Get(srv.URL + "/api/tunnel/dial?tunnel=")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty name: status %d", resp.StatusCode)
	}

	resp, err = http.Get(srv.URL + "/api/tunnel/dial?tunnel=work.dev")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("no upgrade: status %d", resp.StatusCode)
	}

	connectPeer(t, m, srv, "work.dev", nil) // old peer, no CapDial
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/tunnel/dial?tunnel=work.dev"
	if _, resp, err := websocket.DefaultDialer.Dial(wsURL, nil); err == nil || resp == nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("old peer: err=%v status=%d", err, statusOf(resp))
	}
}

// TestDialEndpointPumpsBytes: the CLI-facing endpoint carries raw bytes both
// ways over its WebSocket.
func TestDialEndpointPumpsBytes(t *testing.T) {
	m := newTestManager(t)
	srv := newTestServer(t, m)
	conn := connectPeer(t, m, srv, "work.dev", []string{CapDial})
	peer := &peerFrameWriter{conn: conn}
	go func() {
		for {
			f, err := peer.read()
			if err != nil {
				return
			}
			switch f.Type {
			case FrameDial:
				_ = peer.send(Frame{Type: FrameDialOK, ID: f.ID})
			case FrameData:
				_ = peer.send(Frame{Type: FrameData, ID: f.ID, Payload: append([]byte("echo:"), f.Payload...)})
			}
		}
	}()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/tunnel/dial?tunnel=work.dev"
	dialed, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial endpoint: %v", err)
	}
	defer dialed.Close()
	if err := dialed.WriteMessage(websocket.BinaryMessage, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	_ = dialed.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, data, err := dialed.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "echo:ping" {
		t.Fatalf("got %q", data)
	}
}
