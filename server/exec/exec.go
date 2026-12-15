// Package exec exposes server-side command execution endpoints for the
// remote-agent CLI:
//
//   - POST /api/exec streams stdout/stderr as newline-delimited JSON (NDJSON)
//     and is used for non-interactive/scripted execution.
//   - GET /api/exec/ws upgrades to a WebSocket-backed PTY session and is used
//     when `remote-agent exec` is launched from an interactive terminal.
//
// Both endpoints resolve binaries via tool_exec so the server's configured
// PATH extensions apply the same way they do for other server-managed
// processes.
//
// NDJSON event protocol (one JSON object per line):
//
//	{"type":"stdout","data":"..."}
//	{"type":"stderr","data":"..."}
//	{"type":"heartbeat"}
//	{"type":"exit","code":N}
//	{"type":"error","message":"..."}
//
// `data` chunks are UTF-8 strings; non-UTF-8 bytes are replaced. Heartbeat
// events are emitted when no other event has been sent for
// ndjsonstream.HeartbeatInterval, to keep intermediaries (e.g. Cloudflare
// tunnels) from closing the connection on idle timeouts. Clients must
// accept (and may ignore) heartbeat events.
package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/exec/tool_exec"
	"github.com/xhd2015/ai-critic/server/ndjsonstream"
	"github.com/xhd2015/ai-critic/server/tmpcred"
	"github.com/xhd2015/ai-critic/server/wskeepalive"
	"github.com/xhd2015/dot-pkgs/go-pkgs/proc"
)

// ExecRequest is the JSON body accepted by POST /api/exec and by the exec
// WebSocket start message.
type ExecRequest struct {
	// Argv is the command and its arguments. Argv[0] is the binary and the
	// rest are passed as arguments. The binary is resolved via tool_exec,
	// which honours the server's PATH extensions.
	Argv []string `json:"argv"`

	// User is the remote user the command runs as. It is used to resolve
	// "~" / relative tmp-credential paths and to chown the installed files.
	User string `json:"user,omitempty"`

	// TmpCredentials are installed before the command starts and removed when
	// it finishes (including client disconnect, panic and server restart).
	TmpCredentials []tmpcred.File `json:"tmp_credentials,omitempty"`

	// Stdin is handed to the child as its standard input, which is how a script
	// travels without local quoting. Attaching it is announced with the
	// X-Exec-Stdin response header.
	Stdin []byte `json:"stdin,omitempty"`
}

