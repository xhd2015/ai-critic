package wsproxy

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
)

// DefaultCIDRPrefix is the prefix length --detect-cidr-from-host truncates a
// resolved address to. /24 keeps a detected host inside its own subnet while
// still absorbing the sibling addresses a service may round-robin onto.
const DefaultCIDRPrefix = 24

// lookuper resolves a hostname to IP literals. Tests swap it; production uses
// net.DefaultResolver so the answer comes from the server's own DNS (the only
// DNS that knows the intranet records).
var lookuper = func(ctx context.Context, host string) ([]string, error) {
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return nil, err
	}
	return addrs, nil
}

// privateAllowCIDRs is the --allow-private preset. It deliberately carries the
// ranges this fleet actually uses rather than only RFC1918:
//
//   - 100.64.0.0/10 is RFC 6598 carrier-grade NAT, and the corp intranet
//     (git.garena.com, jira.shopee.io, ...) lives there — plain RFC1918 would
//     match none of it.
//   - 198.18.0.0/15 is the fake-IP range a local sing-box/Clash TUN hands out,
//     which some clients report as the target.
var privateAllowCIDRs = []string{
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
	"198.18.0.0/15",
}

// resolveAllowCIDRs merges the three CIDR sources for an instance into the
// final, de-duplicated list written into the xray config. Explicit entries win
// placement (listed first) but never remove the preset; both are unions.
func resolveAllowCIDRs(inst *Instance) []string {
	var out []string
	if inst.AllowPrivate {
		out = append(out, privateAllowCIDRs...)
	}
	out = append(out, inst.AllowCIDRs...)
	out = append(out, inst.ResolvedCIDRs...)
	return normalizeCIDRs(out)
}

// normalizeCIDRs validates, canonicalizes and de-duplicates a CIDR list,
// keeping the first-seen order. Invalid entries are dropped by the caller's
// validator before this runs; here they are simply skipped.
func normalizeCIDRs(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		_, ipnet, err := net.ParseCIDR(raw)
		if err != nil {
			continue
		}
		s := ipnet.String()
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// ValidateAllowCIDRs rejects malformed entries so a typo fails the start
// instead of silently widening or narrowing the allow list.
func ValidateAllowCIDRs(cidrs []string) error {
	for _, raw := range cidrs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(raw); err != nil {
			return fmt.Errorf("invalid CIDR %q", raw)
		}
	}
	return nil
}

// DetectAllowCIDRs resolves every host with the server's resolver and returns
// the CIDRs (address truncated to prefix) plus one line of human-readable
// detail per host. Unresolvable hosts are reported in warnings, not errors: a
// start with partial CIDRs is more useful than a hard failure.
func DetectAllowCIDRs(hosts []string, prefix int, timeout time.Duration) (cidrs []string, notes []string, warnings []string) {
	if prefix <= 0 || prefix > 32 {
		prefix = DefaultCIDRPrefix
	}
	var all []string
	for _, raw := range hosts {
		host := strings.TrimSpace(raw)
		if host == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		addrs, err := lookuper(ctx, host)
		cancel()
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: resolve failed: %v; skipped", host, err))
			continue
		}
		var ipv4 []string
		var hostCIDRs []string
		seenIP := map[string]bool{}
		for _, a := range addrs {
			ip := net.ParseIP(a)
			// IPv4 only: the allow list is about the intranet IPv4 space, and
			// a v6 answer would need its own prefix handling.
			if ip == nil || ip.To4() == nil {
				continue
			}
			ip4 := ip.To4().String()
			if seenIP[ip4] {
				continue
			}
			seenIP[ip4] = true
			ipv4 = append(ipv4, ip4)
			hostCIDRs = append(hostCIDRs, ipv4CIDR(ip.To4(), prefix))
		}
		if len(ipv4) == 0 {
			warnings = append(warnings, fmt.Sprintf("%s: no IPv4 address; skipped", host))
			continue
		}
		all = append(all, hostCIDRs...)
		notes = append(notes, fmt.Sprintf("%-22s → %s → allow %s",
			host, strings.Join(ipv4, ", "), strings.Join(normalizeCIDRs(hostCIDRs), ", ")))
	}
	return normalizeCIDRs(all), notes, warnings
}

// ipv4CIDR truncates an IPv4 address to prefix bits, e.g. (100.64.153.1, 24)
// → "100.64.153.0/24".
func ipv4CIDR(ip net.IP, prefix int) string {
	ip4 := ip.To4()
	if ip4 == nil {
		return ""
	}
	mask := net.CIDRMask(prefix, 32)
	return (&net.IPNet{IP: ip4.Mask(mask), Mask: mask}).String()
}

// SetLookuper overrides host resolution; tests use it to stay offline.
func SetLookuper(fn func(ctx context.Context, host string) ([]string, error)) {
	lookuper = fn
}

// allowDetectTimeout bounds one hostname lookup. The intranet resolver answers
// in milliseconds; a blackholed DNS server must not stall the whole start.
const allowDetectTimeout = 5 * time.Second

// applyDetectedCIDRs resolves inst.DetectCIDRHosts and writes the result into
// inst.ResolvedCIDRs, persisting the instance when anything changed. Warnings
// (unresolvable hosts) go to logFn and never fail the start: a partially
// covered allow list is more useful than no proxy at all.
func applyDetectedCIDRs(inst *Instance, logFn func(string)) error {
	hosts := normalizeHostList(inst.DetectCIDRHosts)
	if len(hosts) == 0 {
		if len(inst.ResolvedCIDRs) > 0 {
			inst.ResolvedCIDRs = nil
			return saveInstanceChange(inst)
		}
		return nil
	}
	cidrs, notes, warnings := DetectAllowCIDRs(hosts, DefaultCIDRPrefix, allowDetectTimeout)
	for _, note := range notes {
		if logFn != nil {
			logFn(note)
		}
	}
	for _, w := range warnings {
		if logFn != nil {
			logFn("warning: " + w)
		}
	}
	if len(warnings) > 0 && len(cidrs) > 0 {
		if logFn != nil {
			logFn(fmt.Sprintf("warning: %d host(s) unresolved; %d CIDR(s) applied", len(warnings), len(cidrs)))
		}
	}
	if equalStrings(inst.ResolvedCIDRs, cidrs) {
		return nil
	}
	inst.ResolvedCIDRs = cidrs
	return saveInstanceChange(inst)
}

// saveInstanceChange persists a single instance back into the shared store.
func saveInstanceChange(inst *Instance) error {
	instances, err := LoadInstances()
	if err != nil {
		return err
	}
	_, idx := FindInstance(instances, inst.ID)
	if idx < 0 {
		return fmt.Errorf("instance %q not found", inst.ID)
	}
	instances[idx] = *inst
	return SaveInstances(instances)
}

func normalizeHostList(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		h := strings.TrimSpace(raw)
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sortedCIDRs returns a copy sorted for stable output.
func sortedCIDRs(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
