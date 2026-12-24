package agentcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/ai-critic/server/tunnel"
)

// Peer side of the opaque transport layer (docs/arch/opaque-transport-layer.md).
//
// A dialling owner asks for a byte stream to whatever this machine serves as
// its ai-critic server. The peer dials --forward, attaches its OWN server
// credential to each forwarded HTTP request, and copies everything else
// verbatim: bodies, SSE frames and WebSocket frames are bytes to this file.

// defaultTunnelForward is where a dial stream lands when --forward is not
// given: the ai-critic server this machine runs.
const defaultTunnelForward = "http://127.0.0.1:23712"

// forwardLocal is the --forward value that names this machine's own ai-critic
// server (defaultTunnelForward). A bootstrap script writes `--forward local`
// so it carries no literal address and the same line is right on every host.
const forwardLocal = "local"

// peerForward is the target a dial frame connects to, and the credential the
// peer attaches to each forwarded request.
type peerForward struct {
	target   *url.URL
	token    string
	tokenErr error
}

func newPeerForward(rawTarget, tokenFile string) (*peerForward, error) {
	target := strings.TrimSpace(rawTarget)
	switch target {
	case "", forwardLocal:
		target = defaultTunnelForward
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid --forward %q: want %q or http://host:port", rawTarget, forwardLocal)
	}
	tokenFile = strings.TrimSpace(tokenFile)
	if tokenFile == "" {
		tokenFile = defaultForwardTokenFile()
	}
	fwd := &peerForward{target: u}
	token, tokenErr := readForwardToken(tokenFile)
	if tokenErr != nil {
		// A peer without a credential can still carry `exec`, so do not refuse
		// to start: the first dial reports the reason instead.
		fwd.tokenErr = tokenErr
		return fwd, nil
	}
	fwd.token = token
	return fwd, nil
}

// Warn reports why the peer cannot authenticate a dialled request, or "".
func (f *peerForward) Warn() string {
	if f == nil || f.tokenErr == nil {
		return ""
	}
	return f.tokenErr.Error()
}

func (f *peerForward) dial(ctx context.Context) (net.Conn, error) {
	if f.token == "" {
		if f.tokenErr != nil {
			return nil, f.tokenErr
		}
		return nil, fmt.Errorf("no forward credential")
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	return d.DialContext(ctx, "tcp", f.target.Host)
}

func defaultForwardTokenFile() string {
	if dir := strings.TrimSpace(os.Getenv("AI_CRITIC_HOME")); dir != "" {
		return filepath.Join(dir, "server-credentials")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".ai-critic", "server-credentials")
	}
	return ".ai-critic/server-credentials"
}

// readForwardToken reads the first non-empty line of a server-credentials file.
func readForwardToken(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read forward credential %s: %w", path, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("forward credential %s is empty", path)
}

// peerStreams tracks the dialled byte streams of one peer connection, keyed by
// the ID the frames carry.
type peerStreams struct {
	mu   sync.Mutex
	byID map[string]*peerStream
}

func newPeerStreams() *peerStreams {
	return &peerStreams{byID: make(map[string]*peerStream)}
}

func (s *peerStreams) add(st *peerStream) {
	s.mu.Lock()
	s.byID[st.id] = st
	s.mu.Unlock()
}

func (s *peerStreams) remove(id string) {
	s.mu.Lock()
	delete(s.byID, id)
	s.mu.Unlock()
}

// deliver routes owner -> peer frames to the stream they belong to.
func (s *peerStreams) deliver(f tunnel.Frame) {
	s.mu.Lock()
	st := s.byID[f.ID]
	s.mu.Unlock()
	if st == nil {
		return
	}
	select {
	case st.in <- f:
	case <-st.done:
	default:
		st.close()
	}
}

func (s *peerStreams) closeAll() {
	s.mu.Lock()
	list := make([]*peerStream, 0, len(s.byID))
	for _, st := range s.byID {
		list = append(list, st)
	}
	s.mu.Unlock()
	for _, st := range list {
		st.close()
	}
}

// peerStream is one dialled byte stream to the peer's forward target.
type peerStream struct {
	id   string
	conn net.Conn
	in   chan tunnel.Frame
	done chan struct{}
	once sync.Once
}

