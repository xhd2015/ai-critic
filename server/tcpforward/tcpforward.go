// Package tcpforward carries one TCP connection over a WebSocket: the server
// dials a target the caller names and splices the socket to the upgraded
// connection, so a client that can only reach the server's HTTP port can still
// use any TCP service the server itself can reach.
//
// The wire protocol is two families of frames: binary frames carry payload
// bytes, and the text frame "end" carries a half-close (TCP FIN). The tunnel
// carries one connection, so both halves ending finishes it.
package tcpforward

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/server/wskeepalive"
)

const (
	// Endpoint is the path the client upgrades.
	Endpoint = "/api/remote-agent/tcp"

	// endFrame is the half-close control message: the sender closed its write
	// half, and the peer replays it as CloseWrite on its own socket. A WebSocket
	// has no FIN of its own, so without this a client that half-closes (curl,
	// psql) would never see the response.
	endFrame = "end"

	// dialTimeout bounds the server's own connect to the target.
	dialTimeout = 10 * time.Second
	// readIdle is how long a tunnel may go without hearing from the peer: the
	// pongs to our pings are what keep it alive, so a crashed client is reaped
	// instead of holding a target connection forever.
	readIdle = 90 * time.Second
	// pingInterval sits well below readIdle, like the other long-lived sockets.
	pingInterval = 30 * time.Second
	// copyBufSize is one read from the TCP side before it goes out as a frame.
	copyBufSize = 32 * 1024
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(*http.Request) bool { return true },
}

// RegisterAPI mounts the tunnel endpoint on the server's mux. It sits under
// /api/, so the existing bearer-token middleware guards it like every other
// remote-agent call.
func RegisterAPI(mux *http.ServeMux) {
	mux.HandleFunc(Endpoint, handle)
}

func handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	if err := validateTarget(target); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Dial before upgrading: a target that refuses the connection is a plain 502
	// with the reason in it, which the client can print as it is, rather than a
	// WebSocket that opens and closes at once.
	tcp, err := net.DialTimeout("tcp", target, dialTimeout)
	if err != nil {
		log.Printf("tcpforward: dial %s: %v", target, err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		_ = tcp.Close()
		return
	}
	Splice(ws, tcp)
}

// validateTarget accepts only host:port: this endpoint dials whatever it is
// told, so at least the shape has to be unambiguous.
func validateTarget(target string) error {
	if target == "" {
		return fmt.Errorf("target is required (host:port)")
	}
	if strings.ContainsAny(target, " \t\r\n") {
		return fmt.Errorf("target must not contain whitespace")
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return fmt.Errorf("target must be host:port: %v", err)
	}
	if strings.TrimSpace(host) == "" || len(host) > 253 {
		return fmt.Errorf("target host is missing or too long")
	}
	if n, convErr := strconv.Atoi(port); convErr != nil || n < 1 || n > 65535 {
		return fmt.Errorf("target port must be 1-65535")
	}
	return nil
}

func writeError(w http.ResponseWriter, status int, msg string) {
	body, _ := json.Marshal(map[string]string{"error": msg})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// Splice copies bytes in both directions between an upgraded WebSocket and a TCP
// connection until both halves close, and reports how many bytes went each way:
// sent is tcp → ws (what the local client wrote), received is ws → tcp.
//
// It closes both connections on the way out. Binary frames are payload; the text
// frame "end" is the peer's FIN, replayed as CloseWrite on the socket. The TCP
// side ending cleanly sends "end" and leaves the other half running, so the
// response of a client that half-closes still arrives.
func Splice(ws *websocket.Conn, tcp net.Conn) (sent, received int64) {
	defer ws.Close()
	defer tcp.Close()

	// An idle tunnel carries no bytes, so ping to keep the peer (and any hop in
	// between) honest, and let the pongs extend the read deadline: a peer that
	// stops answering is reaped instead of holding the target open forever.
	stop := wskeepalive.Start(ws, pingInterval)
	defer stop()
	_ = ws.SetReadDeadline(time.Now().Add(readIdle))
	ws.SetPongHandler(func(string) error {
		_ = ws.SetReadDeadline(time.Now().Add(readIdle))
		return nil
	})

	var (
		mu      sync.Mutex
		wsEnded bool // our TCP read hit EOF, so we sent "end"
		tcpEnd  bool // the peer sent "end", so its read half is done
	)
	// ended records one direction of the half-close and answers whether both
	// are done — the tunnel carries one connection, so that is the end.
	ended := func(wsSide bool) bool {
		mu.Lock()
		defer mu.Unlock()
		if wsSide {
			wsEnded = true
		} else {
			tcpEnd = true
		}
		return wsEnded && tcpEnd
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// ws → tcp: payload in, FIN replayed.
	go func() {
		defer wg.Done()
		for {
			mt, data, err := ws.ReadMessage()
			if err != nil {
				_ = tcp.Close()
				return
			}
			switch mt {
			case websocket.BinaryMessage:
				if len(data) == 0 {
					continue
				}
				n, werr := tcp.Write(data)
				received += int64(n)
				if werr != nil {
					_ = ws.Close()
					return
				}
			case websocket.TextMessage:
				if string(data) != endFrame {
					// Not our protocol: both ends are unusable.
					_ = ws.Close()
					_ = tcp.Close()
					return
				}
				if cw, ok := tcp.(interface{ CloseWrite() error }); ok {
					_ = cw.CloseWrite()
				}
				if ended(false) {
					return
				}
			}
		}
	}()

	// tcp → ws: the single data writer of the socket (control frames from the
	// keepalive are allowed alongside it).
	go func() {
		defer wg.Done()
		buf := make([]byte, copyBufSize)
		for {
			n, rerr := tcp.Read(buf)
			if n > 0 {
				if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					_ = tcp.Close()
					return
				}
				sent += int64(n)
			}
			if rerr != nil {
				// Tell the peer this half is done. A clean EOF keeps the other
				// direction alive: the peer may still have bytes for us.
				_ = ws.WriteMessage(websocket.TextMessage, []byte(endFrame))
				if rerr != io.EOF || ended(true) {
					_ = tcp.Close()
					return
				}
				return
			}
		}
	}()

	wg.Wait()
	return sent, received
}
