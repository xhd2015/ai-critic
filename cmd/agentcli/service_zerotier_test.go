package agentcli

import (
	"strings"
	"testing"
)

func TestZeroTierAccessError(t *testing.T) {
	if err := zeroTierAccessError("locked"); err == nil || !strings.Contains(err.Error(), "Services → ZeroTier") {
		t.Fatalf("locked access error = %v", err)
	}
	if err := zeroTierAccessError("ready"); err != nil {
		t.Fatalf("ready access error = %v", err)
	}
}

func TestIsZeroTierNetworkID(t *testing.T) {
	valid := "a581878f7da405a1"
	if !isZeroTierNetworkID(valid) {
		t.Fatalf("isZeroTierNetworkID(%q) = false", valid)
	}
	for _, bad := range []string{"", "a581878f7da405a", "A581878F7DA405A1", "zzzzzzzzzzzzzzzz", "a581878f7da405a1x"} {
		if isZeroTierNetworkID(bad) {
			t.Fatalf("isZeroTierNetworkID(%q) = true", bad)
		}
	}
}
