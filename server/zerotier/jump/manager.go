package jump

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	zerotier "github.com/xhd2015/ai-critic/server/zerotier"
)

type Status struct {
	Running      bool              `json:"running"`
	OverlayIP    string            `json:"overlayIp"`
	DoTAddr      string            `json:"dotAddr"`
	SNIAddr      string            `json:"sniAddr"`
	Resolver     string            `json:"resolver"`
	ServerName   string            `json:"serverName"`
	Zones        []string          `json:"zones"`
	AutoStart    bool              `json:"autoStart"`
	Certificates CertificateStatus `json:"certificates"`
	Activity     []ActivityEntry   `json:"activity"`
	Counters     ActivityCounters  `json:"counters"`
	StartedAt    string            `json:"startedAt,omitempty"`
	LastError    string            `json:"lastError,omitempty"`
}

type Manager struct {
	mu        sync.Mutex
	dir       string
	cfg       Config
	cfgLoaded bool

	running   bool
	startedAt time.Time
	lastError string
	overlayIP string
	dotAddr   string
	sniAddr   string
	dot       *dotServer
	sni       *sniServer
	certs     *certBundle
	activity  *activityLog

	// Test seams (production leaves these as the defaults).
	overlayIPFn     func(ctx context.Context) (string, error)
	dotListenAddrFn func(overlayIP string) string
	sniListenAddrFn func(overlayIP string) string
	sniUpstreamPort string
}

func NewManager(dir string) *Manager {
	m := &Manager{
		dir:             dir,
		activity:        newActivityLog(),
		sniUpstreamPort: "443",
	}
	m.overlayIPFn = defaultOverlayIP
	m.dotListenAddrFn = func(ip string) string { return net.JoinHostPort(ip, "853") }
	m.sniListenAddrFn = func(ip string) string { return net.JoinHostPort(ip, "443") }
	return m
}

func defaultOverlayIP(ctx context.Context) (string, error) {
	st, err := zerotier.DefaultManager().Status(ctx)
	if err != nil {
		return "", err
	}
	for _, nw := range st.Networks {
		if len(nw.Assignments) > 0 {
			ip := bareIP(nw.Assignments[0])
			if net.ParseIP(ip) != nil {
				return ip, nil
			}
		}
	}
	return "", errors.New("no ZeroTier overlay IP assigned; join a network first")
}

func (m *Manager) resolveOverlayIPLocked(ctx context.Context, cfg Config) (string, error) {
	if cfg.OverlayIP != "" {
		return cfg.OverlayIP, nil
	}
	ip, err := m.overlayIPFn(ctx)
	if err != nil {
		return "", err
	}
	ip = bareIP(strings.TrimSpace(ip))
	if net.ParseIP(ip) == nil {
		return "", fmt.Errorf("invalid overlay IP %q", ip)
	}
	return ip, nil
}

func (m *Manager) Start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		return nil
	}
	cfg, err := m.loadConfigLocked()
	if err != nil {
		m.lastError = err.Error()
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	ip, err := m.resolveOverlayIPLocked(ctx, cfg)
	cancel()
	if err != nil {
		m.lastError = err.Error()
		return err
	}
	bundle, err := ensureCertificates(m.dir, cfg.ServerName)
	if err != nil {
		m.lastError = err.Error()
		return err
	}

	dotHandler := &dotHandler{
		zones:     append([]string(nil), cfg.Zones...),
		overlayIP: ip,
		resolver:  cfg.Resolver,
		activity:  m.activity,
		timeout:   4 * time.Second,
		cache:     newDNSResponseCache(),
	}
	dotSrv, err := startDoTServer(m.dotListenAddrFn(ip), bundle.TLSConfig, dotHandler)
	if err != nil {
		m.lastError = "DoT listen " + m.dotListenAddrFn(ip) + ": " + err.Error()
		return fmt.Errorf("start DoT listener: %w", err)
	}
	sniSrv, err := startSNIServer(m.sniListenAddrFn(ip), cfg.Zones, map[string]bool{}, cfg.Resolver, m.sniUpstreamPort, m.activity)
	if err != nil {
		dotSrv.Close()
		m.lastError = "SNI listen " + m.sniListenAddrFn(ip) + ": " + err.Error()
		return fmt.Errorf("start SNI proxy: %w", err)
	}
	m.dot = dotSrv
	m.sni = sniSrv
	m.dotAddr = dotSrv.Addr()
	m.sniAddr = sniSrv.Addr()
	m.overlayIP = ip
	m.certs = bundle
	m.running = true
	m.startedAt = time.Now()
	m.lastError = ""
	return nil
}

func (m *Manager) Stop() error {
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return nil
	}
	dot, sni := m.dot, m.sni
	m.running = false
	m.dot = nil
	m.sni = nil
	m.dotAddr = ""
	m.sniAddr = ""
	m.mu.Unlock()

	if dot != nil {
		dot.Close()
	}
	if sni != nil {
		sni.Close()
	}
	return nil
}

func (m *Manager) Restart() error {
	if err := m.Stop(); err != nil {
		return err
	}
	return m.Start()
}

func (m *Manager) SetAutoStart(enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, err := m.loadConfigLocked()
	if err != nil {
		return err
	}
	cfg.AutoStart = enabled
	if err := normalizeAndSave(m, cfg); err != nil {
		return err
	}
	return nil
}

