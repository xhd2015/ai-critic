package tunnel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/tunnelauth"
	"github.com/xhd2015/ai-critic/server/wskeepalive"
)

var (
	// ErrPeerNotConnected means no peer registered under the requested name.
	ErrPeerNotConnected = errors.New("tunnel is not connected")
	// ErrDisabled means the Tunnel Service is stopped.
	ErrDisabled = errors.New("Tunnel Service is stopped")
)

// Manager owns the signed tokens and live peer connections of one server.
type Manager struct {
	store *Store

	mu      sync.Mutex
	peers   map[string]*peer
	enabled bool
	baseURL func() string
}

type peer struct {
	name        string
	conn        *websocket.Conn
	connectedAt time.Time
	remoteAddr  string

	writeMu sync.Mutex

	metaMu  sync.Mutex
	host    string
	version string
	caps    []string

	pendingMu sync.Mutex
	pending   map[string]chan Frame

	// streams are the dialled byte channels of the transport layer, keyed by
	// the ID the frames carry.
	streamsMu sync.Mutex
	streams   map[string]*stream

	closed   chan struct{}
	closeOne sync.Once
	stopPing func()
}

func (p *peer) close() {
	p.closeOne.Do(func() {
		close(p.closed)
		if p.stopPing != nil {
			p.stopPing()
		}
		_ = p.conn.Close()
		p.failStreams(errPeerClosed)
	})
}

// hasCap reports whether the peer advertised cap in its hello.
func (p *peer) hasCap(cap string) bool {
	p.metaMu.Lock()
	defer p.metaMu.Unlock()
	for _, c := range p.caps {
		if c == cap {
			return true
		}
	}
	return false
}

func (p *peer) writeJSON(f Frame) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return p.conn.WriteJSON(f)
}

func (p *peer) deliver(f Frame) {
	if f.ID == "" {
		return
	}
	p.pendingMu.Lock()
	ch := p.pending[f.ID]
	p.pendingMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- f:
	case <-p.closed:
	}
}

// NewManager returns a manager backed by storePath (empty = in-memory only).
func NewManager(storePath string) *Manager {
	m := &Manager{
		store:   NewStore(storePath),
		peers:   make(map[string]*peer),
		enabled: true,
	}
	m.enabled = m.store.AutoStart()
	return m
}

var (
	defaultManagerOnce sync.Once
	defaultManager     *Manager
)

// DefaultManager is the process-wide Tunnel Service manager.
func DefaultManager() *Manager {
	defaultManagerOnce.Do(func() {
		defaultManager = NewManager(config.TunnelFile)
	})
	return defaultManager
}

// SetDefaultManager replaces the process-wide manager (tests only).
func SetDefaultManager(m *Manager) {
	defaultManagerOnce.Do(func() {})
	defaultManager = m
}

// Store returns the token store.
func (m *Manager) Store() *Store { return m.store }

// SetBaseURLResolver installs the signed-URL base resolver used by status/sign.
func (m *Manager) SetBaseURLResolver(fn func() string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.baseURL = fn
}

func (m *Manager) resolvedBaseURL() string {
	m.mu.Lock()
	fn := m.baseURL
	m.mu.Unlock()
	if fn != nil {
		if v := fn(); v != "" {
			return v
		}
	}
	return ""
}

// Enabled reports whether the listener accepts registrations.
func (m *Manager) Enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled
}

// Start enables the listener.
func (m *Manager) Start() error {
	m.mu.Lock()
	m.enabled = true
	m.mu.Unlock()
	return nil
}

// Stop disables the listener and drops every connected peer.
func (m *Manager) Stop() error {
	m.mu.Lock()
	m.enabled = false
	peers := make([]*peer, 0, len(m.peers))
	for _, p := range m.peers {
		peers = append(peers, p)
	}
	m.peers = make(map[string]*peer)
	m.mu.Unlock()
	for _, p := range peers {
		p.close()
	}
	return nil
}

// PeerCount returns the number of connected peers.
func (m *Manager) PeerCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.peers)
}

// Peers lists connected peers.
func (m *Manager) Peers() []PeerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]PeerStatus, 0, len(m.peers))
	for _, p := range m.peers {
		p.metaMu.Lock()
		host, version := p.host, p.version
		caps := append([]string(nil), p.caps...)
		p.metaMu.Unlock()
		out = append(out, PeerStatus{
			Name:        p.name,
			State:       "connected",
			ConnectedAt: p.connectedAt.UTC().Format(time.RFC3339),
			Connected:   true,
			Host:        host,
			Version:     version,
			Caps:        caps,
			RemoteAddr:  p.remoteAddr,
		})
	}
	return out
}

