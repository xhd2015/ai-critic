package jump

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/xhd2015/ai-critic/server/config"
)

const (
	DefaultResolver   = "10.53.2.3:53"
	DefaultServerName = "dns.zt-jump.internal"
)

var defaultZones = []string{
	"scredit.io",
	"shopee.io",
	"insea.io",
	"garena.com",
	"google.com",
	"gmail.com",
	"gstatic.com",
	"googleusercontent.com",
	"youtube.com",
	"googleapis.com",
}

var labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type Config struct {
	OverlayIP  string   `json:"overlayIp,omitempty"`
	Resolver   string   `json:"resolver"`
	ServerName string   `json:"serverName"`
	Zones      []string `json:"zones"`
	AutoStart  bool     `json:"autoStart"`
}

func DefaultConfig() Config {
	return Config{
		Resolver:   DefaultResolver,
		ServerName: DefaultServerName,
		Zones:      append([]string(nil), defaultZones...),
		AutoStart:  true,
	}
}

func normalizeConfig(in Config) (Config, error) {
	out := in
	out.OverlayIP = bareIP(strings.TrimSpace(out.OverlayIP))
	if out.OverlayIP != "" && net.ParseIP(out.OverlayIP) == nil {
		return Config{}, fmt.Errorf("overlayIp must be an IPv4 address")
	}
	out.Resolver = strings.TrimSpace(out.Resolver)
	if out.Resolver == "" {
		out.Resolver = DefaultResolver
	}
	if !strings.Contains(out.Resolver, ":") {
		out.Resolver = net.JoinHostPort(out.Resolver, "53")
	}
	host, port, err := net.SplitHostPort(out.Resolver)
	if err != nil || host == "" || port == "" {
		return Config{}, fmt.Errorf("resolver must be host:port, got %q", out.Resolver)
	}
	if net.ParseIP(host) == nil {
		// Accept a hostname as resolver, but still require it non-empty. DNS
		// resolution of the resolver itself uses the OS resolver.
		if !validDomainName(host) {
			return Config{}, fmt.Errorf("invalid resolver host %q", host)
		}
	}
	if _, err := net.LookupPort("udp", port); err != nil {
		return Config{}, fmt.Errorf("invalid resolver port %q", port)
	}

	out.ServerName = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(out.ServerName), "."))
	if out.ServerName == "" {
		out.ServerName = DefaultServerName
	}
	if !validDomainName(out.ServerName) {
		return Config{}, fmt.Errorf("serverName must be a DNS name, got %q", out.ServerName)
	}

	seen := map[string]bool{}
	zones := make([]string, 0, len(out.Zones))
	for _, raw := range out.Zones {
		z := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
		if z == "" || seen[z] {
			continue
		}
		if strings.Contains(z, "*") {
			return Config{}, fmt.Errorf("zone must not contain a wildcard: %q", raw)
		}
		if !validDomainName(z) {
			return Config{}, fmt.Errorf("invalid zone %q", raw)
		}
		seen[z] = true
		zones = append(zones, z)
	}
	if len(zones) == 0 {
		return Config{}, fmt.Errorf("at least one zone is required")
	}
	out.Zones = zones
	return out, nil
}

func validDomainName(name string) bool {
	name = strings.TrimSuffix(strings.TrimSpace(name), ".")
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, label := range labels {
		if !labelRE.MatchString(strings.ToLower(label)) {
			return false
		}
	}
	return true
}

func bareIP(s string) string {
	if i := strings.Index(s, "/"); i >= 0 {
		return s[:i]
	}
	return s
}

func (m *Manager) configPath() string {
	return filepath.Join(m.dir, "config.json")
}

func (m *Manager) loadConfigLocked() (Config, error) {
	if m.cfgLoaded {
		return m.cfg, nil
	}
	cfg := DefaultConfig()
	data, err := os.ReadFile(m.configPath())
	if err != nil && !os.IsNotExist(err) {
		return Config{}, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return Config{}, fmt.Errorf("parse jump config: %w", err)
		}
	}
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return Config{}, err
	}
	m.cfg = normalized
	m.cfgLoaded = true
	return m.cfg, nil
}

func (m *Manager) saveConfigLocked(cfg Config) error {
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(m.configPath(), data, 0600); err != nil {
		return err
	}
	m.cfg = cfg
	m.cfgLoaded = true
	return nil
}

// DataDir returns this manager's data directory (config, certs, profiles).
func (m *Manager) DataDir() string { return m.dir }

// Config returns the normalized configuration.
func (m *Manager) Config() (Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadConfigLocked()
}

// UpdateConfig validates and persists a new configuration. If the service is
// running, callers should restart it (the API handler does this).
func (m *Manager) UpdateConfig(cfg Config) (Config, error) {
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return Config{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.saveConfigLocked(normalized); err != nil {
		return Config{}, err
	}
	return normalized, nil
}

func defaultDir() string {
	return filepath.Join(config.DataDir, "zerotier-jump")
}

var defaultManager = NewManager(defaultDir())

// DefaultManager is the process-wide Jump manager.
func DefaultManager() *Manager { return defaultManager }

// SetDefaultManagerForTest swaps the process-wide manager and returns restore.
func SetDefaultManagerForTest(m *Manager) func() {
	old := defaultManager
	defaultManager = m
	return func() { defaultManager = old }
}
