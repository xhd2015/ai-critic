package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// fakeProbe answers like the remote probe script would, for a fixed HEAD and
// dirty count.
type fakeProbe struct {
	head   string
	branch string
	dirty  int
	err    error
}

func (f fakeProbe) Output(ctx context.Context, script string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	lines := []string{"head=" + f.head, "branch=" + f.branch, "porcelain_begin"}
	for i := 0; i < f.dirty; i++ {
		lines = append(lines, " M file"+string(rune('a'+i)))
	}
	lines = append(lines, "porcelain_end")
	return strings.Join(lines, "\n"), nil
}

type fakeFetch struct {
	err   error
	calls int
}

func (f *fakeFetch) Fetch(ctx context.Context, remotePath, sha, dstDir string) error {
	f.calls++
	return f.err
}

// prepRepo creates a local checkout with two commits and returns (dir, base, head).
func prepRepo(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", ".")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	run("commit", "-q", "--allow-empty", "-m", "first")
	base := run("rev-parse", "HEAD")
	run("commit", "-q", "--allow-empty", "-m", "second")
	return dir, base, run("rev-parse", "HEAD")
}

func TestGitP2PFlagParsing(t *testing.T) {
	cases := [][]string{
		{"--local", "/a", "--remote", "/b", "status"},
		{"--local", "/a", "--remote", "/b", "status", "--json"},
		{"status", "--local", "/a", "--remote", "/b"}, // action first
		{"--remote=/b", "--local=/a", "status"},
	}
	for _, args := range cases {
		parsed, err := parseGitP2PArgs(args)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if parsed.Local != "/a" || parsed.Remote != "/b" {
			t.Fatalf("%v: parsed = %+v", args, parsed)
		}
	}
}

// TestExitCodeForState locks the contract scripts rely on.
func TestExitCodeForState(t *testing.T) {
	cases := map[gitp2p.State]int{
		gitp2p.StateIdentical: 0,
		gitp2p.StateAhead:     2,
		gitp2p.StateBehind:    2,
		gitp2p.StateDiverged:  3,
	}
	for state, want := range cases {
		code, ok := exitCodeForState(state)
		if !ok || code != want {
			t.Fatalf("%s: code=%d ok=%v want %d", state, code, ok, want)
		}
	}
}

func TestShortHead(t *testing.T) {
	if got := shortHead(gitp2p.Facts{Head: "0123456789abcdef"}); got != "012345678" {
		t.Fatalf("shortHead = %q", got)
	}
	if got := shortHead(gitp2p.Facts{Head: "abc"}); got != "abc" {
		t.Fatalf("shortHead = %q", got)
	}
}

func TestJSONShape(t *testing.T) {
	res := statusJSON{
		Local:      gitp2p.Snapshot{Head: "aaa", Dirty: 2},
		Remote:     gitp2p.Facts{Path: "/r", Head: "bbb", Branch: "master", Dirty: 1},
		State:      gitp2p.StateAhead,
		Ahead:      3,
		FilesEqual: false,
		Paths:      2,
		Conflict:   "",
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"local", "remote", "state", "ahead", "behind", "files_equal", "paths"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("json is missing %q: %s", key, b)
		}
	}
	if got["state"] != "ahead" {
		t.Fatalf("state = %v", got["state"])
	}
}

func TestIsExitErrorCarriesCode(t *testing.T) {
	err := (&ExitError{Code: 3})
	ee, ok := IsExitError(err)
	if !ok || ee.Code != 3 {
		t.Fatalf("IsExitError(%v) = %v %v", err, ee, ok)
	}
	if _, ok := IsExitError(errors.New("other")); ok {
		t.Fatal("plain error must not be an ExitError")
	}
}

func TestGitP2PSyncFlagParsing(t *testing.T) {
	cases := [][]string{
		{"sync", "--local", "/a", "--remote", "/b"},
		{"--local", "/a", "--remote", "/b", "sync", "--dry-run"},
		{"sync", "--local=/a", "--remote=/b", "--exclude", "artifacts/", "--exclude", "dist/", "--max-mb", "128", "--json"},
	}
	for _, args := range cases {
		parsed, err := parseGitP2PArgs(args)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if parsed.Action != "sync" || parsed.Local != "/a" || parsed.Remote != "/b" {
			t.Fatalf("%v: parsed = %+v", args, parsed)
		}
	}
	parsed, err := parseGitP2PArgs(cases[2])
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Excludes) != 2 || parsed.Excludes[0] != "artifacts/" || !parsed.JSON || parsed.MaxMB != 128 {
		t.Fatalf("parsed = %+v", parsed)
	}

	withDry := cases[1]
	parsed, err = parseGitP2PArgs(withDry)
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.DryRun {
		t.Fatalf("dry-run not parsed: %+v", parsed)
	}
}

func TestGitP2PRejectsUnknownAction(t *testing.T) {
	if _, err := parseGitP2PArgs([]string{"--local", "/a", "--remote", "/b", "push"}); err == nil {
		t.Fatal("expected an error for an unknown action")
	}
	if _, err := parseGitP2PArgs([]string{"--local", "/a", "--remote", "/b"}); err == nil {
		t.Fatal("expected an error when no action is given")
	}
}

func TestGitP2PForceFlagParsing(t *testing.T) {
	parsed, err := parseGitP2PArgs([]string{"sync", "--local", "/a", "--remote", "/b", "--force-match-local"})
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.Force {
		t.Fatalf("force not parsed: %+v", parsed)
	}
	if parsed.DryRun {
		t.Fatalf("dry-run should default to false: %+v", parsed)
	}
}

func TestStatusFilesLine(t *testing.T) {
	bothDirty := gitp2p.SyncResult{
		Local:  gitp2p.Snapshot{Dirty: 3},
		Action: "noop", Noop: true,
	}
	if got := filesLine(bothDirty, true); !strings.Contains(got, "identical") || !strings.Contains(got, "both dirty 3") {
		t.Fatalf("filesLine(same, dirty) = %q", got)
	}
	clean := gitp2p.SyncResult{}
	if got := filesLine(clean, true); got != "identical" {
		t.Fatalf("filesLine(same, clean) = %q", got)
	}
	differ := gitp2p.SyncResult{Paths: 4, Bytes: 2048}
	if got := filesLine(differ, false); !strings.Contains(got, "4 local change") || !strings.Contains(got, "KiB") {
		t.Fatalf("filesLine(differ) = %q", got)
	}
}

func TestHistoryLine(t *testing.T) {
	cases := []struct {
		res  gitp2p.SyncResult
		want string
	}{
		{gitp2p.SyncResult{State: gitp2p.StateIdentical}, "identical"},
		{gitp2p.SyncResult{State: gitp2p.StateAhead, Ahead: 2}, "local ahead 2"},
		{gitp2p.SyncResult{State: gitp2p.StateBehind, Behind: 3}, "remote ahead 3"},
		{gitp2p.SyncResult{State: gitp2p.StateDiverged, Ahead: 1, Behind: 2}, "diverged (local ahead 1, remote ahead 2)"},
	}
	for _, c := range cases {
		if got := historyLine(c.res); got != c.want {
			t.Fatalf("historyLine = %q, want %q", got, c.want)
		}
	}
}

func TestSummarise(t *testing.T) {
	if got := summarise([]string{"a", "b"}, 5); got != "a, b" {
		t.Fatalf("summarise short = %q", got)
	}
	got := summarise([]string{"a", "b", "c", "d", "e", "f", "g"}, 5)
	if !strings.Contains(got, "+2 more") {
		t.Fatalf("summarise long = %q", got)
	}
}
