// Package tunnelauth holds the wire-level rules shared by the server and the
// remote-agent CLI for the Tunnel Service register gate:
//
//   - the client fingerprint header: a UTC date "YYYYMMDD" plus "_" plus a
//     random sha256 hex, obfuscated with one fixed transform before sending;
//   - the register URL path and query parameter names;
//   - the peer name and token shape rules.
//
// The fingerprint is a stateless shape/currency check, not a security
// boundary: every release embeds the same transform. The token in the signed
// URL is what authorizes a peer.
package tunnelauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

const (
	// HeaderName is the request header carrying the obfuscated fingerprint.
	HeaderName = "X-Ai-Critic-Client-Fingerprint"

	// RegisterPath is the auth-exempt WebSocket register endpoint on the
	// server that owns the Tunnel Service.
	RegisterPath = "/api/tunnel/register"

	// TokenQuery is the signed token query parameter.
	TokenQuery = "token"
	// NameQuery is the peer name query parameter, appended by the client.
	NameQuery = "name"

	// DateLayout is the UTC date prefix format.
	DateLayout = "20060102"
)

// obfuscationKey is the fixed XOR key shared by server and CLI. Obfuscation
// hides the value from casual inspection; it is not encryption.
var obfuscationKey = []byte{
	0x61, 0x69, 0x2d, 0x63, 0x72, 0x69, 0x74, 0x69,
	0x63, 0x2d, 0x74, 0x75, 0x6e, 0x6e, 0x65, 0x6c,
}

var (
	fingerprintRe = regexp.MustCompile(`^(\d{8})_([0-9a-f]{64})$`)
	nameRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	tokenRe       = regexp.MustCompile(`^[A-Za-z0-9_-]{20,128}$`)
)

// Fingerprint is the plaintext fingerprint value.
type Fingerprint struct {
	Date string
	Hash string
}

// Plain renders the un-obfuscated form YYYYMMDD_<64 hex>.
func (f Fingerprint) Plain() string {
	return f.Date + "_" + f.Hash
}

// New makes a fresh fingerprint for the UTC date of now, hashing random bytes
// drawn from r (nil means crypto/rand).
func New(now time.Time, r io.Reader) (Fingerprint, error) {
	if r == nil {
		r = rand.Reader
	}
	buf := make([]byte, 32)
	if _, err := io.ReadFull(r, buf); err != nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: random source: %w", err)
	}
	sum := sha256.Sum256(buf)
	return Fingerprint{
		Date: now.UTC().Format(DateLayout),
		Hash: hex.EncodeToString(sum[:]),
	}, nil
}

// Encode obfuscates a fingerprint for the header.
func Encode(f Fingerprint) (string, error) {
	plain := f.Plain()
	if !fingerprintRe.MatchString(plain) {
		return "", fmt.Errorf("fingerprint: invalid value shape")
	}
	return Obfuscate(plain), nil
}

// Obfuscate applies the fixed reversible transform.
func Obfuscate(plain string) string {
	raw := []byte(plain)
	for i := range raw {
		raw[i] ^= obfuscationKey[i%len(obfuscationKey)]
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Deobfuscate reverses Obfuscate.
func Deobfuscate(s string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return "", fmt.Errorf("fingerprint: not valid encoded value")
	}
	for i := range raw {
		raw[i] ^= obfuscationKey[i%len(obfuscationKey)]
	}
	return string(raw), nil
}

// Decode deobfuscates and parses a header value without checking the date.
func Decode(s string) (Fingerprint, error) {
	plain, err := Deobfuscate(s)
	if err != nil {
		return Fingerprint{}, err
	}
	m := fingerprintRe.FindStringSubmatch(plain)
	if m == nil {
		return Fingerprint{}, fmt.Errorf("fingerprint: malformed value")
	}
	return Fingerprint{Date: m[1], Hash: m[2]}, nil
}

// Validate checks shape and that the embedded UTC date is today's UTC date.
// Every failure is intentionally indistinguishable to the caller (403).
func Validate(s string, now time.Time) error {
	f, err := Decode(s)
	if err != nil {
		return err
	}
	today := now.UTC().Format(DateLayout)
	if f.Date != today {
		return fmt.Errorf("fingerprint: stale or future UTC date")
	}
	return nil
}

// ValidName reports whether name is a legal peer name.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// ValidTokenShape reports whether token looks like a minted tunnel token.
func ValidTokenShape(token string) bool { return tokenRe.MatchString(token) }
