package tunnelauth

import (
	"strings"
	"testing"
	"time"
)

func TestFingerprintRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	f, err := New(now, strings.NewReader(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	if f.Date != "20261219" {
		t.Fatalf("date = %q", f.Date)
	}
	if len(f.Hash) != 64 {
		t.Fatalf("hash length = %d", len(f.Hash))
	}
	enc, err := Encode(f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(enc)
	if err != nil {
		t.Fatal(err)
	}
	if got != f {
		t.Fatalf("decoded = %+v, want %+v", got, f)
	}
	if enc == f.Plain() {
		t.Fatal("encoded fingerprint must not equal plaintext")
	}
}

func TestValidateRejects(t *testing.T) {
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	mk := func(date string) string {
		f := Fingerprint{Date: date, Hash: strings.Repeat("ab", 32)}
		enc, err := Encode(f)
		if err != nil {
			t.Fatal(err)
		}
		return enc
	}
	cases := []struct {
		name string
		val  string
	}{
		{"empty", ""},
		{"garbage", "not-base64-%%%"},
		{"plaintext", "20261219_" + strings.Repeat("ab", 32)},
		{"yesterday", mk("20261218")},
		{"tomorrow", mk("20261220")},
		{"short hash", Obfuscate("20261219_" + strings.Repeat("ab", 31))},
		{"uppercase hash", Obfuscate("20261219_" + strings.Repeat("AB", 32))},
		{"bad date format", Obfuscate("2026-12-19_" + strings.Repeat("ab", 32))},
	}
	for _, tc := range cases {
		if err := Validate(tc.val, now); err == nil {
			t.Errorf("%s: expected rejection", tc.name)
		}
	}
	if err := Validate(mk("20261219"), now); err != nil {
		t.Errorf("today should validate: %v", err)
	}
	// Same UTC instant viewed from UTC+8 the next calendar day still matches
	// because both sides derive the date in UTC.
	loc := time.FixedZone("UTC+8", 8*3600)
	if err := Validate(mk("20261219"), now.In(loc)); err != nil {
		t.Errorf("UTC date must be used regardless of local zone: %v", err)
	}
}

func TestNameAndTokenShape(t *testing.T) {
	for _, name := range []string{"work.dev", "a", "mac-mini_1", "x.y.z"} {
		if !ValidName(name) {
			t.Errorf("name %q should be valid", name)
		}
	}
	for _, name := range []string{"", "Work.dev", "-x", "a/b", strings.Repeat("a", 64)} {
		if ValidName(name) {
			t.Errorf("name %q should be invalid", name)
		}
	}
	if !ValidTokenShape("abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG") {
		t.Error("base64url token should be valid")
	}
	if ValidTokenShape("short") || ValidTokenShape("has space in it 1234567890") {
		t.Error("bad tokens should be invalid")
	}
}
