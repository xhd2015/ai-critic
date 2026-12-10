package wsproxy

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"strings"
	"testing"
)

// setLookup installs a fake resolver and restores the real one afterwards.
func setLookup(t *testing.T, m map[string][]string) {
	t.Helper()
	prev := lookuper
	SetLookuper(func(_ context.Context, host string) ([]string, error) {
		if ips, ok := m[host]; ok {
			return ips, nil
		}
		return nil, &lookupError{host: host}
	})
	t.Cleanup(func() { SetLookuper(prev) })
}

type lookupError struct{ host string }

func (e *lookupError) Error() string { return "no such host: " + e.host }

// setTestConfigDir points the package's config/xray paths at a temp dir so a
// test never touches the real ~/.ai-critic.
func setTestConfigDir(t *testing.T, dir string) {
	t.Helper()
	prev := _testConfigDir
	_testConfigDir = dir
	t.Cleanup(func() { _testConfigDir = prev })
}

func TestIPv4CIDRTruncatesToPrefix(t *testing.T) {
	cases := []struct{ ip, want string }{
		{"100.64.153.1", "100.64.153.0/24"},
		{"100.127.0.5", "100.127.0.0/24"},
		{"10.53.99.247", "10.53.99.0/24"},
		{"172.20.10.2", "172.20.10.0/24"},
	}
	for _, tc := range cases {
		ip := parseIP(t, tc.ip)
		if got := ipv4CIDR(ip, 24); got != tc.want {
			t.Errorf("ipv4CIDR(%s, 24) = %q, want %q", tc.ip, got, tc.want)
		}
	}
}

func parseIP(t *testing.T, s string) []byte {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("bad ip %q", s)
	}
	return ip
}

func TestDetectAllowCIDRsAllRecordsAndDedup(t *testing.T) {
	setLookup(t, map[string][]string{
		// Two addresses in one /24 → one CIDR.
		"git.garena.com": {"100.64.153.1", "100.64.153.0"},
		// Two addresses in different /24s → both must survive.
		"multi.example": {"100.64.9.1", "100.127.4.4"},
	})
	cidrs, notes, warnings := DetectAllowCIDRs(
		[]string{"git.garena.com", "multi.example"}, 24, 0)
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	want := []string{"100.64.153.0/24", "100.64.9.0/24", "100.127.4.0/24"}
	if strings.Join(cidrs, ",") != strings.Join(want, ",") {
		t.Fatalf("cidrs = %v, want %v", cidrs, want)
	}
	if len(notes) != 2 {
		t.Fatalf("notes = %v, want one line per host", notes)
	}
}

func TestDetectAllowCIDRsUnresolvedIsWarningNotError(t *testing.T) {
	setLookup(t, map[string][]string{"ok.example": {"100.64.1.1"}})
	cidrs, _, warnings := DetectAllowCIDRs(
		[]string{"ok.example", "missing.example"}, 24, 0)
	if len(cidrs) != 1 || cidrs[0] != "100.64.1.0/24" {
		t.Fatalf("cidrs = %v, want the resolvable one", cidrs)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "missing.example") {
		t.Fatalf("warnings = %v, want one naming missing.example", warnings)
	}
}

func TestResolveAllowCIDRsUnionAndPreset(t *testing.T) {
	inst := &Instance{
		AllowPrivate:  true,
		AllowCIDRs:    []string{"100.64.153.0/24"},
		ResolvedCIDRs: []string{"100.127.0.0/24"},
	}
	got := resolveAllowCIDRs(inst)
	// Preset must carry the CGNAT range this fleet's intranet lives in.
	if !contains(got, "100.64.0.0/10") {
		t.Fatalf("preset missing 100.64.0.0/10: %v", got)
	}
	if !contains(got, "198.18.0.0/15") {
		t.Fatalf("preset missing fake-ip range: %v", got)
	}
	if !contains(got, "100.64.153.0/24") || !contains(got, "100.127.0.0/24") {
		t.Fatalf("explicit/resolved CIDRs missing: %v", got)
	}
}

func TestResolveAllowCIDRsEmptyMeansNoRules(t *testing.T) {
	if got := resolveAllowCIDRs(&Instance{}); len(got) != 0 {
		t.Fatalf("default instance must not allow anything, got %v", got)
	}
}

func TestValidateAllowCIDRsRejectsMalformed(t *testing.T) {
	if err := ValidateAllowCIDRs([]string{"300.0.0.0/8"}); err == nil {
		t.Fatal("300.0.0.0/8 must fail")
	}
	if err := ValidateAllowCIDRs([]string{"100.64.0.0/10"}); err != nil {
		t.Fatalf("valid CIDR rejected: %v", err)
	}
}

// TestGenerateXrayConfigInjectsAllowRules is the load-bearing test: it proves
// the generated freedom outbound carries finalRules allow entries, which is
// what lifts xray's default private-target block.
func TestGenerateXrayConfigInjectsAllowRules(t *testing.T) {
	dir := t.TempDir()
	setTestConfigDir(t, dir)

	inst := &Instance{
		ID:          "ws-test",
		Name:        "ws-test",
		BackendType: BackendSelf,
		Subdomain:   "ws-test",
		WSPath:      "/ws",
		UUID:        "11111111-2222-3333-4444-555555555555",
		AllowCIDRs:  []string{"100.64.153.0/24", "100.127.0.0/24"},
	}
	rt := &instanceRuntime{inst: inst, port: 33176}
	if err := generateXrayConfigFor(rt); err != nil {
		t.Fatalf("generate: %v", err)
	}

	raw, err := os.ReadFile(xrayConfigPathFor(inst.ID))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var cfg struct {
		Outbounds []struct {
			Tag      string         `json:"tag"`
			Protocol string         `json:"protocol"`
			Settings map[string]any `json:"settings"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	var direct map[string]any
	for _, ob := range cfg.Outbounds {
		if ob.Tag == "direct" {
			direct = ob.Settings
		}
	}
	if direct == nil {
		t.Fatalf("no direct outbound:\n%s", raw)
	}
	rules, ok := direct["finalRules"].([]any)
	if !ok || len(rules) != 1 {
		t.Fatalf("finalRules missing or wrong shape: %#v", direct["finalRules"])
	}
	rule, _ := rules[0].(map[string]any)
	if rule["action"] != "allow" || rule["network"] != "tcp" {
		t.Fatalf("unexpected rule: %#v", rule)
	}
	ips, _ := rule["ip"].([]any)
	if len(ips) != 2 {
		t.Fatalf("ip list = %#v, want 2 entries", rule["ip"])
	}
}

// TestGenerateXrayConfigNoAllowKeepsDefault proves the security default is
// untouched: without an allow list there is no finalRules key at all, so xray
// keeps blocking private targets.
func TestGenerateXrayConfigNoAllowKeepsDefault(t *testing.T) {
	dir := t.TempDir()
	setTestConfigDir(t, dir)

	inst := &Instance{
		ID: "ws-plain", Name: "ws-plain", BackendType: BackendSelf,
		Subdomain: "ws-plain", WSPath: "/ws",
		UUID: "11111111-2222-3333-4444-555555555555",
	}
	rt := &instanceRuntime{inst: inst, port: 33177}
	if err := generateXrayConfigFor(rt); err != nil {
		t.Fatalf("generate: %v", err)
	}
	raw, _ := os.ReadFile(xrayConfigPathFor(inst.ID))
	if strings.Contains(string(raw), "finalRules") {
		t.Fatalf("default instance must not emit finalRules:\n%s", raw)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
