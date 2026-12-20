package zerotier

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DaemonStatus is the observable state of the local ZeroTier One process.
type DaemonStatus struct {
	Running     bool   `json:"running"`
	Online      bool   `json:"online,omitempty"`
	Version     string `json:"version,omitempty"`
	NodeID      string `json:"nodeId,omitempty"`
	Port        int    `json:"port,omitempty"`
	TCPFallback bool   `json:"tcpFallback,omitempty"`
	AutoStart   bool   `json:"autoStart"`
}

type Network struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Status      string   `json:"status,omitempty"`
	Type        string   `json:"type,omitempty"`
	Assignments []string `json:"assignments"`
	Interface   string   `json:"interface,omitempty"`
	AllowDNS    bool     `json:"allowDNS"`
	DNSServers  []string `json:"dnsServers,omitempty"`
	PeerCount   int      `json:"peerCount,omitempty"`
}

type Peer struct {
	ID        string `json:"id"`
	Role      string `json:"role,omitempty"`
	Path      string `json:"path,omitempty"`
	LatencyMs int    `json:"latencyMs,omitempty"`
	Version   string `json:"version,omitempty"`
}

type StatusResponse struct {
	Installed   bool         `json:"installed"`
	Access      string       `json:"access"`
	TokenMasked string       `json:"tokenMasked,omitempty"`
	Daemon      DaemonStatus `json:"daemon"`
	Networks    []Network    `json:"networks"`
	Peers       []Peer       `json:"peers"`
	LastError   string       `json:"lastError,omitempty"`
}

var validNetworkID = func(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, r := range id {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

type daemonClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newDaemonClient(port int, token string) *daemonClient {
	return &daemonClient{
		baseURL: "http://127.0.0.1:" + strconv.Itoa(port),
		token:   token,
		http:    &http.Client{Timeout: 3 * time.Second},
	}
}

func (c *daemonClient) do(ctx context.Context, method, path string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-ZT1-Auth", c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("zerotier daemon %s %s: status %d", method, path, resp.StatusCode)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode zerotier daemon response: %w", err)
		}
	}
	return nil
}

type wireStatus struct {
	Address           string `json:"address"`
	Version           string `json:"version"`
	Online            bool   `json:"online"`
	TCPFallbackActive bool   `json:"tcpFallbackActive"`
	Port              int    `json:"port"`
}

type wireNetwork struct {
	NWID              string   `json:"nwid"`
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Status            string   `json:"status"`
	Type              string   `json:"type"`
	AssignedAddresses []string `json:"assignedAddresses"`
	PortDeviceName    string   `json:"portDeviceName"`
	AllowDNS          bool     `json:"allowDNS"`
	DNSServers        []string `json:"dnsServers"`
}

type wirePeerPath struct {
	Address   string `json:"address"`
	Active    bool   `json:"active"`
	Preferred bool   `json:"preferred"`
	Latency   int    `json:"latency"`
	Relay     bool   `json:"relay"`
}

type wirePeer struct {
	Address string         `json:"address"`
	Role    string         `json:"role"`
	Version string         `json:"version"`
	Latency int            `json:"latency"`
	Paths   []wirePeerPath `json:"paths"`
}

func (w wireNetwork) normalize(peerCount int) Network {
	id := w.ID
	if id == "" {
		id = w.NWID
	}
	assignments := w.AssignedAddresses
	if assignments == nil {
		assignments = []string{}
	}
	dns := w.DNSServers
	if dns == nil {
		dns = []string{}
	}
	return Network{
		ID:          id,
		Name:        w.Name,
		Status:      w.Status,
		Type:        w.Type,
		Assignments: assignments,
		Interface:   w.PortDeviceName,
		AllowDNS:    w.AllowDNS,
		DNSServers:  dns,
		PeerCount:   peerCount,
	}
}

func decodeNetworks(data []byte) ([]wireNetwork, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []wireNetwork
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var byID map[string]wireNetwork
	if err := json.Unmarshal(data, &byID); err != nil {
		return nil, err
	}
	list := make([]wireNetwork, 0, len(byID))
	for id, nw := range byID {
		if nw.NWID == "" && nw.ID == "" {
			nw.NWID = id
		}
		list = append(list, nw)
	}
	return list, nil
}

func (c *daemonClient) nodeStatus(ctx context.Context) (wireStatus, error) {
	var out wireStatus
	err := c.do(ctx, http.MethodGet, "/status", nil, &out)
	return out, err
}

func (c *daemonClient) networks(ctx context.Context, peers []Peer) ([]Network, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/network", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ZT1-Auth", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("zerotier daemon GET /network: status %d", resp.StatusCode)
	}
	wire, err := decodeNetworks(data)
	if err != nil {
		return nil, fmt.Errorf("decode zerotier networks: %w", err)
	}
	out := make([]Network, 0, len(wire))
	for _, w := range wire {
		out = append(out, w.normalize(len(peers)))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (c *daemonClient) network(ctx context.Context, id string) (Network, error) {
	var w wireNetwork
	if err := c.do(ctx, http.MethodGet, "/network/"+id, nil, &w); err != nil {
		return Network{}, err
	}
	return w.normalize(0), nil
}

func (c *daemonClient) peers(ctx context.Context) ([]Peer, error) {
	var wire []wirePeer
	if err := c.do(ctx, http.MethodGet, "/peer", nil, &wire); err != nil {
		return nil, err
	}
	out := make([]Peer, 0, len(wire))
	for _, w := range wire {
		p := Peer{ID: w.Address, Role: w.Role, Version: w.Version, LatencyMs: w.Latency, Path: "DIRECT"}
		var best *wirePeerPath
		for i := range w.Paths {
			path := &w.Paths[i]
			if path.Preferred || path.Active {
				if best == nil || path.Preferred {
					best = path
				}
			}
		}
		if best == nil && len(w.Paths) > 0 {
			best = &w.Paths[0]
		}
		if best != nil {
			if best.Latency != 0 {
				p.LatencyMs = best.Latency
			}
			if best.Relay {
				p.Path = "RELAY"
			}
		}
		out = append(out, p)
	}
	return out, nil
}

func (c *daemonClient) join(ctx context.Context, id string) error {
	body := `{"allowManaged":true,"allowGlobal":false,"allowDefault":false,"allowDNS":false}`
	return c.do(ctx, http.MethodPost, "/network/"+id, strings.NewReader(body), nil)
}

func (c *daemonClient) leave(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/network/"+id, nil, nil)
}

func readDaemonPort(portFile string) (int, bool) {
	if portFile == "" {
		return 0, false
	}
	data, err := os.ReadFile(portFile)
	if err != nil {
		return 0, false
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || port <= 0 || port > 65535 {
		return 0, false
	}
	return port, true
}

func daemonListening(port int) bool {
	if port <= 0 {
		return false
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func daemonInstalled(tokenPath string) bool {
	if tokenPath == "" {
		return false
	}
	if _, err := os.Stat(tokenPath); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Dir(tokenPath)); err == nil {
		return true
	}
	return false
}

func detectAutoStart() bool {
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat("/Library/LaunchDaemons/com.zerotier.one.plist"); err != nil {
			return false
		}
		out, err := exec.Command("launchctl", "print-disabled", "system").Output()
		if err == nil && strings.Contains(string(out), `"com.zerotier.one" => disabled`) {
			return false
		}
		return true
	}
	paths := []string{
		"/etc/systemd/system/zerotier-one.service",
		"/lib/systemd/system/zerotier-one.service",
		"/usr/lib/systemd/system/zerotier-one.service",
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}
