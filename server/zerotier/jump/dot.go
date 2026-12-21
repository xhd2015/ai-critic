package jump

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const dnsCacheTTL = 5 * time.Minute

type dotHandler struct {
	zones     []string
	overlayIP string
	resolver  string
	activity  *activityLog
	timeout   time.Duration
	cache     *dnsResponseCache
}

type dnsCacheEntry struct {
	msg     *dns.Msg
	expires time.Time
}

type dnsResponseCache struct {
	mu      sync.Mutex
	entries map[string]dnsCacheEntry
}

func newDNSResponseCache() *dnsResponseCache {
	return &dnsResponseCache{entries: map[string]dnsCacheEntry{}}
}

func (c *dnsResponseCache) get(key string, now time.Time) *dns.Msg {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.After(e.expires) {
		delete(c.entries, key)
		return nil
	}
	return e.msg.Copy()
}

func (c *dnsResponseCache) put(key string, msg *dns.Msg, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = dnsCacheEntry{msg: msg.Copy(), expires: now.Add(dnsCacheTTL)}
}

func inZones(host string, zones []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, z := range zones {
		if host == z || strings.HasSuffix(host, "."+z) {
			return true
		}
	}
	return false
}

func remoteHost(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err == nil {
		return host
	}
	return addr.String()
}

func (h *dotHandler) ServeDNS(w dns.ResponseWriter, r *dns.Msg) {
	if r == nil || len(r.Question) == 0 {
		return
	}
	q := r.Question[0]
	name := strings.ToLower(strings.TrimSuffix(q.Name, "."))
	client := remoteHost(w.RemoteAddr())
	h.activity.IncDot()

	if inZones(name, h.zones) {
		switch q.Qtype {
		case dns.TypeA:
			ip := net.ParseIP(h.overlayIP)
			if ip == nil || ip.To4() == nil {
				h.respondError(w, r, "invalid overlay IP")
				return
			}
			resp := new(dns.Msg)
			resp.SetReply(r)
			resp.Authoritative = true
			resp.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   ip.To4(),
			}}
			h.activity.Add(ActivityEntry{Kind: "dns", Client: client, Host: name, Detail: "A → " + h.overlayIP, OK: true})
			_ = w.WriteMsg(resp)
			return
		case dns.TypeAAAA, dns.TypeHTTPS, dns.TypeSVCB:
			resp := new(dns.Msg)
			resp.SetReply(r)
			resp.Authoritative = true
			resp.Rcode = dns.RcodeSuccess
			h.activity.Add(ActivityEntry{Kind: "dns", Client: client, Host: name, Detail: dns.TypeToString[q.Qtype] + " → NODATA", OK: true})
			_ = w.WriteMsg(resp)
			return
		}
	}

	resp, err := h.forward(r)
	if err != nil {
		h.activity.Add(ActivityEntry{Kind: "dns", Client: client, Host: name, Detail: dns.TypeToString[q.Qtype] + " → forward failed", OK: false, Error: err.Error()})
		h.respondError(w, r, err.Error())
		return
	}
	h.activity.IncForwarded()
	h.activity.Add(ActivityEntry{Kind: "dns", Client: client, Host: name, Detail: dns.TypeToString[q.Qtype] + " → forwarded", OK: true})
	resp.Id = r.Id
	_ = w.WriteMsg(resp)
}

func (h *dotHandler) respondError(w dns.ResponseWriter, r *dns.Msg, _ string) {
	resp := new(dns.Msg)
	resp.SetRcode(r, dns.RcodeServerFailure)
	_ = w.WriteMsg(resp)
}

func (h *dotHandler) forward(r *dns.Msg) (*dns.Msg, error) {
	q := r.Question[0]
	key := fmt.Sprintf("%s|%d", strings.ToLower(q.Name), q.Qtype)
	now := time.Now()
	if cached := h.cache.get(key, now); cached != nil {
		return cached, nil
	}
	req := r.Copy()
	req.Id = dns.Id()
	timeout := h.timeout
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	client := &dns.Client{Net: "udp", Timeout: timeout}
	resp, _, err := client.Exchange(req, h.resolver)
	if err == nil && resp != nil && resp.Truncated {
		tcp := &dns.Client{Net: "tcp", Timeout: timeout}
		resp, _, err = tcp.Exchange(req, h.resolver)
	}
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("empty resolver response")
	}
	h.cache.put(key, resp, now)
	return resp.Copy(), nil
}

type dotServer struct {
	server   *dns.Server
	listener net.Listener
}

func startDoTServer(addr string, tlsConfig *tls.Config, handler dns.Handler) (*dotServer, error) {
	ln, err := tls.Listen("tcp", addr, tlsConfig)
	if err != nil {
		return nil, err
	}
	srv := &dns.Server{Listener: ln, Handler: handler}
	go func() {
		_ = srv.ActivateAndServe()
	}()
	return &dotServer{server: srv, listener: ln}, nil
}

func (s *dotServer) Addr() string {
	if s == nil || s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func (s *dotServer) Close() {
	if s == nil {
		return
	}
	if s.server != nil {
		_ = s.server.Shutdown()
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
}

// runDoTProbe performs a DNS-over-TLS query against addr and returns the first
// A answer. It is used by the diagnostics endpoint.
func runDoTProbe(ctx context.Context, addr, serverName, caFile, query string) (string, error) {
	pool, err := loadCertPool(caFile)
	if err != nil {
		return "", err
	}
	client := &dns.Client{
		Net:     "tcp-tls",
		Timeout: 4 * time.Second,
		TLSConfig: &tls.Config{
			ServerName: serverName,
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		},
	}
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(query), dns.TypeA)
	req := m.SetEdns0(1232, false)
	resp, _, err := client.ExchangeContext(ctx, req, addr)
	if err != nil {
		return "", err
	}
	if resp == nil {
		return "", fmt.Errorf("no DNS response")
	}
	if resp.Rcode != dns.RcodeSuccess {
		return "", fmt.Errorf("DNS rcode %s", dns.RcodeToString[resp.Rcode])
	}
	for _, ans := range resp.Answer {
		if a, ok := ans.(*dns.A); ok {
			return a.A.String(), nil
		}
	}
	return "", fmt.Errorf("no A answer")
}