// addPeer registers conn under name, replacing an older connection with the
// same name. The reader loop runs until the connection closes.
func (m *Manager) addPeer(name string, conn *websocket.Conn, remoteAddr string) *peer {
	m.mu.Lock()
	if old := m.peers[name]; old != nil {
		delete(m.peers, name)
		old.close()
	}
	p := &peer{
		name:        name,
		conn:        conn,
		connectedAt: time.Now(),
		remoteAddr:  remoteAddr,
		pending:     make(map[string]chan Frame),
		streams:     make(map[string]*stream),
		closed:      make(chan struct{}),
	}
	m.peers[name] = p
	m.mu.Unlock()

	p.stopPing = wskeepalive.Start(conn, wskeepalive.DefaultInterval)
	go p.readLoop(m)
	return p
}

func (p *peer) readLoop(m *Manager) {
	defer func() {
		p.close()
		m.mu.Lock()
		if cur := m.peers[p.name]; cur == p {
			delete(m.peers, p.name)
		}
		m.mu.Unlock()
	}()
	for {
		var f Frame
		if err := p.conn.ReadJSON(&f); err != nil {
			return
		}
		switch f.Type {
		case FrameHello:
			p.metaMu.Lock()
			p.host = f.Host
			p.version = f.Version
			p.caps = append([]string(nil), f.Caps...)
			p.metaMu.Unlock()
		case FrameStdout, FrameStderr, FrameExit, FrameError:
			p.deliver(f)
		case FrameDialOK, FrameDialErr, FrameData, FrameEOF, FrameReset:
			p.deliverStream(f)
		default:
			// unknown frame: ignore for forward compatibility
		}
	}
}

// Exec forwards argv to peer tunnelName and streams events back until exit.
func (m *Manager) Exec(ctx context.Context, tunnelName string, req ExecRequest, emit func(Event) error) (int, error) {
	m.mu.Lock()
	enabled := m.enabled
	p := m.peers[tunnelName]
	m.mu.Unlock()
	if !enabled {
		return 0, ErrDisabled
	}
	if p == nil {
		return 0, fmt.Errorf("%w: %s", ErrPeerNotConnected, tunnelName)
	}

	id := newExecID()
	ch := make(chan Frame, 128)
	p.pendingMu.Lock()
	p.pending[id] = ch
	p.pendingMu.Unlock()
	defer func() {
		p.pendingMu.Lock()
		delete(p.pending, id)
		p.pendingMu.Unlock()
	}()

	frame := Frame{Type: FrameExec, ID: id, Argv: req.Argv, Stdin: req.Stdin}
	if err := p.writeJSON(frame); err != nil {
		return 0, fmt.Errorf("send exec to %s: %w", tunnelName, err)
	}

	var heartbeat <-chan time.Time
	hb := time.NewTicker(15 * time.Second)
	defer hb.Stop()
	heartbeat = hb.C

	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-p.closed:
			return 0, fmt.Errorf("tunnel %s disconnected", tunnelName)
		case <-heartbeat:
			if emit != nil {
				if err := emit(Event{Type: "heartbeat"}); err != nil {
					return 0, err
				}
			}
		case f := <-ch:
			switch f.Type {
			case FrameStdout:
				if emit != nil {
					if err := emit(Event{Type: "stdout", Data: f.Data}); err != nil {
						return 0, err
					}
				}
			case FrameStderr:
				if emit != nil {
					if err := emit(Event{Type: "stderr", Data: f.Data}); err != nil {
						return 0, err
					}
				}
			case FrameExit:
				if emit != nil {
					if err := emit(Event{Type: "exit", Code: f.Code}); err != nil {
						return 0, err
					}
				}
				return f.Code, nil
			case FrameError:
				msg := f.Message
				if msg == "" {
					msg = "peer error"
				}
				if emit != nil {
					if err := emit(Event{Type: "error", Message: msg}); err != nil {
						return 0, err
					}
				}
				return 0, errors.New(msg)
			}
		}
	}
}

func newExecID() string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

// HandleRegister is the auth-exempt WebSocket registration endpoint. It
// enforces both gates before upgrading.
func (m *Manager) HandleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !m.Enabled() {
		http.Error(w, "tunnel service is stopped", http.StatusServiceUnavailable)
		return
	}

	// Gate 1: fingerprint header (403 on any failure).
	fp := r.Header.Get(tunnelauth.HeaderName)
	if err := tunnelauth.Validate(fp, time.Now()); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	// Gate 2: signed token from the query string (401 on any failure).
	token := r.URL.Query().Get(tunnelauth.TokenQuery)
	name := strings.TrimSpace(r.URL.Query().Get(tunnelauth.NameQuery))
	if name == "" || !tunnelauth.ValidName(name) {
		http.Error(w, "invalid peer name", http.StatusBadRequest)
		return
	}
	if err := m.store.Authorize(token, name); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if !websocket.IsWebSocketUpgrade(r) {
		http.Error(w, "websocket upgrade required", http.StatusBadRequest)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("tunnel: upgrade %s: %v", name, err)
		return
	}
	m.addPeer(name, conn, r.RemoteAddr)
	log.Printf("tunnel: peer %s connected from %s", name, r.RemoteAddr)
}

// DefaultManagerPath derives the default data file path for a server home.
func DefaultManagerPath(home string) string {
	return filepath.Join(home, ".ai-critic", "tunnel.json")
}
