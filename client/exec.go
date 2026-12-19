package client

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/xhd2015/dot-pkgs/go-pkgs/file/tmpcred"
)

// ExecRequest is the body of POST /api/exec. Kept in sync with the server's
// server/exec.ExecRequest.
// MaxExecStdin caps the stdin payload a command may receive: a script is small,
// and the body travels base64-encoded inside the JSON request.
const MaxExecStdin = 4 << 20

type ExecRequest struct {
	Argv []string `json:"argv"`

	// User is the remote user the command runs as (used to resolve ~ and
	// relative tmp-credential paths and to chown the installed files).
	User string `json:"user,omitempty"`

	// TmpCredentials are installed for the duration of this one command and
	// removed afterwards.
	TmpCredentials []ExecTmpCredential `json:"tmp_credentials,omitempty"`

	// Stdin is handed to the remote process as its standard input, so a script
	// can travel without any local quoting. The server confirms it with the
	// X-Exec-Stdin response header; a server that predates this field ignores it.
	Stdin []byte `json:"stdin,omitempty"`
}

// ExecTmpCredential is one short-lived credential file. It is an alias of the
// shared lifecycle type so the wire format has exactly one definition.
type ExecTmpCredential = tmpcred.File

// ExecEvent is one NDJSON record returned by POST /api/exec.
//
// Type is one of:
//   - "stdout"    — Data carries a chunk of the remote process's stdout.
//   - "stderr"    — Data carries a chunk of the remote process's stderr.
//   - "heartbeat" — Keep-alive ping emitted during idle gaps. Safe to ignore.
//   - "exit"      — Code carries the remote process's exit code; stream ends.
//   - "error"     — Message carries a server-side error; stream ends.
type ExecEvent struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// ExecHandler receives streamed events. It may be called concurrently is NOT
// a concern -- the client consumes the response serially.
type ExecHandler func(ExecEvent)

// Exec runs argv as a subprocess on the server and streams its stdout/stderr
// back via handler. The returned exit code mirrors the remote process's exit
// code on success. A non-zero remote exit code is NOT returned as a Go
// error; inspect the returned code. An error is returned only when the HTTP
// call itself failed, the server refused the request, the stream was
// truncated, or the server emitted an "error" event.
func (c *Client) Exec(req ExecRequest, handler ExecHandler) (int, error) {
	if len(req.Argv) == 0 {
		return 0, fmt.Errorf("exec: argv must contain at least the binary name")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return 0, fmt.Errorf("exec: marshal request: %w", err)
	}

	httpReq, err := c.NewRequest(http.MethodPost, "/api/exec", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")

	resp, err := c.Do(httpReq)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, readAPIError(resp)
	}
	// A server that does not know the field ignores it, and the remote command
	// would run with no input at all: fail loudly instead of doing nothing.
	if len(req.Stdin) > 0 && resp.Header.Get("X-Exec-Stdin") == "" {
		return 0, fmt.Errorf("exec: the server ignored stdin (it is older than this client); deploy a matching server build")
	}
	return consumeExecEvents(resp.Body, handler)
}

// consumeExecEvents scans an NDJSON exec stream (shared by /api/exec and
// /api/tunnel/exec) and returns the remote exit code.
func consumeExecEvents(body io.Reader, handler ExecHandler) (int, error) {
	scanner := bufio.NewScanner(body)
	// Chunks can be large (32 KiB on the server), so lift the default limit.
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var (
		exitCode  int
		sawExit   bool
		streamErr error
	)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev ExecEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return 0, fmt.Errorf("exec: decode event: %w", err)
		}
		if ev.Type == "keepalive" || ev.Type == "heartbeat" {
			continue // holds the connection open; the caller has nothing to do with it
		}
		if handler != nil {
			handler(ev)
		}
		switch ev.Type {
		case "exit":
			exitCode = ev.Code
			sawExit = true
		case "error":
			streamErr = fmt.Errorf("server error: %s", ev.Message)
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("exec: read stream: %w", err)
	}
	if streamErr != nil {
		return 0, streamErr
	}
	if !sawExit {
		return 0, fmt.Errorf("exec: stream ended without exit event")
	}
	return exitCode, nil
}
