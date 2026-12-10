package wsclient

import (
	"encoding/json"
	"strings"
	"testing"
)

// parseRouting unmarshals a rendered config and returns its routing rules plus
// the outbound tags, so a test can assert the split without pinning the whole
// document.
func parseRouting(t *testing.T, data []byte) ([]map[string]any, []string) {
	t.Helper()
	var cfg struct {
		Outbounds []struct {
			Tag      string `json:"tag"`
			Protocol string `json:"protocol"`
		} `json:"outbounds"`
		Routing struct {
			DomainStrategy string           `json:"domainStrategy"`
			Rules          []map[string]any `json:"rules"`
		} `json:"routing"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("config is not JSON: %v\n%s", err, data)
	}
	if cfg.Routing.DomainStrategy != "AsIs" {
		t.Errorf("domainStrategy = %q, want AsIs (tunnel must resolve the name)", cfg.Routing.DomainStrategy)
	}
	var tags []string
	for _, ob := range cfg.Outbounds {
		tags = append(tags, ob.Tag)
	}
	return cfg.Routing.Rules, tags
}

func vmessForTest() *VMessParams {
	return &VMessParams{
		Host: "ws.example.com", UUID: "uuid-1234", Path: "/ws", TLS: "tls",
		Network: "ws", Port: "443", SNI: "ws.example.com",
	}
}

// TestXrayConfigSplitsByDomain is the load-bearing test for PAC-free operation:
// allow-listed domains tunnel, everything else leaves through "direct".
func TestXrayConfigSplitsByDomain(t *testing.T) {
	data, err := xrayConfigFor(vmessForTest(), 10809, 10808,
		[]string{"git.garena.com", "scredit.io", "shopee.io"})
	if err != nil {
		t.Fatalf("xrayConfigFor: %v", err)
	}
	rules, tags := parseRouting(t, data)

	if len(rules) != 3 {
		t.Fatalf("rules = %d, want 3 (loopback bypass, domain tunnel, direct fallback):\n%s", len(rules), data)
	}
	// Rule 0: loopback must never be swallowed by a system-wide proxy.
	if tag := rules[0]["outboundTag"]; tag != "direct" {
		t.Errorf("rule 0 outboundTag = %v, want direct", tag)
	}
	if ips, ok := rules[0]["ip"].([]any); !ok || len(ips) != 2 {
		t.Errorf("rule 0 ip = %#v, want the loopback ranges", rules[0]["ip"])
	}
	// Rule 1: the allow-list, with xray's domain: prefix.
	if tag := rules[1]["outboundTag"]; tag != "vmess-ws" {
		t.Errorf("rule 1 outboundTag = %v, want vmess-ws", tag)
	}
	domains, ok := rules[1]["domain"].([]any)
	if !ok || len(domains) != 3 {
		t.Fatalf("rule 1 domain = %#v, want 3 entries", rules[1]["domain"])
	}
	for _, want := range []string{"domain:git.garena.com", "domain:scredit.io", "domain:shopee.io"} {
		if !containsAny(domains, want) {
			t.Errorf("rule 1 missing %q: %#v", want, domains)
		}
	}
	// Rule 2: catch-all egress.
	if tag := rules[2]["outboundTag"]; tag != "direct" {
		t.Errorf("rule 2 outboundTag = %v, want direct", tag)
	}

	if !containsStr(tags, "direct") || !containsStr(tags, "vmess-ws") {
		t.Fatalf("both outbounds must exist for the split to work: %v", tags)
	}
}

// TestXrayConfigNoDomainsKeepsLegacyRouting pins the backward-compatible path:
// an existing client that tunnels everything must not silently start bypassing.
func TestXrayConfigNoDomainsKeepsLegacyRouting(t *testing.T) {
	data, err := xrayConfigFor(vmessForTest(), 10809, 10808, nil)
	if err != nil {
		t.Fatalf("xrayConfigFor: %v", err)
	}
	rules, _ := parseRouting(t, data)
	if len(rules) != 1 {
		t.Fatalf("rules = %d, want exactly the legacy rule:\n%s", len(rules), data)
	}
	if tag := rules[0]["outboundTag"]; tag != "vmess-ws" {
		t.Errorf("legacy rule outboundTag = %v, want vmess-ws", tag)
	}
	if net, _ := rules[0]["network"].(string); net != "tcp,udp" {
		t.Errorf("legacy rule network = %v, want tcp,udp", rules[0]["network"])
	}
}

// TestNormalizeTunnelDomains covers the spelling traps: a glob or a domain:
// prefix must not survive into the rule, or the domain would never match.
func TestNormalizeTunnelDomains(t *testing.T) {
	got := normalizeTunnelDomains([]string{
		"  Git.Garena.COM ",
		"*.shopee.io",
		"domain:scredit.io",
		".leading.dot",
		"git.garena.com", // duplicate after normalization
		"",
	})
	want := []string{"git.garena.com", "shopee.io", "scredit.io", "leading.dot"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("normalize = %v, want %v", got, want)
	}
}

// TestXrayConfigNormalizesBeforeRouting proves the normalization reaches the
// generated rule, not just the helper.
func TestXrayConfigNormalizesBeforeRouting(t *testing.T) {
	data, err := xrayConfigFor(vmessForTest(), 10809, 10808, []string{"*.Shopee.IO"})
	if err != nil {
		t.Fatalf("xrayConfigFor: %v", err)
	}
	if strings.Contains(string(data), "*.") {
		t.Fatalf("glob leaked into the xray rule:\n%s", data)
	}
	rules, _ := parseRouting(t, data)
	domains, _ := rules[1]["domain"].([]any)
	if len(domains) != 1 || domains[0] != "domain:shopee.io" {
		t.Fatalf("domain rule = %#v, want [domain:shopee.io]", domains)
	}
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func containsAny(list []any, want string) bool {
	for _, v := range list {
		if s, ok := v.(string); ok && s == want {
			return true
		}
	}
	return false
}
