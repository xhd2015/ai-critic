package client

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// The opaque transport layer, client side (docs/arch/opaque-transport-layer.md).
//
// UseTunnel makes one client reach the Tunnel Service peer named by the alias
// instead of the host its Server names. Everything the client sends — plain
// requests, SSE streams, WebSocket upgrades — then rides one byte stream,
// because the only thing that changed is which dialer the transport uses.

// UseTunnel routes every request and WebSocket of this client through the
// Tunnel Service peer tunnelName. The owner server (where the dial endpoint
// lives) is the client's Server; the peer's registered forward target decides
// where the stream lands.
func (c *Client) UseTunnel(tunnelName string) error {
	tunnelName = strings.TrimSpace(tunnelName)
	if tunnelName == "" {
		return fmt.Errorf("tunnel name is required")
	}
	if strings.TrimSpace(c.Server) == "" {
		return fmt.Errorf("server URL is empty")
	}
	c.dialBase = strings.TrimRight(c.Server, "/")
	c.tunnel = tunnelName

	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return fmt.Errorf("default transport is not *http.Transport")
	}
	clone := tr.Clone()
	clone.DialContext = c.DialContext
	c.HTTPClient = &http.Client{Transport: clone}
	return nil
}

// Tunnel reports the peer this client is routed through, "" when direct.
func (c *Client) Tunnel() string { return c.tunnel }

// DialContext dials addr the way this client reaches its server: plain TCP
// when direct, a tunnel stream when UseTunnel set a peer. It is the one dial
// seam of the transport layer, so anything that dials through the client — an
// http.Transport, a gorilla WebSocket dialer — inherits the tunnel.
func (c *Client) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if c.tunnel == "" {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	owner := c.dialBase
	if owner == "" {
		owner = c.Server
	}
	return c.dialTunnel(ctx, owner, c.tunnel)
}

// TunnelDialContext returns a dial function for tunnelName. The addr the
// caller passes is ignored: a tunnel stream lands where the peer's
// registration points.
func (c *Client) TunnelDialContext(tunnelName string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	owner := c.dialBase
	if owner == "" {
		owner = c.Server
	}
	return func(ctx context.Context, _ string, _ string) (net.Conn, error) {
		return c.dialTunnel(ctx, owner, tunnelName)
	}
}

// WSDialer returns the dialer for this client's WebSocket endpoints. Under a
// tunnel it dials through the same seam; otherwise it is a plain dialer.
func (c *Client) WSDialer() *websocket.Dialer {
	d := *websocket.DefaultDialer
	if c.tunnel != "" {
		d.NetDialContext = c.DialContext
	}
	return &d
}

// dialTunnel opens one byte stream to the peer named tunnelName on the Tunnel
// Service at ownerBase, authenticated with this client's token for that owner.
func (c *Client) dialTunnel(ctx context.Context, ownerBase, tunnelName string) (net.Conn, error) {
	wsURL, err := tunnelDialURL(ownerBase, tunnelName)
	if err != nil {
		return nil, err
	}
	hdr := http.Header{}
	if c.Token != "" {
		hdr.Set("Authorization", "Bearer "+c.Token)
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 15 * time.Second
	conn, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			if resp.StatusCode >= 400 {
				return nil, readAPIError(resp)
			}
		}
		return nil, fmt.Errorf("tunnel dial %s: %w", tunnelName, err)
	}
	return newWSNetConn(conn), nil
}

// tunnelDialURL renders the dial endpoint of a tunnel owner.
func tunnelDialURL(ownerBase, tunnelName string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(ownerBase), "/")
	if base == "" {
		return "", fmt.Errorf("server URL is empty")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse server URL: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
		// already a ws base
	default:
		return "", fmt.Errorf("unsupported server scheme %q", u.Scheme)
	}
	// Match the localhost → 127.0.0.1 rewrite the other endpoints apply.
	if u.Hostname() == "localhost" {
		u.Host = strings.Replace(u.Host, "localhost", "127.0.0.1", 1)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/tunnel/dial"
	q := url.Values{}
	q.Set("tunnel", tunnelName)
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String(), nil
}

// wsEndpointURL builds the ws(s) URL of path on this client's server. Under a
// tunnel the scheme is ws even for an https server: the stream already lands
// on the peer's own plain-HTTP server, and the dialer (not TLS) is what
// reaches it.
func (c *Client) wsEndpointURL(path string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.Server), "/")
	if base == "" {
		return "", fmt.Errorf("server URL is empty")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse server URL: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "ws":
	case "https":
		if c.tunnel != "" {
			u.Scheme = "ws"
		} else {
			u.Scheme = "wss"
		}
	case "wss":
		if c.tunnel != "" {
			u.Scheme = "ws"
		}
	default:
		return "", fmt.Errorf("unsupported server scheme %q", u.Scheme)
	}
	if u.Hostname() == "localhost" {
		u.Host = strings.Replace(u.Host, "localhost", "127.0.0.1", 1)
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// WSURL renders the ws(s) URL for path (and optional query) on this client's
// server. Under a tunnel the scheme is ws and the dialer, not TLS, reaches the
// peer's plain-HTTP server. A caller that builds its own WebSocket URL uses
// this instead of rewriting Server, so the tunnel choice reaches it.
func (c *Client) WSURL(path string, query url.Values) (string, error) {
	raw, err := c.wsEndpointURL(path)
	if err != nil {
		return "", err
	}
	if len(query) == 0 {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// RequestBase is the base URL this client's requests are addressed to: Server
// when direct, and under a tunnel the same host with the scheme forced to http,
// because the stream already lands on the peer's own plain-HTTP server. A host
// that builds URLs for this client's server (for example the pty client) uses
// this instead of Server.
func (c *Client) RequestBase() string { return c.requestBase() }

// requestBase is the base URL requests are sent to. Under a tunnel it is the
// same host the alias named with the scheme forced to http: the dialer carries
// the bytes to the peer, whose own server speaks plain HTTP.
func (c *Client) requestBase() string {
	if c.tunnel == "" {
		return c.Server
	}
	u, err := url.Parse(c.Server)
	if err != nil {
		return c.Server
	}
	u.Scheme = "http"
	return strings.TrimRight(u.String(), "/")
}
