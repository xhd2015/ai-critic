package agentcli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/client"
)

// TestRunToolsHelp: the group lists both subcommands, and each has its own help.
func TestRunToolsHelp(t *testing.T) {
	neverResolve := func() (*client.Client, error) {
		t.Fatal("help must not resolve a server")
		return nil, nil
	}
	out := captureStdout(t, func() {
		if err := runTools(neverResolve, nil); err != nil {
			t.Fatalf("tools with no args: %v", err)
		}
	})
	for _, want := range []string{"collect", "os-info", "--json"} {
		if !strings.Contains(out, want) {
			t.Fatalf("group help is missing %q:\n%s", want, out)
		}
	}
	out = captureStdout(t, func() {
		if err := runTools(neverResolve, []string{"-h"}); err != nil {
			t.Fatalf("tools -h: %v", err)
		}
	})
	if !strings.Contains(out, "tools os-info") {
		t.Fatalf("tools -h:\n%s", out)
	}
}

// TestRunToolsRejectsUnknownCommand: a typo names the alternatives.
func TestRunToolsRejectsUnknownCommand(t *testing.T) {
	err := runTools(func() (*client.Client, error) { return nil, nil }, []string{"inventory"})
	if err == nil || !strings.Contains(err.Error(), "collect or os-info") {
		t.Fatalf("err = %v", err)
	}
}

// TestToolsCollectHelp: -h documents the flags and the exit contract.
func TestToolsCollectHelp(t *testing.T) {
	out := captureStdout(t, func() {
		_ = runToolsCollect(func() (*client.Client, error) {
			t.Fatal("help must not resolve a server")
			return nil, nil
		}, []string{"-h"})
	})
	for _, want := range []string{"--all-users", "--user", "--json", "Exit status"} {
		if !strings.Contains(out, want) {
			t.Fatalf("collect help is missing %q:\n%s", want, out)
		}
	}
}

// TestToolsRejectsBadFlags: a bad flag fails before anything is resolved.
func TestToolsRejectsBadFlags(t *testing.T) {
	neverResolve := func() (*client.Client, error) {
		t.Fatal("bad flags must not resolve a server")
		return nil, nil
	}
	if err := runToolsCollect(neverResolve, []string{"extra"}); err == nil {
		t.Fatal("a positional argument was accepted")
	}
	if err := runToolsOSInfo(neverResolve, []string{"extra"}); err == nil {
		t.Fatal("a positional argument was accepted")
	}
	err := runToolsOSInfo(neverResolve, []string{"--interval", "soon"})
	if err == nil || !strings.Contains(err.Error(), "--interval") {
		t.Fatalf("err = %v", err)
	}
	if err := runToolsOSInfo(neverResolve, []string{"--interval", "-2s"}); err == nil {
		t.Fatal("a negative interval was accepted")
	}
}

