package tools

import (
	"strings"
	"testing"
)

// TestCommonToolNames: the common set is the two tiers — the whole categories
// plus the named few from the others, in catalog order.
func TestCommonToolNames(t *testing.T) {
	want := []string{
		"git", "curl", "ssh", "tar",
		"go", "node", "npm", "pnpm", "python3",
		"jq", "fzf", "rg", "vim",
		"kool",
		"lsof",
		"bun",
		"chromium", "playwright",
		"dig",
	}
	got := CommonToolNames()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("common tools =\n%v\nwant\n%v", got, want)
	}
}

// TestCommonWhitelistNamesExist: a whitelist entry that names no tool of its own
// category is a typo waiting to be discovered by a user, not a test.
func TestCommonWhitelistNamesExist(t *testing.T) {
	for category, names := range CommonWhitelist {
		for _, name := range names {
			found := false
			for _, tool := range requiredTools {
				if tool.name == name && tool.category == category {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("whitelist names %q, which is not a tool of %q", name, category)
			}
		}
	}
	// virtualization is whitelisted to nothing on purpose.
	if names, ok := CommonWhitelist[CategoryVirtualization]; !ok || len(names) != 0 {
		t.Fatalf("virtualization whitelist = %v (ok=%v), want an explicit empty list", names, ok)
	}
}

// TestIsCommonTool: the whitelist categories take only their names.
func TestIsCommonTool(t *testing.T) {
	for _, name := range []string{"git", "go", "lsof", "dig", "kool", "chromium", "playwright"} {
		if !IsCommonTool(name) {
			t.Errorf("%s must be common", name)
		}
	}
	for _, name := range []string{"docker", "podman", "cloudflared", "ngrok", "tailscale",
		"claude", "codex", "puppeteer", "playwriter", "nodex", ""} {
		if IsCommonTool(name) {
			t.Errorf("%s must not be common", name)
		}
	}
}
