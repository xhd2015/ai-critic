package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/xhd2015/ai-critic/server/tunnel"
)

// TunnelSign asks the server to mint a signed register URL.
func (c *Client) TunnelSign(req tunnel.SignRequest) (*tunnel.SignResponse, error) {
	var out tunnel.SignResponse
	if err := c.postJSON("/api/tunnel/sign", req, &out); err != nil {
		return nil, fmt.Errorf("tunnel sign: %w", err)
	}
	return &out, nil
}

// TunnelStatus reads tokens and connected peers.
func (c *Client) TunnelStatus() (*tunnel.StatusResponse, error) {
	var out tunnel.StatusResponse
	if err := c.getJSON("/api/tunnel/status", &out); err != nil {
		return nil, fmt.Errorf("tunnel status: %w", err)
	}
	return &out, nil
}

// TunnelRevoke removes one token by id, or every token when id is empty.
func (c *Client) TunnelRevoke(id string) error {
	if err := c.postJSON("/api/tunnel/revoke", map[string]string{"id": id}, nil); err != nil {
		return fmt.Errorf("tunnel revoke: %w", err)
	}
	return nil
}

// TunnelExec runs argv on a registered peer through the server's Tunnel
// Service and streams stdout/stderr events exactly like Exec.
func (c *Client) TunnelExec(tunnelName string, req ExecRequest, handler ExecHandler) (int, error) {
	if tunnelName == "" {
		return 0, fmt.Errorf("exec: tunnel name is required")
	}
	if len(req.Argv) == 0 {
		return 0, fmt.Errorf("exec: argv must contain at least the binary name")
	}
	body, err := json.Marshal(tunnel.ExecRequest{
		Tunnel: tunnelName,
		Argv:   req.Argv,
		Stdin:  req.Stdin,
	})
	if err != nil {
		return 0, fmt.Errorf("exec: marshal request: %w", err)
	}
	httpReq, err := c.NewRequest(http.MethodPost, "/api/tunnel/exec", bytes.NewReader(body))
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
	return consumeExecEvents(resp.Body, handler)
}

// TunnelExecArgv runs argv on a registered tunnel peer and writes its stdout
// and stderr to the supplied writers. It is the argv-only form used by
// structured peer protocols (for example gitp2p's helper), where the caller
// does not need the exec command's user/tmp-credential wrapping.
func (c *Client) TunnelExecArgv(tunnelName string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
	return c.TunnelExec(tunnelName, ExecRequest{Argv: argv, Stdin: stdin}, func(ev ExecEvent) {
		switch ev.Type {
		case "stdout":
			if stdout != nil {
				_, _ = io.WriteString(stdout, ev.Data)
			}
		case "stderr":
			if stderr != nil {
				_, _ = io.WriteString(stderr, ev.Data)
			}
		}
	})
}
