package agentcli

import (
	"strings"
	"testing"
)

// TestAliasCLIPrefixFromStore proves the skill surface writes the wrapper name
// of the alias an invocation arrived through (devpod-agent for --alias devpod),
// and nothing when remote-agent itself was called or the alias is unknown.
func TestAliasCLIPrefixFromStore(t *testing.T) {
	aliasTestEnv(t)
	if res := runAliasCLI(t, "alias", "add", "devpod", "--tunnel", "work.uat", "--no-install"); res.err != nil {
		t.Fatalf("alias add devpod: %v\nstderr: %s", res.err, res.stderr)
	}

	tests := map[string]string{
		"devpod":  "devpod-agent",
		"":        "",
		"missing": "",
	}
	for alias, want := range tests {
		if got := aliasCLIPrefix(alias); got != want {
			t.Errorf("aliasCLIPrefix(%q) = %q, want %q", alias, got, want)
		}
	}
}

// TestSkillShowUsesAliasPrefix runs the real dispatch: `--alias devpod skill
// --show gitp2p` must print the workflow with devpod-agent in its commands.
func TestSkillShowUsesAliasPrefix(t *testing.T) {
	aliasTestEnv(t)
	if res := runAliasCLI(t, "alias", "add", "devpod", "--tunnel", "work.uat", "--no-install"); res.err != nil {
		t.Fatalf("alias add devpod: %v\nstderr: %s", res.err, res.stderr)
	}

	res := runAliasCLI(t, "--alias", "devpod", "skill", "--show", "gitp2p")
	if res.err != nil {
		t.Fatalf("--alias devpod skill --show gitp2p: %v\nstderr: %s", res.err, res.stderr)
	}
	if !strings.Contains(res.stdout, "devpod-agent gitp2p mirror --user modern-go") {
		t.Fatalf("alias prefix not applied; got:\n%s", res.stdout)
	}
	if strings.Contains(res.stdout, "__CLI__") {
		t.Fatalf("placeholder left in the output:\n%s", res.stdout)
	}

	direct := runAliasCLI(t, "skill", "--show", "gitp2p")
	if direct.err != nil {
		t.Fatalf("skill --show gitp2p: %v\nstderr: %s", direct.err, direct.stderr)
	}
	if !strings.Contains(direct.stdout, "remote-agent gitp2p mirror --user modern-go") {
		t.Fatalf("default prefix should be remote-agent; got:\n%s", direct.stdout)
	}
}