func (s *peerStream) close() {
	s.once.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

// runPeerDial serves one dial frame: connect to the forward target, tell the
// owner, then copy bytes both ways until either side ends.
func runPeerDial(ctx context.Context, f tunnel.Frame, writeFrame func(tunnel.Frame) error, forward *peerForward, streams *peerStreams) {
	if forward == nil {
		_ = writeFrame(tunnel.Frame{Type: tunnel.FrameDialErr, ID: f.ID, Message: "peer has no forward target"})
		return
	}
	conn, err := forward.dial(ctx)
	if err != nil {
		_ = writeFrame(tunnel.Frame{Type: tunnel.FrameDialErr, ID: f.ID, Message: err.Error()})
		return
	}
	st := &peerStream{id: f.ID, conn: conn, in: make(chan tunnel.Frame, 32), done: make(chan struct{})}
	streams.add(st)
	defer func() {
		streams.remove(st.id)
		st.close()
	}()

	if err := writeFrame(tunnel.Frame{Type: tunnel.FrameDialOK, ID: f.ID}); err != nil {
		return
	}

	// owner -> local server: the request heads are rewritten to carry this
	// peer's own credential; everything else is copied.
	go func() {
		defer st.close()
		auth := newPeerAuthWriter(conn, forward.token)
		for {
			select {
			case <-ctx.Done():
				return
			case <-st.done:
				return
			case fr := <-st.in:
				switch fr.Type {
				case tunnel.FrameData:
					if len(fr.Payload) == 0 {
						continue
					}
					if _, werr := auth.Write(fr.Payload); werr != nil {
						_ = writeFrame(tunnel.Frame{Type: tunnel.FrameReset, ID: f.ID, Message: werr.Error()})
						return
					}
				case tunnel.FrameEOF:
					auth.CloseWrite()
				case tunnel.FrameReset:
					return
				}
			}
		}
	}()

	// local server -> owner
	buf := make([]byte, 32<<10)
	for {
		n, rerr := conn.Read(buf)
		if n > 0 {
			payload := make([]byte, n)
			copy(payload, buf[:n])
			if werr := writeFrame(tunnel.Frame{Type: tunnel.FrameData, ID: f.ID, Payload: payload}); werr != nil {
				return
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				_ = writeFrame(tunnel.Frame{Type: tunnel.FrameEOF, ID: f.ID})
			} else {
				_ = writeFrame(tunnel.Frame{Type: tunnel.FrameReset, ID: f.ID, Message: rerr.Error()})
			}
			return
		}
	}
}

// peerAuthWriter sits in the owner -> local-server direction of a dialled
// stream. Every HTTP request head it sees has its Authorization replaced with
// the peer's own server token (the owner's token means nothing to this host);
// bodies pass through untouched. A connection that carries several requests
// (HTTP keep-alive) has each head rewritten, so the body framing has to be
// followed: Content-Length, chunked, or no body at all.
type peerAuthWriter struct {
	conn  net.Conn
	w     io.Writer
	token string

	mu     sync.Mutex
	in     []byte
	state  int
	remain int64
}

const (
	authStateHead = iota
	authStateBody
	authStateChunkSize
	authStateChunkData
	authStateTrailers
	authStateRaw
)

var (
	crlf    = []byte("\r\n")
	headEnd = []byte("\r\n\r\n")
)

func newPeerAuthWriter(conn net.Conn, token string) *peerAuthWriter {
	return &peerAuthWriter{conn: conn, w: conn, token: token, state: authStateHead}
}

func (a *peerAuthWriter) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.in = append(a.in, p...)
	if err := a.pump(); err != nil {
		return 0, err
	}
	return len(p), nil
}

// CloseWrite half-closes the local connection (the owner sent eof).
func (a *peerAuthWriter) CloseWrite() {
	if tc, ok := a.conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
}

