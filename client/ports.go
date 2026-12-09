package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// LocalPort is one row from GET /api/ports/local.
type LocalPort struct {
	Port    int    `json:"port"`
	PID     int    `json:"pid"`
	PPID    int    `json:"ppid"`
	Command string `json:"command"`
	Cmdline string `json:"cmdline"`
}

// PortForwardInfo is one persistent port forward from GET /api/ports.
type PortForwardInfo struct {
	ID        string        `json:"id,omitempty"`
	Target    *OriginTarget `json:"target,omitempty"`
	Origin    *TargetCheck  `json:"origin,omitempty"`
	LocalPort int           `json:"localPort"`
	Label     string        `json:"label"`
	PublicURL string        `json:"publicUrl"`
	Status    string        `json:"status"`
	Provider  string        `json:"provider"`
	Type      string        `json:"type"`
	// Bootstrap marks a forward the server started for itself at boot (a domain tunnel), rather
	// than one somebody asked for. With Type it is what tells apart two rows that otherwise
	// render as identical URLs — the ambiguity 'port mapping list' used to leave.
	Bootstrap bool      `json:"bootstrap,omitempty"`
	Error     string    `json:"error,omitempty"`
	Auth      *PortAuth `json:"auth,omitempty"`
}

// PortAuth is the login hop attached to a port mapping.
type PortAuth struct {
	Required  bool   `json:"required"`
	Ephemeral bool   `json:"ephemeral,omitempty"`
	TokenMode string `json:"tokenMode,omitempty"`
	User      string `json:"user,omitempty"`
	Token     string `json:"token,omitempty"`
	// AuthServer outsources token verification to another service: the mapping
	// forwards the token and gets back whether it is valid, when it expires and
	// which user it belongs to.
	AuthServer string `json:"authServer,omitempty"`
	// AuthServerSecretFile is read on the machine running the hop and sent as
	// the verifier's service secret.
	AuthServerSecretFile string `json:"authServerSecretFile,omitempty"`
}

// PortVisit is an ad-hoc visit session from /api/ports/visit.
type PortVisit struct {
	Target      *OriginTarget `json:"target,omitempty"`
	ID          string        `json:"id"`
	Port        int           `json:"port"`
	ProxyPort   int           `json:"proxy_port,omitempty"`
	PublicURL   string        `json:"public_url"`
	Provider    string        `json:"provider"`
	Hostname    string        `json:"hostname,omitempty"`
	IdleSeconds float64       `json:"idle_seconds"`
	Status      string        `json:"status"`
	Listening   bool          `json:"listening"`
}

// ListLocalPorts returns remote listening ports (GET /api/ports/local).
func (c *Client) ListLocalPorts() ([]LocalPort, error) {
	var out []LocalPort
	if err := c.getJSON("/api/ports/local", &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []LocalPort{}
	}
	return out, nil
}

// ListPortForwards returns persistent port forwards (GET /api/ports).
func (c *Client) ListPortForwards() ([]PortForwardInfo, error) {
	var out []PortForwardInfo
	if err := c.getJSON("/api/ports", &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []PortForwardInfo{}
	}
	return out, nil
}

