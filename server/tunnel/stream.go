package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// The opaque transport layer: a peer is a machine this host can dial. A dial
// opens a byte stream to the address the peer registered (--forward), and
// everything that rides it (HTTP, SSE, WebSocket) is just bytes. See
// docs/arch/opaque-transport-layer.md.

var (
	// ErrPeerNoDial means the connected peer runs an older remote-agent that
	// does not advertise CapDial; it can still serve `exec`, but it cannot be
	// dialled.
	ErrPeerNoDial = errors.New("peer does not support the transport layer")

	errPeerClosed    = errors.New("tunnel peer disconnected")
	errStreamReset   = errors.New("tunnel stream reset")
	errStreamBacklog = errors.New("tunnel stream reader fell behind")
)

// streamBacklog is how many frames a stream buffers before its reader is
// considered stalled. 128 frames of MaxStreamChunk is the memory one slow
// stream may hold; past that the stream fails instead of stalling the peer.
const streamBacklog = 128

// stream is one byte channel to a peer, keyed by ID in the peer's frame route.
type stream struct {
	id     string
	peer   *peer
	frames chan Frame
	closed chan struct{}
	once   sync.Once

	failMu  sync.Mutex
	failErr error
}

func newStream(p *peer) *stream {
	return &stream{
		id:     newExecID(),
		peer:   p,
		frames: make(chan Frame, streamBacklog),
		closed: make(chan struct{}),
	}
}

// fail records why the stream ended and wakes its reader. The first reason
// wins: a close after a reset still reports the reset.
func (s *stream) fail(err error) {
	s.once.Do(func() {
		s.failMu.Lock()
		s.failErr = err
		s.failMu.Unlock()
		close(s.closed)
		s.peer.removeStream(s.id)
	})
}

func (s *stream) err() error {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	return s.failErr
}

// deliver hands one frame from the peer's read loop to the stream's reader. It
// never blocks the read loop: a full backlog means this reader is not keeping
// up, and failing this stream beats stalling every other stream on the peer.
func (s *stream) deliver(f Frame) {
	select {
	case s.frames <- f:
	case <-s.closed:
	default:
		s.fail(errStreamBacklog)
	}
}

func (p *peer) addStream(s *stream) {
	p.streamsMu.Lock()
	defer p.streamsMu.Unlock()
	p.streams[s.id] = s
}

func (p *peer) removeStream(id string) {
	p.streamsMu.Lock()
	defer p.streamsMu.Unlock()
	delete(p.streams, id)
}

func (p *peer) deliverStream(f Frame) {
	p.streamsMu.Lock()
	s := p.streams[f.ID]
	p.streamsMu.Unlock()
	if s != nil {
		s.deliver(f)
	}
}

// failStreams wakes every stream a peer held when its connection is gone.
func (p *peer) failStreams(err error) {
	p.streamsMu.Lock()
	list := make([]*stream, 0, len(p.streams))
	for _, s := range p.streams {
		list = append(list, s)
	}
	p.streamsMu.Unlock()
	for _, s := range list {
		s.fail(err)
	}
}

// dialablePeer resolves the peer a dial may target, or says why not.
func (m *Manager) dialablePeer(tunnelName string) (*peer, error) {
	if tunnelName == "" {
		return nil, errors.New("tunnel name is required")
	}
	m.mu.Lock()
	enabled := m.enabled
	p := m.peers[tunnelName]
	m.mu.Unlock()
	if !enabled {
		return nil, ErrDisabled
	}
	if p == nil {
		return nil, fmt.Errorf("%w: %s", ErrPeerNotConnected, tunnelName)
	}
	if !p.hasCap(CapDial) {
		return nil, fmt.Errorf("%w: %s", ErrPeerNoDial, tunnelName)
	}
	return p, nil
}

// Dial opens a byte stream to the forward target the peer registered.
func (m *Manager) Dial(ctx context.Context, tunnelName string) (net.Conn, error) {
	p, err := m.dialablePeer(tunnelName)
	if err != nil {
		return nil, err
	}
	s := newStream(p)
	p.addStream(s)
	if werr := p.writeJSON(Frame{Type: FrameDial, ID: s.id}); werr != nil {
		s.fail(werr)
		return nil, fmt.Errorf("send dial to %s: %w", tunnelName, werr)
	}

	for {
		select {
		case <-ctx.Done():
			s.fail(ctx.Err())
			_ = p.writeJSON(Frame{Type: FrameReset, ID: s.id})
			return nil, ctx.Err()
		case <-p.closed:
			s.fail(errPeerClosed)
			return nil, fmt.Errorf("tunnel %s disconnected", tunnelName)
		case <-s.closed:
			return nil, fmt.Errorf("tunnel %s: %w", tunnelName, s.err())
		case f := <-s.frames:
			switch f.Type {
			case FrameDialOK:
				return newStreamConn(s), nil
			case FrameDialErr:
				msg := f.Message
				if msg == "" {
					msg = "peer could not connect to its forward target"
				}
				s.fail(errors.New(msg))
				return nil, fmt.Errorf("tunnel %s: %s", tunnelName, msg)
			default:
				// An earlier frame than the handshake: ignore it rather than
				// guessing what the peer meant.
			}
		}
	}
}

