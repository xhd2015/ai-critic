package agentcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/client"
	lessflags "github.com/xhd2015/less-flags"
)

// neverResolve fails the test if a command resolves a server, which is what help
// and argument errors must not do.
func neverResolve(t *testing.T) func() (*client.Client, error) {
	return func() (*client.Client, error) {
		t.Fatal("this path must not resolve a server")
		return nil, nil
	}
}

// TestRunInfoHelp: the group lists every command, and the group help names them.
func TestRunInfoHelp(t *testing.T) {
	out := captureStdout(t, func() {
		if err := runInfo(neverResolve(t), nil); err != nil {
			t.Fatalf("info with no args: %v", err)
		}
	})
	for _, want := range []string{"tools", "os", "repos", "worktrees", "all", "--json", "--save"} {
		if !strings.Contains(out, want) {
			t.Fatalf("group help is missing %q:\n%s", want, out)
		}
	}
	out = captureStdout(t, func() {
		if err := runInfo(neverResolve(t), []string{"-h"}); err != nil {
			t.Fatalf("info -h: %v", err)
		}
	})
	if !strings.Contains(out, "remote-agent info all") {
		t.Fatalf("info -h:\n%s", out)
	}
}

// TestRunInfoRejectsUnknownCommand: a typo names the alternatives, and the old
// `tools` group is simply unknown.
func TestRunInfoRejectsUnknownCommand(t *testing.T) {
	err := runInfo(func() (*client.Client, error) { return nil, nil }, []string{"inventory"})
	if err == nil || !strings.Contains(err.Error(), "tools, os, repos, worktrees or all") {
		t.Fatalf("err = %v", err)
	}
}

// TestSubcommandHelp: every command documents its flags and the exit contract.
func TestSubcommandHelp(t *testing.T) {
	cases := map[string]func(func() (*client.Client, error), []string) error{
		"tools":     runInfoTools,
		"os":        runInfoOS,
		"repos":     runInfoRepos,
		"worktrees": runInfoWorktrees,
		"all":       runInfoAll,
	}
	for name, run := range cases {
		out := captureStdout(t, func() {
			if err := run(neverResolve(t), []string{"-h"}); err != nil {
				t.Fatalf("%s -h: %v", name, err)
			}
		})
		if !strings.Contains(out, "--save") {
			t.Fatalf("%s help is missing --save:\n%s", name, out)
		}
		if !strings.Contains(out, "Usage: remote-agent info "+name) {
			t.Fatalf("%s help has the wrong usage line:\n%s", name, out)
		}
	}
}

// TestInfoRejectsBadArgs: positional arguments and bad values fail before a
// server is resolved.
func TestInfoRejectsBadArgs(t *testing.T) {
	resolve := neverResolve(t)
	if err := runInfoTools(resolve, []string{"extra"}); err == nil {
		t.Fatal("a positional argument was accepted")
	}
	if err := runInfoAll(resolve, []string{"extra"}); err == nil {
		t.Fatal("a positional argument was accepted")
	}
	if err := runInfoOS(resolve, []string{"--interval", "soon"}); err == nil {
		t.Fatal("a bad --interval was accepted")
	}
	if err := runInfoOS(resolve, []string{"--interval", "-2s"}); err == nil {
		t.Fatal("a negative --interval was accepted")
	}
}