func normalizeAndSave(m *Manager, cfg Config) error {
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return err
	}
	return m.saveConfigLocked(normalized)
}

func (m *Manager) BootAutoStart() {
	m.mu.Lock()
	cfg, err := m.loadConfigLocked()
	enabled := err == nil && cfg.AutoStart
	m.mu.Unlock()
	if !enabled {
		return
	}
	if err := m.Start(); err != nil {
		fmt.Printf("[zerotier-jump] autostart failed: %v\n", err)
	}
}

func (m *Manager) Status(ctx context.Context) Status {
	m.mu.Lock()
	cfg, _ := m.loadConfigLocked()
	ip := m.overlayIP
	if ip == "" {
		ip = cfg.OverlayIP
	}
	if ip == "" && !m.running {
		// Best-effort display before the first start; this stays read-only.
		cctx, cancel := context.WithTimeout(ctx, time.Second)
		if found, err := m.overlayIPFn(cctx); err == nil {
			ip = bareIP(found)
		}
		cancel()
	}
	st := Status{
		Running:      m.running,
		OverlayIP:    ip,
		DoTAddr:      m.dotAddr,
		SNIAddr:      m.sniAddr,
		Resolver:     cfg.Resolver,
		ServerName:   cfg.ServerName,
		Zones:        append([]string(nil), cfg.Zones...),
		AutoStart:    cfg.AutoStart,
		Certificates: certificateStatus(m.dir),
		LastError:    m.lastError,
	}
	if m.running && !m.startedAt.IsZero() {
		st.StartedAt = m.startedAt.UTC().Format(time.RFC3339)
	}
	if !m.running && ip != "" {
		st.DoTAddr = m.dotListenAddrFn(ip)
		st.SNIAddr = m.sniListenAddrFn(ip)
	}
	st.Activity, st.Counters = m.activity.Snapshot()
	m.mu.Unlock()
	return st
}

func (m *Manager) Profile(mode ProfileMode) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, err := m.loadConfigLocked()
	if err != nil {
		return nil, "", err
	}
	ip := cfg.OverlayIP
	if ip == "" {
		ip = m.overlayIP
	}
	if ip == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ip, err = m.overlayIPFn(ctx)
		cancel()
		if err != nil {
			return nil, "", err
		}
	}
	cfg.OverlayIP = bareIP(ip)
	if _, err := ensureCertificates(m.dir, cfg.ServerName); err != nil {
		return nil, "", err
	}
	data, err := BuildProfile(m.dir, cfg, mode)
	if err != nil {
		return nil, "", err
	}
	filename := "zt-jump.mobileconfig"
	switch mode {
	case ProfileCAOnly:
		filename = "zt-jump-ca.mobileconfig"
	case ProfileDoTOnly:
		filename = "zt-jump-dot.mobileconfig"
	}
	return data, filename, nil
}

func (m *Manager) RootCertificate() ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, err := m.loadConfigLocked()
	if err != nil {
		return nil, "", err
	}
	if _, err := ensureCertificates(m.dir, cfg.ServerName); err != nil {
		return nil, "", err
	}
	caPath, _ := rootPaths(m.dir)
	data, err := os.ReadFile(caPath)
	if err != nil {
		return nil, "", err
	}
	return data, "zt-jump-ca.crt", nil
}

func (m *Manager) certFile() string {
	p, _ := rootPaths(m.dir)
	return p
}

type CheckItem struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

type CheckResult struct {
	OK     bool        `json:"ok"`
	Checks []CheckItem `json:"checks"`
}

func (m *Manager) Check(ctx context.Context) CheckResult {
	res := CheckResult{OK: true}
	add := func(name string, ok bool, detail string) {
		res.Checks = append(res.Checks, CheckItem{Name: name, OK: ok, Detail: detail})
		if !ok {
			res.OK = false
		}
	}
	cfg, err := m.Config()
	if err != nil {
		add("config", false, err.Error())
		return res
	}
	add("config", true, fmt.Sprintf("%d zones · resolver %s", len(cfg.Zones), cfg.Resolver))

	ip := cfg.OverlayIP
	if ip == "" {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		ip, err = m.overlayIPFn(cctx)
		cancel()
		if err != nil {
			ip = ""
		}
	}
	add("overlay_ip", ip != "", ip)

	certSt := certificateStatus(m.dir)
	add("certificates", certSt.RootPresent && certSt.LeafPresent, fmt.Sprintf("root %s · leaf %s", certSt.RootExpires, certSt.LeafExpires))

	st := m.Status(ctx)
	add("running", st.Running, st.LastError)
	if st.Running {
		addr := st.DoTAddr
		if addr != "" {
			_, err := runDoTProbe(ctx, addr, cfg.ServerName, m.certFile(), cfg.Zones[0])
			add("dot_probe", err == nil, errDetail(err, "DoT handshake + query OK"))
		}
		_, err := lookupA(ctx, cfg.Resolver, "example.com")
		add("resolver", err == nil, errDetail(err, "resolver answered A example.com"))
	}
	return res
}

func errDetail(err error, okMsg string) string {
	if err != nil {
		return err.Error()
	}
	return okMsg
}
