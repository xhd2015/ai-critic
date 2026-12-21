package jump

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const helloBufSize = 64 << 10

type sniServer struct {
	listenAddr   string
	zones        []string
	exact        map[string]bool
	resolver     string
	upstreamPort string
	dialTimeout  time.Duration
	cacheTTL     time.Duration
	activity     *activityLog
	cache        *sniCache

	ln     net.Listener
	mu     sync.Mutex
	closed bool
}

type sniCache struct {
	mu      sync.Mutex
	entries map[string]sniCacheEntry
}

type sniCacheEntry struct {
	ip    string
	until time.Time
}

func newSniCache() *sniCache { return &sniCache{entries: map[string]sniCacheEntry{}} }

func (c *sniCache) get(host string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[host]
	if !ok || now.After(e.until) {
		delete(c.entries, host)
		return "", false
	}
	return e.ip, true
}

func (c *sniCache) put(host, ip string, now time.Time, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[host] = sniCacheEntry{ip: ip, until: now.Add(ttl)}
}

func startSNIServer(addr string, zones []string, exact map[string]bool, resolver, upstreamPort string, activity *activityLog) (*sniServer, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &sniServer{
		listenAddr:   ln.Addr().String(),
		zones:        append([]string(nil), zones...),
		exact:        exact,
		resolver:     resolver,
		upstreamPort: upstreamPort,
		dialTimeout:  8 * time.Second,
		cacheTTL:     60 * time.Second,
		activity:     activity,
		cache:        newSniCache(),
		ln:           ln,
	}
	go s.acceptLoop()
	return s, nil
}

func (s *sniServer) Addr() string { return s.listenAddr }

func (s *sniServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				continue
			}
			return
		}
		go s.handle(conn)
	}
}

func (s *sniServer) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	if s.ln != nil {
		_ = s.ln.Close()
	}
}

func (s *sniServer) handle(client net.Conn) {
	start := time.Now()
	defer client.Close()
	activity := s.activity
	if activity != nil {
		activity.IncSni()
	}
	remote := remoteHost(client.RemoteAddr())
	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(client, helloBufSize)
	sni, hello, err := readClientHello(br)
	if err != nil {
		if activity != nil {
			activity.Add(ActivityEntry{Kind: "sni", Client: remote, Detail: "rejected: " + err.Error(), OK: false})
		}
		return
	}
	_ = client.SetReadDeadline(time.Time{})
	sni = strings.ToLower(strings.TrimSuffix(sni, "."))
	if sni == "" || (!inZones(sni, s.zones) && !s.exact[sni]) {
		if activity != nil {
			activity.IncRejected()
			activity.Add(ActivityEntry{Kind: "sni", Client: remote, Host: sni, Detail: "rejected: host not in zones", OK: false})
		}
		return
	}
	ip, err := s.resolve(client, sni)
	if err != nil {
		if activity != nil {
			activity.Add(ActivityEntry{Kind: "sni", Client: remote, Host: sni, Detail: "resolve failed", OK: false, Error: err.Error()})
		}
		return
	}
	upstream := net.JoinHostPort(ip, s.upstreamPort)
	up, err := net.DialTimeout("tcp", upstream, s.dialTimeout)
	if err != nil {
		if activity != nil {
			activity.Add(ActivityEntry{Kind: "sni", Client: remote, Host: sni, Detail: "dial failed", OK: false, Error: err.Error()})
		}
		return
	}
	defer up.Close()
	if _, err := up.Write(hello); err != nil {
		return
	}
	if _, err := br.Discard(len(hello)); err != nil {
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(up, br) }()
	go func() { defer wg.Done(); _, _ = io.Copy(client, up) }()
	wg.Wait()
	if activity != nil {
		activity.Add(ActivityEntry{Kind: "sni", Client: remote, Host: sni, Detail: "upstream " + upstream + " · " + time.Since(start).Round(time.Millisecond).String(), OK: true})
	}
}

func (s *sniServer) resolve(_ net.Conn, host string) (string, error) {
	if ip, ok := s.cache.get(host, time.Now()); ok {
		return ip, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	ip, err := lookupA(ctx, s.resolver, host)
	if err != nil {
		return "", err
	}
	s.cache.put(host, ip, time.Now(), s.cacheTTL)
	return ip, nil
}

func lookupA(ctx context.Context, server, host string) (string, error) {
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(host), dns.TypeA)
	m.RecursionDesired = true
	client := &dns.Client{Net: "udp", Timeout: 4 * time.Second}
	resp, _, err := client.ExchangeContext(ctx, m, server)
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
	return "", errors.New("no A record")
}

// readClientHello returns the SNI and the raw bytes peeked so far without
// consuming them from br.
func readClientHello(br *bufio.Reader) (string, []byte, error) {
	hdr, err := br.Peek(5)
	if err != nil {
		return "", nil, err
	}
	if hdr[0] != 0x16 {
		return "", nil, errors.New("not a TLS handshake record")
	}
	recLen := int(hdr[3])<<8 | int(hdr[4])
	if recLen <= 0 || recLen > 16384 {
		return "", nil, errors.New("bad record length")
	}
	buf, err := br.Peek(5 + recLen)
	if err != nil {
		return "", nil, err
	}
	hs := buf[5:]
	if len(hs) < 4 || hs[0] != 0x01 {
		return "", nil, errors.New("not a client hello")
	}
	p := 4 + 2 + 32
	if p+1 > len(hs) {
		return "", buf, nil
	}
	p += 1 + int(hs[p])
	if p+2 > len(hs) {
		return "", buf, nil
	}
	p += 2 + (int(hs[p])<<8 | int(hs[p+1]))
	if p+1 > len(hs) {
		return "", buf, nil
	}
	p += 1 + int(hs[p])
	if p+2 > len(hs) {
		return "", buf, nil
	}
	extEnd := p + 2 + (int(hs[p])<<8 | int(hs[p+1]))
	p += 2
	if extEnd > len(hs) {
		extEnd = len(hs)
	}
	for p+4 <= extEnd {
		et := int(hs[p])<<8 | int(hs[p+1])
		el := int(hs[p+2])<<8 | int(hs[p+3])
		p += 4
		if p+el > extEnd {
			break
		}
		if et == 0 && el >= 5 {
			d := hs[p : p+el]
			nl := int(d[3])<<8 | int(d[4])
			if 5+nl <= len(d) {
				return strings.ToLower(string(d[5 : 5+nl])), buf, nil
			}
		}
		p += el
	}
	return "", buf, nil
}
