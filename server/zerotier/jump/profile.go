package jump

import (
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"strings"
)

type ProfileMode string

const (
	ProfileAllInOne ProfileMode = "all-in-one"
	ProfileCAOnly   ProfileMode = "ca"
	ProfileDoTOnly  ProfileMode = "dot"
)

func validProfileMode(mode ProfileMode) bool {
	switch mode {
	case ProfileAllInOne, ProfileCAOnly, ProfileDoTOnly:
		return true
	default:
		return false
	}
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

// deterministicUUID returns a stable RFC 4122 v5-shaped UUID for an identifier,
// so re-downloading a profile updates the same installed profile instead of
// creating duplicates on iOS.
func deterministicUUID(name string) string {
	const ns = "6ba7b810-9dad-11d1-80b4-00c04fd430c8" // DNS namespace
	h := sha1.New()
	h.Write([]byte(ns))
	h.Write([]byte(name))
	sum := h.Sum(nil)
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// BuildProfile renders a .mobileconfig for the requested mode. The CA
// certificate is read from dataDir; the caller must ensure certificates first.
func BuildProfile(dataDir string, cfg Config, mode ProfileMode) ([]byte, error) {
	if !validProfileMode(mode) {
		return nil, fmt.Errorf("unknown profile mode %q", mode)
	}
	cfg, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.OverlayIP == "" {
		return nil, fmt.Errorf("overlay IP is not known; join the ZeroTier network first")
	}
	_, caPEM, err := parseCA(dataDir)
	if err != nil {
		return nil, fmt.Errorf("root CA is not generated yet: %w", err)
	}

	var payloads []string
	if mode == ProfileAllInOne || mode == ProfileCAOnly {
		payloads = append(payloads, caPayloadXML(caPEM))
	}
	if mode == ProfileAllInOne || mode == ProfileDoTOnly {
		payloads = append(payloads, dotPayloadXML(cfg))
	}

	profileID := "xyz.xhd2015.ztjump.profile." + string(mode)
	display := "ZT Jump iPhone profile"
	switch mode {
	case ProfileCAOnly:
		display = "ZT Jump root CA"
	case ProfileDoTOnly:
		display = "ZT Jump DoT DNS (" + fmt.Sprintf("%d", len(cfg.Zones)) + " zones)"
	}
	body := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>PayloadContent</key>
  <array>
%s
  </array>
  <key>PayloadDisplayName</key><string>%s</string>
  <key>PayloadIdentifier</key><string>%s</string>
  <key>PayloadOrganization</key><string>ai-critic</string>
  <key>PayloadRemovalDisallowed</key><false/>
  <key>PayloadType</key><string>Configuration</string>
  <key>PayloadUUID</key><string>%s</string>
  <key>PayloadVersion</key><integer>1</integer>
</dict>
</plist>
`, strings.Join(payloads, "\n"), xmlEscape(display), xmlEscape(profileID), deterministicUUID(profileID))
	return []byte(body), nil
}

func caPayloadXML(caPEM []byte) string {
	payloadID := "xyz.xhd2015.ztjump.ca"
	return fmt.Sprintf(`    <dict>
      <key>PayloadCertificateFileName</key><string>zt-jump-ca.crt</string>
      <key>PayloadContent</key>
      <data>%s</data>
      <key>PayloadDescription</key><string>Root CA for the ZeroTier Jump DoT resolver.</string>
      <key>PayloadDisplayName</key><string>ZT Jump Root CA (ai-critic)</string>
      <key>PayloadIdentifier</key><string>%s</string>
      <key>PayloadType</key><string>com.apple.security.root</string>
      <key>PayloadUUID</key><string>%s</string>
      <key>PayloadVersion</key><integer>1</integer>
    </dict>`, base64.StdEncoding.EncodeToString(caPEM), payloadID, deterministicUUID(payloadID))
}

func dotPayloadXML(cfg Config) string {
	payloadID := "xyz.xhd2015.ztjump.dot"
	var zones strings.Builder
	for _, z := range cfg.Zones {
		zones.WriteString("          <string>")
		zones.WriteString(xmlEscape(z))
		zones.WriteString("</string>\n")
	}
	return fmt.Sprintf(`    <dict>
      <key>DNSSettings</key>
      <dict>
        <key>DNSProtocol</key><string>TLS</string>
        <key>ServerName</key><string>%s</string>
        <key>ServerAddresses</key><array><string>%s</string></array>
        <key>SupplementalMatchDomains</key>
        <array>
%s        </array>
      </dict>
      <key>PayloadDescription</key><string>Resolve the listed zones over DNS-over-TLS to the ZeroTier Jump host.</string>
      <key>PayloadDisplayName</key><string>ZT Jump DoT DNS</string>
      <key>PayloadIdentifier</key><string>%s</string>
      <key>PayloadType</key><string>com.apple.dnsSettings.managed</string>
      <key>PayloadUUID</key><string>%s</string>
      <key>PayloadVersion</key><integer>1</integer>
    </dict>`, xmlEscape(cfg.ServerName), xmlEscape(cfg.OverlayIP), zones.String(), payloadID, deterministicUUID(payloadID))
}