// TestInfoIntervalSemantics: no flag asks the server for its default window,
// while --interval 0 asks for no sampling at all.
func TestInfoIntervalSemantics(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"", -1},
		{"0", 0},
		{"250ms", 250},
		{"1.5s", 1500},
	} {
		got, err := infoIntervalMS(c.in)
		if err != nil {
			t.Fatalf("--interval %q: %v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("--interval %q = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestInfoSaveFlagIsVarargs: --save alone means "the default location", a path
// after it is taken, and two paths are refused. less-flags' Varargs provides
// this; the command only has to interpret the result.
func TestInfoSaveFlagIsVarargs(t *testing.T) {
	present, paths, err := parseSaveFlag([]string{"--json", "--save"})
	if err != nil {
		t.Fatal(err)
	}
	if !present {
		t.Fatal("--save was not recorded")
	}
	if len(paths) != 0 {
		t.Fatalf("bare --save gave %v", paths)
	}

	if _, paths, err = parseSaveFlag([]string{"--save", "/tmp/x.json"}); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "/tmp/x.json" {
		t.Fatalf("--save path = %v", paths)
	}

	// No flag at all: nothing recorded, so nothing is saved.
	present, _, err = parseSaveFlag([]string{"--json"})
	if err != nil {
		t.Fatal(err)
	}
	if present {
		t.Fatal("--save was recorded although it was absent")
	}

	// Two paths reach infoSavePath, which refuses them.
	if _, err := infoSavePath([]string{"/a", "/b"}, "info.json", "http://10.0.0.1:23712"); err == nil {
		t.Fatal("two paths were accepted")
	}
}

// parseSaveFlag parses the flag set the info commands use, and reports whether
// --save appeared and which paths it collected.
func parseSaveFlag(args []string) (present bool, paths []string, err error) {
	var jsonOut bool
	var save *[]string
	if _, err := lessflags.
		Bool("--json", &jsonOut).
		Varargs("--save", &save).
		Parse(args); err != nil {
		return false, nil, err
	}
	if save == nil {
		return false, nil, nil
	}
	return true, infoSavePaths(save), nil
}

// TestInfoSavePath: the default location is per server, under the data dir.
func TestInfoSavePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	activeAliasName = ""
	t.Cleanup(func() { activeAliasName = "" })

	path, err := infoSavePath(nil, "info.json", "http://10.91.230.199:23712")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".ai-critic", "servers", "10.91.230.199_23712", "info.json")
	if path != want {
		t.Fatalf("path = %s, want %s", path, want)
	}

	// An alias names the directory instead of the address.
	activeAliasName = "work.dev"
	if path, err = infoSavePath(nil, "info.json", "http://10.91.230.199:23712"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, filepath.Join("servers", "work.dev")) {
		t.Fatalf("alias path = %s", path)
	}
	activeAliasName = ""

	// An explicit path wins, and a leading ~ is expanded.
	if path, err = infoSavePath([]string{"/tmp/x.json"}, "info.json", "http://h:1"); err != nil {
		t.Fatal(err)
	}
	if path != "/tmp/x.json" {
		t.Fatalf("explicit path = %s", path)
	}
	if path, err = infoSavePath([]string{"~/y.json"}, "info.json", "http://h:1"); err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(home, "y.json") {
		t.Fatalf("tilde path = %s", path)
	}
}

// TestInfoServerID: a URL becomes one path component, an alias is kept as is.
func TestInfoServerID(t *testing.T) {
	cases := map[string]string{
		"http://10.91.230.199:23712": "10.91.230.199_23712",
		"https://example.com":        "example.com",
		"10.91.230.199:23712":        "10.91.230.199_23712",
		"work.dev":                   "work.dev",
	}
	for in, want := range cases {
		if got := sanitizeServerID(in); got != want {
			t.Fatalf("sanitizeServerID(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestInfoDocument: both envelopes are understood, and a bare done frame is
// printed as it is.
func TestInfoDocument(t *testing.T) {
	if got := infoDocument(map[string]any{"document": map[string]any{"kind": "info"}}); got.(map[string]any)["kind"] != "info" {
		t.Fatalf("document = %+v", got)
	}
	if got := infoDocument(map[string]any{"response": map[string]any{"kind": "repos.list"}}); got.(map[string]any)["kind"] != "repos.list" {
		t.Fatalf("response = %+v", got)
	}
	if got := infoDocument(map[string]any{"note": "x"}); got.(map[string]any)["note"] != "x" {
		t.Fatalf("fallback = %+v", got)
	}
}

// TestWriteFileAtomic: a save either writes the whole document or nothing.
func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "info.json")
	if err := writeFileAtomic(path, []byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "{}\n" {
		t.Fatalf("file = %q, err = %v", data, err)
	}
	// A directory in place of the file is an error, not a partial write.
	if err := writeFileAtomic(dir, []byte("{}")); err == nil {
		t.Fatal("writing over a directory succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".info-") {
			t.Fatalf("a temporary file was left behind: %s", entry.Name())
		}
	}
}

// TestPrintInfoLine: server-rendered lines print as-is; anything else keeps the
// usual indent so it does not look like a section label.
func TestPrintInfoLine(t *testing.T) {
	out := captureStdout(t, func() {
		_ = printInfoLine(client.StreamEvent{Message: "cpu      x86_64", Verbatim: true})
		_ = printInfoLine(client.StreamEvent{Message: "note"})
	})
	if out != "cpu      x86_64\n  note\n" {
		t.Fatalf("out = %q", out)
	}
}

// TestPrintJSONValue: --json prints one document and nothing else.
func TestPrintJSONValue(t *testing.T) {
	out := captureStdout(t, func() {
		if err := printJSONValue(map[string]any{"schema": 1, "kind": "info"}); err != nil {
			t.Fatal(err)
		}
	})
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if doc["kind"] != "info" {
		t.Fatalf("doc = %+v", doc)
	}
}
