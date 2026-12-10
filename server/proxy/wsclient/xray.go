package wsclient

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/xhd2015/ai-critic/server/proxy/wsproxy"
)

// xrayConfigFor renders the xray config for one client: HTTP + SOCKS inbounds
// both routing to the VMess/WS outbound. It mirrors the CLI's sidecar config so
// a hand-started client and a service-managed one behave identically.
//
// tunnelDomains splits the traffic in-process: a request for one of those
// domains goes through the tunnel, everything else leaves through the "direct"
// freedom outbound. That is what lets the client be used as a plain system-wide
// HTTP proxy without a PAC file — the proxy itself decides per request.
// An empty list keeps the old behaviour (every target tunnelled).
func xrayConfigFor(p *VMessParams, httpPort, socksPort int, tunnelDomains []string) ([]byte, error) {
	if p == nil {
		return nil, fmt.Errorf("nil vmess params")
	}
	if p.Host == "" || p.UUID == "" {
		return nil, fmt.Errorf("vmess params are missing host or id")
	}
	port := p.Port
	if port == "" {
		port = "443"
	}
	network := p.Network
	if network == "" {
		network = "ws"
	}
	path := p.Path
	if path == "" {
		path = "/ws"
	}
	security := "tls"
	if p.TLS == "" || jequals(p.TLS, "none") {
		security = "none"
	}
	sni := p.SNI
	if sni == "" {
		sni = p.Host
	}

	stream := map[string]any{
		"network": network,
		"wsSettings": map[string]any{
			"path":    path,
			"headers": map[string]string{"Host": p.Host},
		},
	}
	if security == "tls" {
		stream["security"] = "tls"
		stream["tlsSettings"] = map[string]any{"serverName": sni}
	} else {
		stream["security"] = "none"
	}

	cfg := map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"inbounds": []map[string]any{
			{
				"tag":      "http-in",
				"listen":   "127.0.0.1",
				"port":     httpPort,
				"protocol": "http",
				"settings": map[string]any{},
			},
			{
				"tag":      "socks-in",
				"listen":   "127.0.0.1",
				"port":     socksPort,
				"protocol": "socks",
				"settings": map[string]any{"udp": true, "auth": "noauth"},
			},
		},
		"outbounds": []map[string]any{
			{
				"tag":      "vmess-ws",
				"protocol": "vmess",
				"settings": map[string]any{
					"vnext": []map[string]any{{
						"address": p.Host,
						"port":    portOf(port),
						"users": []map[string]any{{
							"id":       p.UUID,
							"alterId":  0,
							"security": "auto",
						}},
					}},
				},
				"streamSettings": stream,
			},
			{"tag": "direct", "protocol": "freedom", "settings": map[string]any{}},
		},
		"routing": map[string]any{
			"domainStrategy": "AsIs",
			"rules":          routingRules(tunnelDomains),
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// localBypassCIDRs are never tunnelled, whatever the domain list says. A
// system-wide proxy must not swallow the host's own loopback services (the
// ai-critic API, a local dev server) or mDNS names, and it must not try to
// resolve link-local IPv6 through a remote exit.
var localBypassCIDRs = []string{"127.0.0.0/8", "::1/128"}

// routingRules builds the client's split-routing table.
//
// Order matters: the loopback bypass runs first so a local service is reachable
// even when the caller fanned every request into this proxy, then the tunnel
// allow-list, then a catch-all that leaves through "direct". With no tunnel
// domains the old single rule is emitted unchanged, so an existing client that
// tunnels everything keeps working.
func routingRules(tunnelDomains []string) []map[string]any {
	domains := normalizeTunnelDomains(tunnelDomains)
	if len(domains) == 0 {
		return []map[string]any{
			{"type": "field", "network": "tcp,udp", "outboundTag": outboundTunnel},
		}
	}
	// xray's "domain:" prefix matches the apex and every subdomain, so callers
	// may pass either foo.com or *.foo.com; normalizeTunnelDomains strips the
	// glob and the prefix is added here.
	patterns := make([]string, 0, len(domains))
	for _, d := range domains {
		patterns = append(patterns, "domain:"+d)
	}
	return []map[string]any{
		{"type": "field", "ip": localBypassCIDRs, "outboundTag": outboundDirect},
		{"type": "field", "domain": patterns, "outboundTag": outboundTunnel},
		{"type": "field", "network": "tcp,udp", "outboundTag": outboundDirect},
	}
}

const (
	outboundTunnel = "vmess-ws"
	outboundDirect = "direct"
)

// normalizeTunnelDomains lowercases, strips a leading "*." glob and a leading
// "domain:" prefix, then de-duplicates while preserving order.
//
// The glob strip is load-bearing: xray's "domain:foo.com" already matches every
// subdomain, but "domain:*.foo.com" matches nothing — the same trap that made
// bare domains the correct spelling in the PAC generator.
func normalizeTunnelDomains(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		d := strings.ToLower(strings.TrimSpace(raw))
		d = strings.TrimPrefix(d, "domain:")
		d = strings.TrimPrefix(d, "*.")
		d = strings.TrimPrefix(d, ".")
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// portOf keeps the port numeric in JSON when it is a plain number, matching the
// xray configs this repo already writes.
func portOf(port string) any {
	var n int
	if _, err := fmt.Sscanf(port, "%d", &n); err == nil && fmt.Sprintf("%d", n) == port {
		return n
	}
	return port
}

func jequals(v, want string) bool {
	if len(v) != len(want) {
		return false
	}
	for i := 0; i < len(v); i++ {
		a, b := v[i], want[i]
		if 'A' <= a && a <= 'Z' {
			a += 'a' - 'A'
		}
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// xrayConfigPath is per client so several clients can coexist.
func xrayConfigPath(id string) string {
	dir := wsproxy.XrayDir()
	if _testConfigDir != "" {
		return filepath.Join(_testConfigDir, "ws-client-"+id+".json")
	}
	return filepath.Join(dir, "ws-client-"+id+".json")
}

// writeXrayConfig writes the rendered config, 0600 since it carries the UUID.
func writeXrayConfig(id string, data []byte) error {
	path := xrayConfigPath(id)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create xray dir: %w", err)
	}
	return os.WriteFile(path, data, 0600)
}

// ensureXray resolves the xray binary: the shared downloaded copy first, then
// one already on PATH, and only then a download. Preferring the cached copy keeps
// client and server on the same build; the PATH fallback means a machine that
// already installed xray (brew, apt) works offline.
func ensureXray() (string, error) {
	if path := filepath.Join(wsproxy.XrayDir(), xrayBinaryName); fileExists(path) {
		return path, nil
	}
	if path, err := exec.LookPath(xrayBinaryName); err == nil {
		return path, nil
	}
	return wsproxy.EnsureXrayBinary()
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
