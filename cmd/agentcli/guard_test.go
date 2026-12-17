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
