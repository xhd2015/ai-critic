// Package client is an HTTP client for the ai-critic server, suitable for
// use by CLIs and other Go programs. It mirrors the behaviour of the web
// frontend (chunked uploads, bearer-token auth, etc.).
package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to an ai-critic server over HTTP.
type Client struct {
	// Server is the base URL, e.g. "https://host.example.com". Trailing
	// slashes are stripped automatically.
	Server string
	// Token is the bearer token used for auth. May be empty.
	Token string
	// HTTPClient is the underlying *http.Client. If nil, http.DefaultClient is used.
	HTTPClient *http.Client

	// tunnel is the Tunnel Service peer UseTunnel routed this client through,
	// "" when the client talks to Server directly. dialBase is the owner
	// server a tunnel stream is opened on (Server before the request base was
	// switched to the peer's plain-HTTP server).
	tunnel   string
	dialBase string
}

// New constructs a Client, trimming trailing slashes from server.
func New(server string, token string) *Client {
	return &Client{
		Server: strings.TrimRight(server, "/"),
		Token:  token,
	}
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

// NewRequest builds an http.Request against the configured server with the
// Authorization header set when a token is configured.
func (c *Client) NewRequest(method, path string, body io.Reader) (*http.Request, error) {
	reqURL := c.requestBase() + path
	if strings.Contains(reqURL, "://localhost") {
		reqURL = strings.Replace(reqURL, "://localhost", "://127.0.0.1", 1)
	}
	req, err := http.NewRequest(method, reqURL, body)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	return req, nil
}

// Do executes the request with the configured HTTP client.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	return c.httpClient().Do(req)
}

// PingResult is returned by Ping.
type PingResult struct {
	Latency time.Duration `json:"latency_ms"`
}

// Ping calls GET /ping and expects the plain-text body "pong".
// Authentication is not required, but a token is sent when configured.
func (c *Client) Ping() (*PingResult, error) {
	start := time.Now()
	req, err := c.NewRequest(http.MethodGet, "/ping", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read ping response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 120 {
			snippet = snippet[:120] + "..."
		}
		if snippet == "" {
			return nil, fmt.Errorf("unexpected status %s", resp.Status)
		}
		return nil, fmt.Errorf("unexpected status %s: %s", resp.Status, snippet)
	}
	if strings.TrimSpace(string(body)) != "pong" {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 80 {
			snippet = snippet[:80] + "..."
		}
		return nil, fmt.Errorf("unexpected response %q (want pong)", snippet)
	}
	return &PingResult{Latency: time.Since(start)}, nil
}

// AuthStatusResult is returned by AuthStatus.
type AuthStatusResult struct {
	Initialized bool   `json:"initialized"`
	OK          bool   `json:"ok"`
	Status      string `json:"status"`
}

// AuthStatus calls GET /api/auth/status and returns a structured result.
// The returned error is non-nil only for network/protocol errors, not
// for auth failures (which are reflected in the result).
func (c *Client) AuthStatus() (*AuthStatusResult, error) {
	req, err := c.NewRequest(http.MethodGet, "/api/auth/status", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var result AuthStatusResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode auth status response: %w", err)
	}
	result.OK = result.Status == "ok"
	return &result, nil
}

// CheckAuth verifies the server + token are valid by calling /api/auth/check.
func (c *Client) CheckAuth() error {
	req, err := c.NewRequest(http.MethodGet, "/api/auth/check", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return readAPIError(resp)
	}
	io.Copy(io.Discard, resp.Body)
	return nil
}

// HomeInfo is the response of /api/files/home.
type HomeInfo struct {
	Home string `json:"home"`
	Cwd  string `json:"cwd"`
}

// GetHome fetches the server's home directory and working directory.
func (c *Client) GetHome() (*HomeInfo, error) {
	req, err := c.NewRequest(http.MethodGet, "/api/files/home", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readAPIError(resp)
	}

	var out HomeInfo
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("failed to decode home response: %w", err)
	}
	if out.Home == "" {
		return nil, fmt.Errorf("server returned empty home dir")
	}
	return &out, nil
}

// readAPIError extracts a readable error from a non-2xx response.
func readAPIError(resp *http.Response) error {
	data, _ := io.ReadAll(resp.Body)
	return ErrorFromResponse(resp.StatusCode, resp.Status, data)
}

// ErrorFromResponse is the error a non-2xx response produces, for callers that
// got the status and body over another wire (the tunnel peer helper).
func ErrorFromResponse(statusCode int, status string, data []byte) error {
	if status == "" {
		status = fmt.Sprintf("%d", statusCode)
	}
	var errResp struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &errResp) == nil && errResp.Error != "" {
		return fmt.Errorf("%s: %s", status, errResp.Error)
	}
	snippet := strings.TrimSpace(string(data))
	if len(snippet) > 200 {
		snippet = snippet[:200] + "..."
	}
	if snippet == "" {
		return fmt.Errorf("%s", status)
	}
	return fmt.Errorf("%s: %s", status, snippet)
}
