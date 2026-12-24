package tunnel

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/server/tunnelauth"
)

// handleDial serves GET /api/tunnel/dial?tunnel=<name>: it upgrades to a
// WebSocket that carries the raw bytes of one stream to the peer's forward
// target. The route is registered beside the other /api/tunnel/ routes and so
// sits behind the server's normal auth middleware: the caller is a CLI holding
// a token for this server. It takes no target parameter — the registration of
// the peer decides what the stream connects to.
func (m *Manager) handleDial(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("tunnel"))
	if name == "" || !tunnelauth.ValidName(name) {
		writeJSONError(w, http.StatusBadRequest, "invalid tunnel name")
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		writeJSONError(w, http.StatusBadRequest, "websocket upgrade required")
		return
	}
	if _, err := m.dialablePeer(name); err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrDisabled) {
			status = http.StatusServiceUnavailable
		}
		writeJSONError(w, status, err.Error())
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("tunnel: dial upgrade %s: %v", name, err)
		return
	}
	defer conn.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	stream, err := m.Dial(ctx, name)
	if err != nil {
		// The peer went away between the pre-check and the handshake; the
		// close reason says which one it was.
		_ = conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, err.Error()))
		return
	}
	defer stream.Close()

	// client -> peer
	go func() {
		defer cancel()
		for {
			mt, data, rerr := conn.ReadMessage()
			if rerr != nil {
				stream.Close()
				return
			}
			if mt != websocket.BinaryMessage && mt != websocket.TextMessage {
				continue
			}
			if _, werr := stream.Write(data); werr != nil {
				stream.Close()
				return
			}
		}
	}()

	// peer -> client
	buf := make([]byte, MaxStreamChunk)
	for {
		n, rerr := stream.Read(buf)
		if n > 0 {
			if werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
				return
			}
		}
		if rerr != nil {
			code := websocket.CloseNormalClosure
			if rerr != io.EOF {
				code = websocket.CloseInternalServerErr
			}
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""))
			return
		}
	}
}
