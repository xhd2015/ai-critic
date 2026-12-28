package agentcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoClientInjectedCommands enforces the rule in AGENTS.md: the CLI does not
// run ad-hoc commands over /api/exec to gather data or to apply changes. Only the
// interactive exec command (and the tmp-credential wrapper) may.
//
// When this fails, the fix is a server endpoint with a single responsibility —
// not another name in allowedExecFiles.
func TestNoClientInjectedCommands(t *testing.T) {
	allowedExecFiles := map[string]bool{
		"exec.go": true, // the `exec` / `bash` commands themselves
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if allowedExecFiles[name] {
			continue
		}
		body, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatal(err)
		}
		source := string(body)
		if strings.Contains(source, "cli.Exec(") || strings.Contains(source, "client.ExecRequest{") {
			t.Fatalf("%s runs a command on the server over /api/exec.\n"+
				"Per AGENTS.md, logic that reads or changes the server belongs in a dedicated\n"+
				"server endpoint (JSON, or SSE for steps), with structured input only —\n"+
				"no command strings. See server/pod, server/install, server/projectinfo.", name)
		}
	}
}

// TestNoCommandBuildsItsOwnHTTPClient enforces the transport rule in
// docs/arch/opaque-transport-layer.md: server API requests go through
// client.Client, so the tunnel's dial seam carries every command. A command
// that builds its own HTTP or WebSocket client bypasses the tunnel and reaches
// the alias's server instead of the peer.
//
// The allowlist is for local, non-server channels only; the fix for a new hit
// is a client method (NewRequest / WSDialer / WSURL), not another entry.
func TestNoCommandBuildsItsOwnHTTPClient(t *testing.T) {
	allowed := map[string]string{
		"service_sys_tunnel.go": "tunnel owner/peer registration protocol (the tunnel itself)",
		"tunnel_forward.go":     "peer side forwarding a dial to its local forward target",
		"gitp2p_peer.go":        "in-process http.Handler invocation, not a network client",
		"reachability.go":       "local-agent probe of this machine's local server",
		"wsproxy_doctor.go":     "client-side network diagnostics, not ai-critic API calls",
	}
	patterns := []string{
		"http.Client{",
		"http.DefaultClient",
		"http.Get(",
		"http.Post(",
		"http.NewRequest(",
		"websocket.Dial(",
		"websocket.DefaultDialer",
		"websocket.Dialer{",
		"net.Dial(",
		"net.DialTimeout(",
		"net.Dialer{",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if _, ok := allowed[name]; ok {
			continue
		}
		body, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatal(err)
		}
		source := string(body)
		for _, pattern := range patterns {
			if strings.Contains(source, pattern) {
				t.Fatalf("%s builds its own HTTP/WebSocket client (%q).\n"+
					"Send server API requests through client.Client (NewRequest / WSDialer / WSURL)\n"+
					"so the tunnel dial seam carries them; do not extend the allowlist.", name, pattern)
			}
		}
	}
}