func (a *peerAuthWriter) pump() error {
	for {
		switch a.state {
		case authStateHead:
			idx := bytes.Index(a.in, headEnd)
			if idx < 0 {
				return nil
			}
			end := idx + len(headEnd)
			out, chunked, contentLen, upgrade := a.rewriteHead(a.in[:end])
			if _, err := a.w.Write(out); err != nil {
				return err
			}
			a.in = a.in[end:]
			switch {
			case upgrade:
				// An upgraded connection (a WebSocket) stops being HTTP after this
				// head: the bytes that follow are frames of the new protocol, not
				// another request, so they pass through untouched.
				a.state = authStateHead
				if _, err := a.w.Write(a.in); err != nil {
					return err
				}
				a.in = a.in[:0]
				a.state = authStateRaw
			case chunked:
				a.state = authStateChunkSize
			case contentLen > 0:
				a.state = authStateBody
				a.remain = contentLen
			default:
				a.state = authStateHead
			}
		case authStateBody:
			if len(a.in) == 0 {
				return nil
			}
			take := int64(len(a.in))
			if take > a.remain {
				take = a.remain
			}
			if _, err := a.w.Write(a.in[:take]); err != nil {
				return err
			}
			a.in = a.in[take:]
			a.remain -= take
			if a.remain == 0 {
				a.state = authStateHead
			}
		case authStateChunkSize:
			idx := bytes.Index(a.in, crlf)
			if idx < 0 {
				return nil
			}
			sizeStr := strings.TrimSpace(string(a.in[:idx]))
			if i := strings.IndexByte(sizeStr, ';'); i >= 0 {
				sizeStr = strings.TrimSpace(sizeStr[:i])
			}
			size, perr := strconv.ParseInt(sizeStr, 16, 64)
			if perr != nil || size < 0 {
				// Not chunked framing after all: stop rewriting this stream and
				// let the rest through as opaque bytes.
				a.state = authStateRaw
				continue
			}
			if _, err := a.w.Write(a.in[:idx+2]); err != nil {
				return err
			}
			a.in = a.in[idx+2:]
			if size == 0 {
				a.state = authStateTrailers
				continue
			}
			a.state = authStateChunkData
			a.remain = size
		case authStateChunkData:
			if a.remain > 0 {
				if len(a.in) == 0 {
					return nil
				}
				take := int64(len(a.in))
				if take > a.remain {
					take = a.remain
				}
				if _, err := a.w.Write(a.in[:take]); err != nil {
					return err
				}
				a.in = a.in[take:]
				a.remain -= take
				continue
			}
			if len(a.in) < len(crlf) {
				return nil
			}
			if _, err := a.w.Write(a.in[:len(crlf)]); err != nil {
				return err
			}
			a.in = a.in[len(crlf):]
			a.state = authStateChunkSize
		case authStateTrailers:
			idx := bytes.Index(a.in, crlf)
			if idx < 0 {
				return nil
			}
			empty := len(bytes.TrimSpace(a.in[:idx])) == 0
			if _, err := a.w.Write(a.in[:idx+2]); err != nil {
				return err
			}
			a.in = a.in[idx+2:]
			if empty {
				a.state = authStateHead
			}
		case authStateRaw:
			if len(a.in) == 0 {
				return nil
			}
			if _, err := a.w.Write(a.in); err != nil {
				return err
			}
			a.in = a.in[:0]
			return nil
		}
	}
}

// rewriteHead replaces (or adds) the Authorization line of one request head
// and reports how the body that follows is framed, or that the request is an
// upgrade whose connection becomes something other than HTTP.
func (a *peerAuthWriter) rewriteHead(head []byte) (out []byte, chunked bool, contentLen int64, upgrade bool) {
	lines := bytes.Split(head[:len(head)-len(headEnd)], crlf)
	var buf bytes.Buffer
	// Request line first.
	buf.Write(lines[0])
	buf.Write(crlf)
	haveAuth := false
	for _, line := range lines[1:] {
		name := line
		if i := bytes.IndexByte(line, ':'); i >= 0 {
			name = line[:i]
		}
		switch {
		case strings.EqualFold(string(bytes.TrimSpace(name)), "Authorization"):
			if !haveAuth {
				buf.WriteString("Authorization: Bearer " + a.token)
				buf.Write(crlf)
				haveAuth = true
			}
			continue
		case strings.EqualFold(string(bytes.TrimSpace(name)), "Transfer-Encoding"):
			if strings.Contains(strings.ToLower(string(line)), "chunked") {
				chunked = true
			}
		case strings.EqualFold(string(bytes.TrimSpace(name)), "Upgrade"):
			if len(bytes.TrimSpace(line[bytes.IndexByte(line, ':')+1:])) > 0 {
				upgrade = true
			}
		case strings.EqualFold(string(bytes.TrimSpace(name)), "Content-Length"):
			if i := bytes.IndexByte(line, ':'); i >= 0 {
				if n, err := strconv.ParseInt(strings.TrimSpace(string(line[i+1:])), 10, 64); err == nil {
					contentLen = n
				}
			}
		}
		buf.Write(line)
		buf.Write(crlf)
	}
	if !haveAuth && a.token != "" {
		buf.WriteString("Authorization: Bearer " + a.token)
		buf.Write(crlf)
	}
	buf.Write(crlf)
	return buf.Bytes(), chunked, contentLen, upgrade
}
