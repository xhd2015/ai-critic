package pod

import (
	"testing"
)

// TestVersionSeriesMatching: a spec names a series ("1.19", "24"); any release in
// it counts as installed, and the highest one is what gets resolved.
func TestVersionSeriesMatching(t *testing.T) {
	if !versionMatches("1.19.13", "1.19") || !versionMatches("24.22.3", "24") || !versionMatches("1.19.13", "1.19.13") {
		t.Fatal("a release in the series must match")
	}
	if versionMatches("1.25.0", "1.19") || versionMatches("22.0.0", "24") {
		t.Fatal("another series must not match")
	}
	got := highestVersion([]string{"1.19.5", "1.19.13", "1.19.2"})
	if got != "1.19.13" {
		t.Fatalf("highest = %q", got)
	}
	if got := highestVersion([]string{"24.9.0", "24.10.1", "24.22.3"}); got != "24.22.3" {
		t.Fatalf("highest = %q", got)
	}
}

// TestSplitToolchainDir: the directories a hand-built pod already has are what
// the observer and the installer agree on.
func TestSplitToolchainDir(t *testing.T) {
	cases := map[string][2]string{
		"go1.19":                  {"go", "1.19"},
		"go1.25":                  {"go", "1.25"},
		"node-v24.22.3-linux-x64": {"node", "24.22.3"},
		"weird":                   {"", ""},
	}
	for dir, want := range cases {
		tool, version := splitToolchainDir(dir)
		if tool != want[0] || version != want[1] {
			t.Errorf("%s → %q %q, want %q %q", dir, tool, version, want[0], want[1])
		}
	}
}

// TestToolchainDir: where a resolved release is installed, matching the layout
// on the pod: go1.19, node-v24.22.3-linux-x64.
func TestToolchainDir(t *testing.T) {
	if got := toolchainDir("/home/u", "go", "1.19.13"); got != "/home/u/toolchains/go1.19" {
		t.Fatalf("go dir = %q", got)
	}
	got := toolchainDir("/home/u", "node", "24.22.3")
	if got == "" || got[:len("/home/u/toolchains/node-v24.22.3-")] != "/home/u/toolchains/node-v24.22.3-" {
		t.Fatalf("node dir = %q", got)
	}
}

// TestValidateToolchainRequest: names, versions and package names are all
// bounded; nothing that looks like a path or a command gets through.
func TestValidateToolchainRequest(t *testing.T) {
	ok := ToolchainRequest{Apply: true, Users: []ToolchainUserReq{
		{Name: "modern-go", Toolchains: map[string]string{"go": "1.25", "node": "24"}, Packages: []string{"xgo", "bun"}},
	}}
	if err := ValidateToolchainRequest(ok); err != nil {
		t.Fatal(err)
	}
	bad := []ToolchainRequest{
		{},
		{Users: []ToolchainUserReq{{Name: "u", Toolchains: map[string]string{"java": "17"}}}},
		{Users: []ToolchainUserReq{{Name: "u", Toolchains: map[string]string{"go": "1.19; rm -rf /"}}}},
		{Users: []ToolchainUserReq{{Name: "u", Toolchains: map[string]string{"go": "../../etc"}}}},
		{Users: []ToolchainUserReq{{Name: "u", Packages: []string{"bash"}}}},
		{Users: []ToolchainUserReq{{Name: "bad name"}}},
	}
	for i, req := range bad {
		if err := ValidateToolchainRequest(req); err == nil {
			t.Fatalf("case %d must be refused: %+v", i, req)
		}
	}
}