// streamConn adapts a stream to net.Conn, so the client side of a dial is a
// dialer and nothing else.
type streamConn struct {
	s *stream

	readMu   sync.Mutex
	rbuf     []byte
	rbufEOF  bool
	writeMu  sync.Mutex
	dlMu     sync.Mutex
	readDL   time.Time
	writeDL  time.Time
	localAdr net.Addr
	remote   net.Addr
}

func newStreamConn(s *stream) *streamConn {
	return &streamConn{
		s:        s,
		localAdr: tunnelAddr("local"),
		remote:   tunnelAddr(s.peer.name),
	}
}

func (c *streamConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	for {
		if len(c.rbuf) > 0 {
			n := copy(p, c.rbuf)
			c.rbuf = c.rbuf[n:]
			return n, nil
		}
		if c.rbufEOF {
			return 0, io.EOF
		}

		timerC, stop := c.readTimer()
		select {
		case f := <-c.s.frames:
			stop()
			switch f.Type {
			case FrameData:
				if len(f.Payload) > 0 {
					c.rbuf = append(c.rbuf[:0], f.Payload...)
				}
			case FrameEOF:
				c.rbufEOF = true
			case FrameReset:
				msg := f.Message
				if msg == "" {
					msg = errStreamReset.Error()
				}
				return 0, errors.New(msg)
			}
		case <-c.s.closed:
			stop()
			if err := c.s.err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		case <-timerC:
			_ = stop
			return 0, osErrTimeout{}
		}
	}
}

func (c *streamConn) Write(p []byte) (int, error) {
	select {
	case <-c.s.closed:
		if err := c.s.err(); err != nil {
			return 0, err
		}
		return 0, net.ErrClosed
	default:
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > MaxStreamChunk {
			n = MaxStreamChunk
		}
		chunk := make([]byte, n)
		copy(chunk, p[:n])
		if err := c.s.peer.writeJSON(Frame{Type: FrameData, ID: c.s.id, Payload: chunk}); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (c *streamConn) Close() error {
	if c.s.err() == nil {
		c.s.fail(net.ErrClosed)
		_ = c.s.peer.writeJSON(Frame{Type: FrameReset, ID: c.s.id})
	}
	return nil
}

func (c *streamConn) LocalAddr() net.Addr  { return c.localAdr }
func (c *streamConn) RemoteAddr() net.Addr { return c.remote }

func (c *streamConn) SetDeadline(t time.Time) error {
	c.dlMu.Lock()
	c.readDL = t
	c.writeDL = t
	c.dlMu.Unlock()
	return nil
}

func (c *streamConn) SetReadDeadline(t time.Time) error {
	c.dlMu.Lock()
	c.readDL = t
	c.dlMu.Unlock()
	return nil
}

func (c *streamConn) SetWriteDeadline(t time.Time) error {
	c.dlMu.Lock()
	c.writeDL = t
	c.dlMu.Unlock()
	return nil
}

// readTimer arms the current read deadline; a zero deadline returns a nil
// channel, which blocks forever in a select.
func (c *streamConn) readTimer() (<-chan time.Time, func()) {
	c.dlMu.Lock()
	dl := c.readDL
	c.dlMu.Unlock()
	if dl.IsZero() {
		return nil, func() {}
	}
	d := time.Until(dl)
	if d <= 0 {
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch, func() {}
	}
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

type tunnelAddr string

func (a tunnelAddr) Network() string { return "tunnel" }
func (a tunnelAddr) String() string  { return string(a) }

// osErrTimeout is a net.Error with Timeout() and Temporary() both true, the
// shape a reader of net.Conn expects from an expired deadline.
type osErrTimeout struct{}

func (osErrTimeout) Error() string   { return "i/o timeout" }
func (osErrTimeout) Timeout() bool   { return true }
func (osErrTimeout) Temporary() bool { return true }
