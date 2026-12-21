package jump

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

func TestConfigNormalizeAndPersist(t *testing.T) {
	cfg := Config{
		OverlayIP:  "10.200.241.196/24",
		Resolver:   "10.53.2.3",
		ServerName: "DNS.ZT-JUMP.INTERNAL.",
		Zones:      []string{"Shopee.io", "shopee.io.", "garena.com"},
		AutoStart:  true,
	}
	out, err := normalizeConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if out.OverlayIP != "10.200.241.196" || out.Resolver != "10.53.2.3:53" || out.ServerName != "dns.zt-jump.internal" {
		t.Fatalf("normalized = %#v", out)
	}
	if strings.Join(out.Zones, ",") != "shopee.io,garena.com" {
		t.Fatalf("zones = %#v", out.Zones)
	}
	if _, err := normalizeConfig(Config{Zones: []string{"*.example.com"}}); err == nil {
		t.Fatal("wildcard zone must be rejected")
	}
	if _, err := normalizeConfig(Config{Zones: nil}); err == nil {
		t.Fatal("empty zones must be rejected")
	}

	m := NewManager(t.TempDir())
	if _, err := m.UpdateConfig(out); err != nil {
		t.Fatal(err)
	}
	got, err := NewManager(m.DataDir()).Config()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Zones, ",") != "shopee.io,garena.com" || got.Resolver != "10.53.2.3:53" {
		t.Fatalf("persisted config = %#v", got)
	}
}

func TestCertificatesAndProfileModes(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.OverlayIP = "10.200.241.196/24"
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ensureCertificates(dir, normalized.ServerName)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.CAPEM) == 0 || bundle.TLSConfig == nil {
		t.Fatal("missing bundle material")
	}
	if info, err := os.Stat(filepath.Join(certDir(dir), "zt-ca.key")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("CA key permission = %v err=%v", info, err)
	}

	all, err := BuildProfile(dir, normalized, ProfileAllInOne)
	if err != nil {
		t.Fatal(err)
	}
	allStr := string(all)
	for _, want := range []string{
		"com.apple.security.root",
		"com.apple.dnsSettings.managed",
		"<string>TLS</string>",
		"<key>ServerAddresses</key><array><string>10.200.241.196</string></array>",
		"<string>dns.zt-jump.internal</string>",
		"<string>garena.com</string>",
		base64.StdEncoding.EncodeToString(bundle.CAPEM),
	} {
		if !strings.Contains(allStr, want) {
			t.Fatalf("all-in-one profile missing %q", want)
		}
	}
	if strings.Contains(allStr, "10.200.241.196/24") {
		t.Fatal("profile leaked CIDR prefix")
	}
	caOnly, err := BuildProfile(dir, normalized, ProfileCAOnly)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(caOnly), "com.apple.security.root") || strings.Contains(string(caOnly), "com.apple.dnsSettings.managed") {
		t.Fatal("CA-only profile has wrong payloads")
	}
	dotOnly, err := BuildProfile(dir, normalized, ProfileDoTOnly)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(dotOnly), "com.apple.security.root") || !strings.Contains(string(dotOnly), "com.apple.dnsSettings.managed") {
		t.Fatal("DoT-only profile has wrong payloads")
	}
	all2, err := BuildProfile(dir, normalized, ProfileAllInOne)
	if err != nil {
		t.Fatal(err)
	}
	if string(all) != string(all2) {
		t.Fatal("profile output must be deterministic for stable UUIDs")
	}
}

// fakeResolver starts a UDP DNS server answering A queries from records.
func fakeResolver(t *testing.T, records map[string]string) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{
		PacketConn: pc,
		Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(r)
			m.RecursionAvailable = true
			if len(r.Question) > 0 {
				name := strings.ToLower(strings.TrimSuffix(r.Question[0].Name, "."))
				if ipStr, ok := records[name]; ok && r.Question[0].Qtype == dns.TypeA {
					if ip := net.ParseIP(ipStr); ip != nil {
						m.Answer = append(m.Answer, &dns.A{
							Hdr: dns.RR_Header{Name: r.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 30},
							A:   ip.To4(),
						})
					}
				}
			}
			_ = w.WriteMsg(m)
		}),
	}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	return pc.LocalAddr().String()
}

