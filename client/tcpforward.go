package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// DialTCP upgrades GET /api/remote-agent/tcp?target=… to a WebSocket that the
// server splices to the TCP connection it dialed, so a port the server can reach
// becomes usable from here. Caller owns the connection and must Close it.
//
// A target that refuses is a plain HTTP 502 with the dial error in its body; the
// error returned here carries that text.
func (c *Client) DialTCP(ctx context.Context, target string) (*websocket.Conn, error) {
	if c == nil {
		return nil, fmt.Errorf("client is nil")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, fmt.Errorf("target is required (host:port)")
	}
	wsURL, err := c.TCPForwardURL(target)
	if err != nil {
		return nil, err
	}
	hdr := http.Header{}
	if c.Token != "" {
		hdr.Set("Authorization", "Bearer "+c.Token)
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 10 * time.Second
	conn, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			if resp.StatusCode >= 400 {
				return nil, readAPIError(resp)
			}
		}
		return nil, fmt.Errorf("tcp forward dial: %w", err)
	}
	return conn, nil
}

// TCPForwardURL renders the tunnel endpoint for target on the configured server,
// http(s) becoming ws(s). A dry run prints it to show where the tunnel goes.
func (c *Client) TCPForwardURL(target string) (string, error) {
	base := strings.TrimRight(c.Server, "/")
	if base == "" {
		return "", fmt.Errorf("server URL is empty")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse server URL: %w", err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "ws", "wss":
		// ok
	default:
		return "", fmt.Errorf("unsupported server scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/remote-agent/tcp"
	q := url.Values{}
	q.Set("target", target)
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String(), nil
}