type execControlMessage struct {
	Type string `json:"type"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

type wsConnWriter struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func (w *wsConnWriter) writeMessage(messageType int, data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.conn.WriteMessage(messageType, data)
}

func (w *wsConnWriter) writeJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return w.writeMessage(websocket.TextMessage, data)
}

var execWSUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

const execClientDisconnectGracePeriod = 500 * time.Millisecond

// maxExecStdinBytes mirrors client.MaxExecStdin: the body is base64 inside the
// JSON request, so the cap keeps one request small.
const maxExecStdinBytes = 4 << 20

// RegisterAPI registers the /api/exec endpoint.
func RegisterAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/exec", handleExec)
	mux.HandleFunc("/api/exec/ws", handleExecWebSocket)
}

func handleExec(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	if len(req.Argv) == 0 {
		writeJSONError(w, http.StatusBadRequest, "argv must contain at least the binary name")
		return
	}
	if len(req.Stdin) > maxExecStdinBytes {
		writeJSONError(w, http.StatusBadRequest,
			fmt.Sprintf("stdin is %d bytes, above the %d byte limit", len(req.Stdin), maxExecStdinBytes))
		return
	}

	prepared, err := tool_exec.New(req.Argv[0], req.Argv[1:], nil)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("failed to resolve command: %v", err))
		return
	}

	// Install short-lived credentials before anything is streamed, so a
	// preflight failure can still answer with a plain JSON error.
	installed, err := tmpcred.Store.Install(req.User, req.TmpCredentials)
	if err != nil {
		status := http.StatusBadRequest
		var conflict *tmpcred.ConflictError
		if errors.As(err, &conflict) {
			status = http.StatusConflict
		}
		writeJSONError(w, status, err.Error())
		return
	}
	defer tmpcred.Store.Remove(installed)

	// Bind the child process to a cancellable child of the request context.
	// The request context alone is not enough: a silent command (no output)
	// would not notice a dead client until its next write, so the liveness
	// probe below cancels this context on the first failed write.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	ctxCmd := exec.CommandContext(ctx, prepared.Path, prepared.Args[1:]...)
	ctxCmd.Env = prepared.Env
	ctxCmd.Dir = prepared.Dir
	if req.Stdin != nil {
		ctxCmd.Stdin = bytes.NewReader(req.Stdin)
	}
	proc.SetProcessGroup(ctxCmd)

	// Announce that stdin was attached: a client that sent one and does not see
	// this header knows it is talking to a server that ignored the field.
	if req.Stdin != nil {
		w.Header().Set("X-Exec-Stdin", strconv.Itoa(len(req.Stdin)))
	}

	// Switch response to NDJSON streaming BEFORE we start writing events.
	stream := ndjsonstream.NewWriter(w)

	// Heartbeat loop: emit a heartbeat event when the stream has been idle
	// for HeartbeatInterval, so reverse proxies (e.g. Cloudflare tunnels)
	// don't drop the connection while a long-running command produces no
	// output. Stops when the handler returns.
	stopHeartbeat := make(chan struct{})
	var heartbeatDone sync.WaitGroup
	heartbeatDone.Add(1)
	go func() {
		defer heartbeatDone.Done()
		ndjsonstream.RunHeartbeat(stream, ndjsonstream.HeartbeatInterval, stopHeartbeat)
	}()
	defer func() {
		close(stopHeartbeat)
		heartbeatDone.Wait()
	}()

	// Liveness probe: heartbeat every 3s; the first failed write means the
	// client is gone, so cancel the command and let the deferred credential
	// cleanup run immediately instead of after the command finishes.
	go func() {
		probe := time.NewTicker(3 * time.Second)
		defer probe.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-probe.C:
				if err := stream.SendEvent(map[string]any{"type": "heartbeat"}); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	stdoutPipe, err := ctxCmd.StdoutPipe()
	if err != nil {
		stream.SendError(fmt.Sprintf("stdout pipe: %v", err))
		return
	}
	stderrPipe, err := ctxCmd.StderrPipe()
	if err != nil {
		stream.SendError(fmt.Sprintf("stderr pipe: %v", err))
		return
	}

	if err := ctxCmd.Start(); err != nil {
		stream.SendError(fmt.Sprintf("failed to start: %v", err))
		return
	}
	stopGroupKill := killGroupOnCancel(ctx, ctxCmd, stdoutPipe, stderrPipe)
	defer stopGroupKill()

	// Read stdout and stderr concurrently, forwarding each chunk to the
	// client as it arrives.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		pumpPipe(stdoutPipe, "stdout", stream)
	}()
	go func() {
		defer wg.Done()
		pumpPipe(stderrPipe, "stderr", stream)
	}()
	wg.Wait()

	exitCode := 0
	waitErr := ctxCmd.Wait()
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			stream.SendError(fmt.Sprintf("wait: %v", waitErr))
			return
		}
	}

	stream.Send(map[string]any{"type": "exit", "code": exitCode})
}

func handleExecWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := execWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		http.Error(w, "Failed to upgrade connection", http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	// A quiet command produces no output, so ping to survive the public hop.
	stopKeepalive := wskeepalive.Start(conn, wskeepalive.DefaultInterval)
	defer stopKeepalive()

	req, err := readExecStartMessage(conn)
	if err != nil {
		_ = writeExecWSError(conn, err.Error())
		return
	}

	prepared, err := tool_exec.New(req.Argv[0], req.Argv[1:], nil)
	if err != nil {
		_ = writeExecWSError(conn, fmt.Sprintf("failed to resolve command: %v", err))
		return
	}

	installed, err := tmpcred.Store.Install(req.User, req.TmpCredentials)
	if err != nil {
		_ = writeExecWSError(conn, err.Error())
		return
	}
	defer tmpcred.Store.Remove(installed)

	ctxCmd := exec.CommandContext(r.Context(), prepared.Path, prepared.Args[1:]...)
	ctxCmd.Env = prepared.Env
	ctxCmd.Dir = prepared.Dir
	// No proc.SetProcessGroup here: pty.StartWithSize sets Setsid, which already
	// makes the child its own session/process-group leader. Setting Setpgid too
	// makes the child a group leader *before* setsid runs, and setsid then fails
	// with EPERM ("fork/exec: operation not permitted"). KillGroup(-pid) still
	// works because with Setsid the group id equals the child pid.

	ptmx, err := pty.StartWithSize(ctxCmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		_ = writeExecWSError(conn, fmt.Sprintf("failed to start: %v", err))
		return
	}
	defer ptmx.Close()

	writer := &wsConnWriter{conn: conn}

	stdinErrCh := make(chan error, 1)
	go func() {
		stdinErrCh <- forwardExecInput(conn, ptmx)
	}()

	outputErrCh := make(chan error, 1)
	go func() {
		outputErrCh <- pumpExecPTY(ptmx, writer)
	}()

	waitErrCh := make(chan error, 1)
	go func() {
		waitErrCh <- ctxCmd.Wait()
	}()

	select {
	case waitErr := <-waitErrCh:
		exitCode, err := execExitCode(waitErr)
		if err != nil {
			sendExecWSResult(writer, stdinErrCh, map[string]any{"type": "error", "message": fmt.Sprintf("wait: %v", err)})
			return
		}
		if outputErr := <-outputErrCh; outputErr != nil {
			return
		}
		sendExecWSResult(writer, stdinErrCh, map[string]any{"type": "exit", "code": exitCode})
	case <-stdinErrCh:
		killProcess(ctxCmd)
		<-waitErrCh
	case err := <-outputErrCh:
		if err == nil {
			waitErr := <-waitErrCh
			exitCode, exitErr := execExitCode(waitErr)
			if exitErr != nil {
				sendExecWSResult(writer, stdinErrCh, map[string]any{"type": "error", "message": fmt.Sprintf("wait: %v", exitErr)})
				return
			}
			sendExecWSResult(writer, stdinErrCh, map[string]any{"type": "exit", "code": exitCode})
			return
		}
		killProcess(ctxCmd)
		<-waitErrCh
	}
}

// pumpPipe reads from pipe and forwards each non-empty chunk as a typed event.
func pumpPipe(pipe io.Reader, kind string, stream *ndjsonstream.Writer) {
	buf := make([]byte, 32*1024)
	for {
		n, err := pipe.Read(buf)
		if n > 0 {
			stream.Send(map[string]any{"type": kind, "data": safeString(buf[:n])})
		}
		if err != nil {
			return
		}
	}
}

// safeString returns s as a valid UTF-8 string, replacing invalid sequences
// with U+FFFD. This keeps the JSON encoder's output meaningful on binary
// output (and avoids silently dropping bytes).
func safeString(b []byte) string {
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

func readExecStartMessage(conn *websocket.Conn) (*ExecRequest, error) {
	msgType, data, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	if msgType != websocket.TextMessage {
		return nil, fmt.Errorf("expected exec start request")
	}

	var req ExecRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, fmt.Errorf("invalid exec start request: %w", err)
	}
	if len(req.Argv) == 0 {
		return nil, fmt.Errorf("argv must contain at least the binary name")
	}
	return &req, nil
}

func writeExecWSError(conn *websocket.Conn, message string) error {
	return conn.WriteJSON(map[string]any{"type": "error", "message": message})
}

func forwardExecInput(conn *websocket.Conn, ptmx *os.File) error {
	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if msgType == websocket.TextMessage {
			var msg execControlMessage
			if err := json.Unmarshal(data, &msg); err == nil && msg.Type == "resize" {
				if msg.Cols > 0 && msg.Rows > 0 {
					_ = pty.Setsize(ptmx, &pty.Winsize{
						Rows: uint16(msg.Rows),
						Cols: uint16(msg.Cols),
					})
				}
				continue
			}
		}
		if _, err := ptmx.Write(data); err != nil {
			return err
		}
	}
}

func pumpExecPTY(ptmx *os.File, writer *wsConnWriter) error {
	buf := make([]byte, 32*1024)
	for {
		n, err := ptmx.Read(buf)
		if n > 0 {
			if writeErr := writer.writeMessage(websocket.BinaryMessage, buf[:n]); writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			if isExpectedPTYClose(err) {
				return nil
			}
			return err
		}
	}
}

func isExpectedPTYClose(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
		return true
	}
	// On Linux PTYs commonly report EIO when the slave side closes after the
	// child process exits. Treat that the same as EOF so we can still emit the
	// final exit status to the client.
	return errors.Is(err, syscall.EIO)
}

func execExitCode(waitErr error) (int, error) {
	if waitErr == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return 0, waitErr
}

func killProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	// The direct child may be a shell that already forked the real work, so
	// take the whole group down.
	_ = proc.KillGroup(cmd.Process.Pid)
	_ = cmd.Process.Kill()
}

// killGroupOnCancel reaps the child's process group when ctx is cancelled and
// unblocks the pipe readers, so the handler returns (and the deferred
// credential cleanup runs) even if a grandchild still holds the pipes.
func killGroupOnCancel(ctx context.Context, cmd *exec.Cmd, pipes ...io.Closer) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			if cmd.Process != nil {
				_ = proc.KillGroup(cmd.Process.Pid)
			}
			for _, p := range pipes {
				if p != nil {
					_ = p.Close()
				}
			}
		case <-done:
		}
	}()
	return func() { close(done) }
}

func sendExecWSResult(writer *wsConnWriter, stdinErrCh <-chan error, payload map[string]any) {
	_ = writer.writeJSON(payload)
	waitForExecClientDisconnect(stdinErrCh, execClientDisconnectGracePeriod)
}

func waitForExecClientDisconnect(stdinErrCh <-chan error, timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-stdinErrCh:
	case <-timer.C:
	}
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}