// ListPortMappingNames returns every saved port → domain name
// (GET /api/ports/mapping-names). The server keeps the name after the forward is
// removed, so a port can be republished at the same hostname later.
func (c *Client) ListPortMappingNames() (map[string]string, error) {
	out := map[string]string{}
	if err := c.getJSON("/api/ports/mapping-names", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SetPortMappingName remembers the domain used for a port
// (POST /api/ports/mapping-names).
func (c *Client) SetPortMappingName(port int, domain string) error {
	return c.postJSON("/api/ports/mapping-names", map[string]interface{}{
		"port":   port,
		"domain": domain,
	}, nil)
}

// DeletePortMappingName forgets the saved domain for a port
// (DELETE /api/ports/mapping-names?port=). The forward itself is untouched.
func (c *Client) DeletePortMappingName(port int) error {
	q := url.Values{}
	q.Set("port", strconv.Itoa(port))
	return c.sendJSON(http.MethodDelete, "/api/ports/mapping-names?"+q.Encode(), nil, nil)
}

// AddPortForward publishes a port at a hostname (POST /api/ports). The server
// builds the hostname from subdomain+baseDomain when both are set, otherwise it
// uses label as the hostname verbatim.
func (c *Client) AddPortForward(port int, label, provider, baseDomain, subdomain string) error {
	_, err := c.AddPortForwardAuth(port, label, provider, baseDomain, subdomain, PortAuth{})
	return err
}

// AddPortForwardAuth is AddPortForward with an optional login hop.
// The returned forward includes auth.token when the server generated one.
func (c *Client) AddPortForwardAuth(port int, label, provider, baseDomain, subdomain string, auth PortAuth) (*PortForwardInfo, error) {
	body := map[string]interface{}{
		"port":     port,
		"label":    label,
		"provider": provider,
	}
	if baseDomain != "" {
		body["baseDomain"] = baseDomain
	}
	if subdomain != "" {
		body["subdomain"] = subdomain
	}
	body["auth"] = auth
	var out PortForwardInfo
	if err := c.postJSON("/api/ports", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListPortMappingAuth returns saved mapping auth flags
// (GET /api/ports/mapping-auth).
func (c *Client) ListPortMappingAuth() (map[string]PortAuth, error) {
	out := map[string]PortAuth{}
	if err := c.getJSON("/api/ports/mapping-auth", &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]PortAuth{}
	}
	return out, nil
}

// DeletePortMappingAuth forgets saved auth flags for a port
// (DELETE /api/ports/mapping-auth?port=).
func (c *Client) DeletePortMappingAuth(port int) error {
	q := url.Values{}
	q.Set("port", strconv.Itoa(port))
	return c.sendJSON(http.MethodDelete, "/api/ports/mapping-auth?"+q.Encode(), nil, nil)
}

// RemovePortForward stops publishing a port (DELETE /api/ports?port=). The saved
// mapping name is deliberately left alone — use DeletePortMappingName to clear it.
func (c *Client) RemovePortForward(port int) error {
	q := url.Values{}
	q.Set("port", strconv.Itoa(port))
	return c.sendJSON(http.MethodDelete, "/api/ports?"+q.Encode(), nil, nil)
}

// StartPortVisit starts an ad-hoc visit (POST /api/ports/visit).
// idle <= 0 means the server default (10m).
func (c *Client) StartPortVisit(port int, provider string, idle time.Duration) (*PortVisit, error) {
	return c.StartPortVisitTarget(port, provider, idle, nil)
}
func (c *Client) StartPortVisitTarget(port int, provider string, idle time.Duration, target *OriginTarget) (*PortVisit, error) {
	body := map[string]interface{}{
		"port": port,
	}
	if strings.TrimSpace(provider) != "" {
		body["provider"] = provider
	}
	if idle > 0 {
		body["idle_seconds"] = idle.Seconds()
	}
	if target != nil {
		body["target"] = target
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := c.NewRequest(http.MethodPost, "/api/ports/visit", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readAPIError(resp)
	}
	var out PortVisit
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode /api/ports/visit: %w", err)
	}
	return &out, nil
}

// ListPortVisits lists active ad-hoc visits (GET /api/ports/visit).
func (c *Client) ListPortVisits() ([]PortVisit, error) {
	var out []PortVisit
	if err := c.getJSON("/api/ports/visit", &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []PortVisit{}
	}
	return out, nil
}

// StopPortVisit stops an ad-hoc visit by id or local port string.
func (c *Client) StopPortVisit(idOrPort string) error {
	idOrPort = strings.TrimSpace(idOrPort)
	if idOrPort == "" {
		return fmt.Errorf("id or port required")
	}
	q := url.Values{}
	if _, err := strconv.Atoi(idOrPort); err == nil {
		q.Set("port", idOrPort)
	} else {
		q.Set("id", idOrPort)
	}
	req, err := c.NewRequest(http.MethodDelete, "/api/ports/visit?"+q.Encode(), nil)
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
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}