// TestOSInfoIntervalDefaults: not passing --interval asks the server for its
// default window, while --interval 0 asks for no sampling at all. The difference
// is the -1 in the body.
func TestOSInfoIntervalDefaults(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"", -1}, // no flag: the server's default window
		{"0", 0}, // explicit: static sections only
		{"250ms", 250},
		{"1.5s", 1500},
	} {
		got, err := osInfoIntervalMS(c.in)
		if err != nil {
			t.Fatalf("--interval %q: %v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("--interval %q: interval_ms = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestPrintToolLine: server-rendered lines print as-is, anything else keeps the
// usual indent so it does not look like a section label.
func TestPrintToolLine(t *testing.T) {
	out := captureStdout(t, func() {
		_ = printToolLine(client.StreamEvent{Message: "cpu      x86_64", Verbatim: true})
		_ = printToolLine(client.StreamEvent{Message: "note"})
	})
	if out != "cpu      x86_64\n  note\n" {
		t.Fatalf("out = %q", out)
	}
}

// TestPrintToolDocument: --json prints the document and nothing else, so a pipe
// into jq works.
func TestPrintToolDocument(t *testing.T) {
	out := captureStdout(t, func() {
		_ = printToolDocument(map[string]any{
			"type":     "done",
			"document": map[string]any{"schema": 1, "kind": "os.info"},
		})
	})
	if strings.Contains(out, `"type"`) {
		t.Fatalf("the done envelope leaked into the JSON:\n%s", out)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if doc["kind"] != "os.info" {
		t.Fatalf("doc = %+v", doc)
	}
	// Without a document the frame itself is printed rather than nothing.
	fallback := captureStdout(t, func() {
		_ = printToolDocument(map[string]any{"type": "done", "note": "x"})
	})
	if !strings.Contains(fallback, `"note"`) {
		t.Fatalf("fallback = %q", fallback)
	}
}

// TestToolStreamSpecShapes: --json keeps the stream but prints only the
// document; the text mode prints each line.
func TestToolStreamSpecShapes(t *testing.T) {
	textSpec := toolStreamSpec{path: "/p", body: map[string]any{"all_users": true}, action: "tools collect"}.spec()
	if textSpec.Method != http.MethodPost || textSpec.Path != "/p" {
		t.Fatalf("spec = %+v", textSpec)
	}
	if textSpec.Printer.Log == nil {
		t.Fatal("the text mode must print log frames")
	}
	if textSpec.After != nil {
		t.Fatal("the text mode must not reprint a document")
	}
	jsonSpec := toolStreamSpec{path: "/p", json: true}.spec()
	if jsonSpec.Printer.Log != nil || jsonSpec.Print != 0 {
		t.Fatalf("--json must suppress the streamed lines: %+v", jsonSpec)
	}
	if jsonSpec.After == nil {
		t.Fatal("--json must print the document")
	}
}

// TestToolsReposGroup: the repos group lists its commands, and a typo names them.
func TestToolsReposGroup(t *testing.T) {
	out := captureStdout(t, func() {
		if err := runToolsRepos(func() (*client.Client, error) {
			t.Fatal("help must not resolve a server")
			return nil, nil
		}, nil); err != nil {
			t.Fatalf("repos with no args: %v", err)
		}
	})
	for _, want := range []string{"list", "list-worktrees", "--json"} {
		if !strings.Contains(out, want) {
			t.Fatalf("repos help is missing %q:\n%s", want, out)
		}
	}
	err := runToolsRepos(func() (*client.Client, error) { return nil, nil }, []string{"tree"})
	if err == nil || !strings.Contains(err.Error(), "list or list-worktrees") {
		t.Fatalf("err = %v", err)
	}
}

// TestToolsReposSubcommandHelpAndFlags: -h works at each level, and a positional
// argument is refused before anything is resolved.
func TestToolsReposSubcommandHelpAndFlags(t *testing.T) {
	neverResolve := func() (*client.Client, error) {
		t.Fatal("help and bad args must not resolve a server")
		return nil, nil
	}
	for _, cmd := range []string{"list", "list-worktrees"} {
		out := captureStdout(t, func() {
			var err error
			if cmd == "list" {
				err = runToolsReposList(neverResolve, []string{"-h"})
			} else {
				err = runToolsReposWorktrees(neverResolve, []string{"-h"})
			}
			if err != nil {
				t.Fatalf("%s -h: %v", cmd, err)
			}
		})
		if !strings.Contains(out, "--json") {
			t.Fatalf("%s help is missing --json:\n%s", cmd, out)
		}
	}
	if err := runToolsReposList(neverResolve, []string{"extra"}); err == nil {
		t.Fatal("a positional argument was accepted")
	}
	if err := runToolsReposWorktrees(neverResolve, []string{"extra"}); err == nil {
		t.Fatal("a positional argument was accepted")
	}
}

// TestPrintToolDocumentReadsResponse: the gitp2p endpoints call the document
// "response", the tools endpoints call it "document"; --json prints either.
func TestPrintToolDocumentReadsResponse(t *testing.T) {
	out := captureStdout(t, func() {
		_ = printToolDocument(map[string]any{
			"type":     "done",
			"response": map[string]any{"schema": 1, "kind": "repos.list"},
		})
	})
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if doc["kind"] != "repos.list" {
		t.Fatalf("doc = %+v", doc)
	}
	if strings.Contains(out, `"type"`) {
		t.Fatalf("the envelope leaked:\n%s", out)
	}
}