func TestStartDoTAndSNIProxy(t *testing.T) {
	resolver := fakeResolver(t, map[string]string{
		"allowed.test":  "127.0.0.1",
		"upstream.test": "127.0.0.1",
		"other.test":    "203.0.113.10",
	})

	// Upstream HTTPS server; the SNI proxy just splices bytes to it.
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("upstream-ok"))
	}))
	defer upstream.Close()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "https://"))

	dir := t.TempDir()
	m := NewManager(dir)
	cfg := DefaultConfig()
	cfg.OverlayIP = "127.0.0.1"
	cfg.Resolver = resolver
	cfg.Zones = []string{"allowed.test", "upstream.test"}
	cfg.AutoStart = false
	if _, err := m.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	m.dotListenAddrFn = func(string) string { return "127.0.0.1:0" }
	m.sniListenAddrFn = func(string) string { return "127.0.0.1:0" }
	m.sniUpstreamPort = portStr
	if err := m.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(func() { _ = m.Stop() })

	st := m.Status(context.Background())
	if !st.Running || st.DoTAddr == "" || st.SNIAddr == "" {
		t.Fatalf("status = %#v", st)
	}

	// TLS client trusts the Jump CA and verifies ServerName.
	caData, _, err := m.RootCertificate()
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, caData, 0600); err != nil {
		t.Fatal(err)
	}

	// DoT: allowed zone returns overlay IP; AAAA is NODATA; other zone forwards.
	if ip, err := runDoTProbe(context.Background(), st.DoTAddr, cfg.ServerName, caFile, "allowed.test"); err != nil || ip != "127.0.0.1" {
		t.Fatalf("DoT allowed query = %q err=%v", ip, err)
	}
	if ip, err := runDoTProbe(context.Background(), st.DoTAddr, cfg.ServerName, caFile, "other.test"); err != nil || ip != "203.0.113.10" {
		t.Fatalf("DoT forwarded query = %q err=%v", ip, err)
	}
	pool, err := loadCertPool(caFile)
	if err != nil {
		t.Fatal(err)
	}
	dc := &dns.Client{Net: "tcp-tls", Timeout: 4 * time.Second, TLSConfig: &tls.Config{ServerName: cfg.ServerName, RootCAs: pool, MinVersion: tls.VersionTLS12}}
	q := new(dns.Msg)
	q.SetQuestion("allowed.test.", dns.TypeAAAA)
	reply, _, err := dc.Exchange(q, st.DoTAddr)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Answer) != 0 {
		t.Fatalf("AAAA answer = %v, want NODATA", reply.Answer)
	}

	// SNI proxy: push a TLS ClientHello with an allowed SNI, then speak HTTPS
	// through the spliced tunnel and observe the upstream response.
	conn, err := tls.Dial("tcp", st.SNIAddr, &tls.Config{ServerName: "upstream.test", InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("dial through SNI proxy: %v", err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: upstream.test\r\nConnection: close\r\n\r\n"))
	buf := make([]byte, 512)
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := conn.Read(buf)
	if err != nil && n == 0 {
		t.Fatalf("read through SNI proxy: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "upstream-ok") {
		t.Fatalf("upstream response = %q", string(buf[:n]))
	}
	time.Sleep(20 * time.Millisecond)
	_, counters := m.activity.Snapshot()
	if counters.SniConns == 0 || counters.DotQueries == 0 {
		t.Fatalf("counters = %#v", counters)
	}
}

func TestJumpCheckAndProfileAPI(t *testing.T) {
	resolver := fakeResolver(t, map[string]string{"allowed.test": "127.0.0.1", "example.com": "93.184.216.34"})
	m := NewManager(t.TempDir())
	cfg := DefaultConfig()
	cfg.OverlayIP = "127.0.0.1"
	cfg.Resolver = resolver
	cfg.Zones = []string{"allowed.test"}
	cfg.AutoStart = false
	if _, err := m.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	m.dotListenAddrFn = func(string) string { return "127.0.0.1:0" }
	m.sniListenAddrFn = func(string) string { return "127.0.0.1:0" }
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop() })

	mux := http.NewServeMux()
	RegisterAPIWithManager(mux, m)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/zerotier/jump/profile.mobileconfig", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/x-apple-aspen-config" {
		t.Fatalf("profile response = %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	if !strings.Contains(w.Body.String(), "com.apple.dnsSettings.managed") {
		t.Fatal("profile missing DoT payload")
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/zerotier/jump/ca.crt", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "BEGIN CERTIFICATE") {
		t.Fatalf("ca response = %d body=%q", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/zerotier/jump/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status response = %d", w.Code)
	}

	check := m.Check(context.Background())
	if !check.OK {
		t.Fatalf("check failed: %#v", check)
	}
}
