package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
	"github.com/xhd2015/dot-pkgs/go-pkgs/pathfmt"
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

func TestPrintInitNamesTheCache(t *testing.T) {
	var buf bytes.Buffer
	printInit(&buf, &gitp2p.InitReport{
		RemoteState: gitp2p.StatePathMissing,
		Cache: gitp2p.CacheInfo{
			Origin: "github.com/xhd2015/demo", Cache: "/work/repos/demo", Created: true,
		},
		CloneBytes: 12 << 20,
		Worktree:   gitp2p.InitResult{Path: "/work/users/u/workspaces/demo", Branch: "master", Created: true},
	})
	out := buf.String()
	for _, want := range []string{"/work/repos/demo", "created", "12.0 MiB", "/work/users/u/workspaces/demo", "master"} {
		if !strings.Contains(out, want) {
			t.Fatalf("init output %q is missing %q", out, want)
		}
	}

	buf.Reset()
	printInit(&buf, &gitp2p.InitReport{
		Cache:    gitp2p.CacheInfo{Origin: "o", Cache: "/work/repos/demo", Reused: true, HasCommit: true},
		Worktree: gitp2p.InitResult{Path: "/t", Branch: "master", Detached: true, Created: true, Warning: "branch busy"},
	})
	out = buf.String()
	if !strings.Contains(out, "reused") || !strings.Contains(out, "0 B") {
		t.Fatalf("reused cache output = %q", out)
	}
	if !strings.Contains(out, "detached") {
		t.Fatalf("detached worktree not named: %q", out)
	}
}

// TestResolveLocalPathUsesToplevel: --local means the checkout, not the
// directory you happen to be in, and the notice says so.
func TestResolveLocalPathUsesToplevel(t *testing.T) {
	repo := initGitRepo(t)
	sub := filepath.Join(repo, "sub", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir(sub); err != nil {
		t.Fatal(err)
	}

	// Default: cwd -> toplevel, with a notice on stderr.
	args := gitP2PArgs{Local: ""}
	if err := resolveLocalPath(&args); err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(repo)
	if !samePath(args.Local, want) {
		t.Fatalf("local = %q, want the toplevel %q", args.Local, want)
	}
	if args.LocalWas == "" || samePath(args.LocalWas, args.Local) {
		t.Fatalf("LocalWas = %q, must record the directory we came from", args.LocalWas)
	}

	// Explicit subdirectory: same result.
	args = gitP2PArgs{Local: sub}
	if err := resolveLocalPath(&args); err != nil {
		t.Fatal(err)
	}
	if !samePath(args.Local, want) {
		t.Fatalf("explicit subdir resolved to %q, want %q", args.Local, want)
	}

	// Outside a checkout: an error, not a silent fallback.
	args = gitP2PArgs{Local: t.TempDir()}
	if err := resolveLocalPath(&args); err == nil {
		t.Fatal("expected an error outside a git checkout")
	}
}

// TestResolveRemotePathDefaultsToTheMirroredPath: the remote target is this
// checkout's own path under the target user's home, so two checkouts differ.
func TestResolveRemotePathDefaultsToTheMirroredPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	inside := filepath.Join(home, "Projects", "demo")
	if !strings.HasPrefix(pathfmt.TildeHome(inside), "~/") {
		t.Skip("TildeHome cannot fold this home")
	}

	cases := []struct {
		name   string
		local  string
		remote string
		want   string
	}{
		{name: "under home folds to ~", local: inside, want: pathfmt.TildeHome(inside)},
		{name: "home itself", local: home, want: "~"},
		{name: "outside home stays absolute", local: "/opt/src/demo", want: "/opt/src/demo"},
		{name: "explicit remote wins", local: inside, remote: "~/ws/x", want: "~/ws/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DEVNET_HOME", t.TempDir())
			parsed := gitP2PArgs{Action: "sync", Local: tc.local, Remote: tc.remote}
			if err := resolveRemotePath(nil, &parsed); err != nil {
				t.Fatal(err)
			}
			if parsed.Remote != tc.want {
				t.Fatalf("remote = %q, want %q", parsed.Remote, tc.want)
			}
			if tc.remote == "" && !parsed.RemoteDerived {
				t.Fatal("a derived remote must be marked as derived")
			}
		})
	}
}

// TestResolveRemotePathIgnoresPreviousExplicitTarget: an explicit --remote
// applies to that run only. The next run derives again, so a target cannot
// silently stick after a one-off experiment.
func TestResolveRemotePathIgnoresPreviousExplicitTarget(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	local := filepath.Join(t.TempDir(), "repo")

	first := gitP2PArgs{Action: "sync", Local: local, Remote: "~/ws/custom", User: "modern-go"}
	if err := resolveRemotePath(nil, &first); err != nil {
		t.Fatal(err)
	}
	if first.Remote != "~/ws/custom" || first.RemoteDerived {
		t.Fatalf("explicit target = %q derived=%v", first.Remote, first.RemoteDerived)
	}

	second := gitP2PArgs{Action: "sync", Local: local}
	if err := resolveRemotePath(nil, &second); err != nil {
		t.Fatal(err)
	}
	if second.Remote != pathfmt.TildeHome(local) {
		t.Fatalf("remote = %q, want the derived %q", second.Remote, pathfmt.TildeHome(local))
	}
	if !second.RemoteDerived {
		t.Fatal("a derived target must be marked derived")
	}
	if second.User != "" {
		t.Fatalf("user = %q, want no inheritance from a previous run", second.User)
	}
}

// TestMappingErrorNamesBothSides keeps the conflict message actionable.
func TestMappingErrorNamesBothSides(t *testing.T) {
	var buf bytes.Buffer
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	printMappingError(&gitp2p.MappingError{
		Remote: "/work/users/u/Projects/ai-critic",
		Owner:  &gitp2p.Owner{Source: "/Users/other/ai-critic", OwnerID: "other-agent", Host: "other.local", RecordedAt: "2026-12-15T19:02:11+08:00"},
		This:   gitp2p.Owner{Source: "/Users/me/ai-critic", OwnerID: "mac-agent", Host: "mac.local"},
	}, syncVerb)
	_ = w.Close()
	os.Stderr = orig
	_, _ = io.Copy(&buf, r)
	out := buf.String()
	for _, want := range []string{
		"mapped to another checkout",
		"/Users/other/ai-critic",
		"owner_id other-agent",
		"/Users/me/ai-critic",
		"--remote",
		"gitp2p.json",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("message missing %q:\n%s", want, out)
		}
	}
}

// TestMappedLine covers the one-line ownership report.
func TestMappedLine(t *testing.T) {
	unclaimed := gitp2p.SyncResult{}
	if got := mappedLine(unclaimed); got != "unclaimed" {
		t.Fatalf("unclaimed = %q", got)
	}
	mine := gitp2p.SyncResult{
		Remote: gitp2p.Facts{Mapping: &gitp2p.Owner{Source: "/me/repo", OwnerID: "mac-agent", Host: "other-host"}},
		Owner:  gitp2p.Owner{Source: "/me/repo", OwnerID: "mac-agent", Host: "mac"},
	}
	if got := mappedLine(mine); got != "this checkout" {
		t.Fatalf("mine with matching owner_id and different host = %q", got)
	}
	theirs := gitp2p.SyncResult{
		Remote: gitp2p.Facts{Mapping: &gitp2p.Owner{Source: "/them/repo", OwnerID: "other-agent", Host: "mac"}},
		Owner:  gitp2p.Owner{Source: "/me/repo", OwnerID: "mac-agent", Host: "mac"},
	}
	if got := mappedLine(theirs); !strings.Contains(got, "/them/repo") || !strings.Contains(got, "other-agent") {
		t.Fatalf("theirs with same host and different owner_id = %q", got)
	}
}

// initGitRepo makes a throwaway repository with one commit.
func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "."},
		{"config", "user.email", "t@example.com"},
		{"config", "user.name", "t"},
		{"config", "core.hooksPath", filepath.Join(dir, ".git", "hooks-disabled")},
	} {
		cmdRunGit(t, dir, args...)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmdRunGit(t, dir, "add", "-A")
	cmdRunGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func cmdRunGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-C", dir}, args...)
	if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// recordingFacts answers a canned state per path, for the derivation tests.
type recordingFacts struct {
	answer func(remote string) gitp2p.Facts
}

func (f *recordingFacts) Facts(_ context.Context, remotePath string, _ gitp2p.FactsRequest) (gitp2p.Facts, error) {
	return f.answer(remotePath), nil
}

// TestResolveRemotePathKeepsMirrorForNestedWorkspace: nesting is supported, so a
// checkout that holds other checkouts still mirrors — no flattened detour.
func TestResolveRemotePathKeepsMirrorForNestedWorkspace(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	ws := filepath.Join(home, "dsh-nested-ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(ws) })
	cmdRunGit(t, ws, "init", "-q", ".")
	cmdRunGit(t, ws, "config", "user.email", "t@example.com")
	cmdRunGit(t, ws, "config", "user.name", "t")
	cmdRunGit(t, ws, "config", "core.hooksPath", filepath.Join(ws, ".git", "hooks-disabled"))
	writeFile(t, ws, "a.txt", "a\n")
	cmdRunGit(t, ws, "add", "-A")
	cmdRunGit(t, ws, "commit", "-q", "-m", "init")
	leaf := initGitRepo(t)
	if err := os.MkdirAll(filepath.Join(ws, "external"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmdRunGit(t, ws, "clone", "-q", leaf, filepath.Join(ws, "external", "dep"))

	parsed := gitP2PArgs{Action: "sync", Local: ws}
	if err := resolveRemotePathWith(context.Background(), nil, &parsed); err != nil {
		t.Fatal(err)
	}
	if want := pathfmt.TildeHome(ws); parsed.Remote != want {
		t.Fatalf("remote = %q, want the mirror %q", parsed.Remote, want)
	}
}

// TestResolveRemotePathKeepsMirrorForLeafCheckouts guards the common case: a
// checkout with no nested checkouts still mirrors.
func TestResolveRemotePathKeepsMirrorForLeafCheckouts(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	leaf := filepath.Join(home, "leaf-repo")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(leaf) })
	cmdRunGit(t, leaf, "init", "-q", ".")
	cmdRunGit(t, leaf, "config", "user.email", "t@example.com")
	cmdRunGit(t, leaf, "config", "user.name", "t")
	cmdRunGit(t, leaf, "config", "core.hooksPath", filepath.Join(leaf, ".git", "hooks-disabled"))
	writeFile(t, leaf, "a.txt", "a\n")
	cmdRunGit(t, leaf, "add", "-A")
	cmdRunGit(t, leaf, "commit", "-q", "-m", "init")

	parsed := gitP2PArgs{Action: "sync", Local: leaf}
	if err := resolveRemotePathWith(context.Background(), nil, &parsed); err != nil {
		t.Fatal(err)
	}
	if want := pathfmt.TildeHome(leaf); parsed.Remote != want {
		t.Fatalf("remote = %q, want the mirror %q", parsed.Remote, want)
	}
}

// writeFile creates a file under dir for the tests in this file.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestChildrenSummaryAndExit(t *testing.T) {
	kids := []childSync{
		{Rel: "external/a", State: "synced", Code: 0},
		{Rel: "external/b", State: "in sync", Code: 0},
		{Rel: "external/c", State: "conflict", Code: 2, Detail: "remote has 1 uncommitted path"},
	}
	if got := childrenSummary([]childSync{{State: "in sync"}, {State: "differs"}}); got != "2 checkout(s): 1 in sync, 1 differ, 0 failed" {
		t.Fatalf("summary = %q", got)
	}
	err := childrenExit(kids)
	ee, ok := IsExitError(err)
	if !ok || ee.Code != 2 {
		t.Fatalf("exit = %v %v, want 2", err, ok)
	}
	// An error (code 1) outranks a conflict.
	kids = append(kids, childSync{Rel: "external/d", State: "error", Code: 1})
	if ee, _ := IsExitError(childrenExit(kids)); ee.Code != 1 {
		t.Fatalf("exit = %d, want 1", ee.Code)
	}
	if childrenExit([]childSync{{State: "synced"}}) != nil {
		t.Fatal("a clean fan-out must exit 0")
	}
}

// TestPrintChildrenReportsEachOne: one line per child, plus a total, and the
// failure is named on stderr.
func TestPrintChildrenReportsEachOne(t *testing.T) {
	kids := []childSync{
		{Rel: "external/a", State: "synced", Detail: "ff+files (1.2 KiB)"},
		{Rel: "external/b", State: "in sync", Detail: "already in sync"},
		{Rel: "external/c", State: "conflict", Detail: "remote worktree belongs to another checkout"},
	}
	out := captureStdout(t, func() {
		printChildren(kids, gitP2PArgs{})
	})
	for _, want := range []string{
		"children 3 checkout(s)",
		"external/a", "synced", "ff+files (1.2 KiB)",
		"external/b", "in sync",
		"external/c", "conflict",
		"1 synced, 1 already in sync, 1 failed (of 3)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

// TestFanOutFlagsParse: the knobs a fan-out run takes.
func TestFanOutFlagsParse(t *testing.T) {
	parsed, err := parseGitP2PArgs([]string{"--no-children", "--parallel", "2", "--verbose", "sync"})
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.NoChildren || parsed.Parallel != 2 || !parsed.Verbose || parsed.Action != "sync" {
		t.Fatalf("parsed = %+v", parsed)
	}
	// Defaults: children are synced, four at a time, quiet.
	if parsed, err := parseGitP2PArgs([]string{"sync"}); err != nil || parsed.NoChildren || parsed.Parallel != 0 {
		t.Fatalf("defaults = %+v %v", parsed, err)
	}
}

func TestSkippedLineNamesExecutables(t *testing.T) {
	var res gitp2p.SyncResult
	if got := skippedLine(res); got != "" {
		t.Fatalf("no skipped executables must print nothing: %q", got)
	}
	res.Local.SkippedExecutables = []string{"db-time-roundtrip", "debug.bin"}
	// the same executable seen from both sides is one file, not two
	res.Remote.SkippedExecutables = []string{"db-time-roundtrip"}
	got := skippedLine(res)
	for _, want := range []string{"skipped  2 executable file(s)", "db-time-roundtrip", "debug.bin"} {
		if !strings.Contains(got, want) {
			t.Fatalf("line %q does not mention %q", got, want)
		}
	}
}

// TestTimingsLineRendersEachStage: --timings prints one line naming every stage,
// with seconds from a second up and milliseconds below.
func TestTimingsLineRendersEachStage(t *testing.T) {
	res := gitp2p.SyncResult{Timings: []gitp2p.Timing{
		{Stage: "remote-facts", Ms: 1900},
		{Stage: "local-facts", Ms: 2000},
		{Stage: "bundle", Ms: 90},
		{Stage: "apply", Ms: 5500},
		{Stage: "total", Ms: 14700},
	}}
	got := timingsLine(res)
	if !strings.HasPrefix(got, "timings  ") {
		t.Fatalf("line = %q", got)
	}
	for _, want := range []string{"remote-facts 1.9s", "local-facts 2.0s", "bundle 90ms", "apply 5.5s", "total 14.7s"} {
		if !strings.Contains(got, want) {
			t.Fatalf("line %q does not contain %q", got, want)
		}
	}
	if got := timingsLine(gitp2p.SyncResult{}); got != "" {
		t.Fatalf("no timings must print nothing: %q", got)
	}
	// --json only carries them when asked for, so --json stays unchanged otherwise.
	if timingsOrNil(res, gitP2PArgs{}) != nil {
		t.Fatal("timings must be absent from --json without the flag")
	}
	if got := timingsOrNil(res, gitP2PArgs{Timings: true}); len(got) != len(res.Timings) {
		t.Fatalf("timings = %v", got)
	}
	// The flag parses on either side of the action.
	parsed, err := parseGitP2PArgs([]string{"sync", "--timings"})
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.Timings {
		t.Fatal("--timings was not parsed")
	}
}

// TestPrintTargetLines: every run says where it goes and as whom, so an agent
// knows which pod checkout it just synced instead of inferring it.
func TestPrintTargetLines(t *testing.T) {
	derived := gitP2PArgs{Remote: "~/seatalk-local-bot/codelens-server", RemoteDerived: true, User: "codelens-dev"}
	out := captureStdout(t, func() { printTargetLines(derived) })
	if !strings.Contains(out, "target   ~/seatalk-local-bot/codelens-server   (derived)") {
		t.Fatalf("derived target line = %q", out)
	}
	if !strings.Contains(out, "as       codelens-dev") {
		t.Fatalf("user line = %q", out)
	}

	explicit := gitP2PArgs{Remote: "/work/users/u/ws/x"}
	out = captureStdout(t, func() { printTargetLines(explicit) })
	if !strings.Contains(out, "(explicit --remote)") {
		t.Fatalf("explicit target line = %q", out)
	}
	if !strings.Contains(out, "as       root (pass --user <name> to use that toolchain)") {
		t.Fatalf("missing user line must say it runs as root: %q", out)
	}
}

// TestPrintConflictHint: a missing path is a first sync; remote edits are
// somebody's work. The hint says which, and hands back a command to paste.
func TestPrintConflictHint(t *testing.T) {
	capture := func(conflict *gitp2p.ConflictError) string {
		var buf bytes.Buffer
		old := os.Stderr
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stderr = w
		printConflictHint(conflict)
		w.Close()
		os.Stderr = old
		if _, err := io.Copy(&buf, r); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}

	missing := capture(&gitp2p.ConflictError{Kind: "remote-missing"})
	if !strings.Contains(missing, "first sync creates the path") || !strings.Contains(missing, "--force-match-local") {
		t.Fatalf("missing hint = %q", missing)
	}
	edits := capture(&gitp2p.ConflictError{Kind: "remote-edits"})
	if !strings.Contains(edits, "replacing discards those edits") || !strings.Contains(edits, "backup branch") {
		t.Fatalf("edits hint = %q", edits)
	}
	if missing == edits {
		t.Fatal("the two conflicts must not read the same")
	}
	other := capture(&gitp2p.ConflictError{Kind: "remote-not-checkout"})
	if !strings.Contains(other, "nothing on the server was changed") {
		t.Fatalf("not-checkout hint = %q", other)
	}
}

// TestRerunCommand: the hint is the same invocation plus one flag, so it can be
// copied back without editing.
func TestRerunCommand(t *testing.T) {
	got := rerunCommand("--force-match-local")
	if !strings.HasSuffix(got, " --force-match-local") {
		t.Fatalf("rerun = %q", got)
	}
	if strings.Contains(got, "--force-match-local --force-match-local") {
		t.Fatalf("rerun = %q", got)
	}
}

// TestPrintStateLine: with no failures the line is the plain verdict; with a
// failed child it says both the main result and that the exit code is non-zero.
func TestPrintStateLine(t *testing.T) {
	out := captureStdout(t, func() {
		printStateLine(syncVerb, syncVerb.noop, nil)
	})
	if out != "state    already in sync\n" {
		t.Fatalf("no children: %q", out)
	}
	out = captureStdout(t, func() {
		printStateLine(syncVerb, syncVerb.done, []childSync{
			{Rel: "external/a", State: "in sync"},
			{Rel: "external/b", State: "conflict"},
		})
	})
	if !strings.Contains(out, "main repo synced · 1 of 2 children failed (exit 1)") {
		t.Fatalf("failed child: %q", out)
	}
	// A mirror run says the same thing in its own words: no "sync", no "force".
	out = captureStdout(t, func() {
		printStateLine(mirrorVerb, mirrorVerb.done, []childSync{
			{Rel: "external/a", State: "identical"},
			{Rel: "external/b", State: "conflict"},
		})
	})
	if !strings.Contains(out, "main repo mirrored · 1 of 2 children failed (exit 1)") {
		t.Fatalf("mirror failed child: %q", out)
	}
	if strings.Contains(strings.ToLower(out), "sync") || strings.Contains(strings.ToLower(out), "force") {
		t.Fatalf("mirror state line mentions sync/force: %q", out)
	}
}

// TestTargetAndConflictsJSON: the machine-readable form names the target source
// and each blocked path's kind.
func TestTargetAndConflictsJSON(t *testing.T) {
	if got := targetOf(gitP2PArgs{Remote: "~/x", RemoteDerived: true}); got.Source != "derived" {
		t.Fatalf("target = %+v", got)
	}
	if got := targetOf(gitP2PArgs{Remote: "/work/x"}); got.Source != "explicit" {
		t.Fatalf("target = %+v", got)
	}
	conflicts := conflictsJSON([]gitp2p.Conflict{
		{Path: "repos/a.go", Reason: "remote-only-change", Kind: "untracked"},
		{Path: "b.go", Reason: "both-edited", Kind: "both-edited"},
	})
	if len(conflicts) != 2 || conflicts[0].Kind != "untracked" || conflicts[1].Kind != "both-edited" {
		t.Fatalf("conflicts = %+v", conflicts)
	}
	// A conflict without a kind falls back to its internal reason.
	if got := conflictsJSON([]gitp2p.Conflict{{Path: "c", Reason: "remote-only-change"}}); got[0].Kind != "remote-only-change" {
		t.Fatalf("fallback kind = %+v", got[0])
	}
}

// TestMirrorAction: mirror is an action of its own that always carries the
// forced semantics, so no flag is needed — and none is offered.
func TestMirrorActionParses(t *testing.T) {
	parsed, err := parseGitP2PArgs([]string{"mirror", "--user", "modern-go"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Action != "mirror" || !parsed.Force {
		t.Fatalf("parsed = %+v", parsed)
	}
	if parsed.User != "modern-go" {
		t.Fatalf("user = %q", parsed.User)
	}

	plain, err := parseGitP2PArgs([]string{"sync"})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Force {
		t.Fatal("sync must not force by itself")
	}

	// Saying it out loud changes nothing: mirror has nothing to get wrong.
	withFlag, err := parseGitP2PArgs([]string{"mirror", "--force-match-local"})
	if err != nil {
		t.Fatal(err)
	}
	if !withFlag.Force || withFlag.Action != "mirror" {
		t.Fatalf("parsed = %+v", withFlag)
	}
}

// TestMirrorWordingHasNoFlags: every word a mirror run prints comes from its own
// verb, so the output never sends a reader looking for a flag.
func TestMirrorWordingHasNoFlags(t *testing.T) {
	verb := verbFor("mirror")
	texts := []string{
		verb.progress,
		verb.done, verb.noop, verb.stateDone, verb.stateNoop, verb.mapping,
		verb.actionText("force+files"), verb.actionText("force+ff+files"),
		verb.stateWord(gitp2p.SyncResult{Action: "force+files", Bytes: 512}, false),
		verb.stateWord(gitp2p.SyncResult{Noop: true}, false),
		verb.stateWord(gitp2p.SyncResult{Action: "force+files", Bytes: 512}, true),
	}
	for _, text := range texts {
		lower := strings.ToLower(text)
		for _, banned := range []string{"sync", "force"} {
			if strings.Contains(lower, banned) {
				t.Fatalf("mirror wording %q mentions %q", text, banned)
			}
		}
	}
	if got := verb.actionText("force+files"); got != "files" {
		t.Fatalf("mirror action text = %q", got)
	}
	if got := syncVerb.actionText("force+files"); got != "force+files" {
		t.Fatalf("sync action text = %q, want it unchanged", got)
	}

	// The stage line itself: label + action.
	out := captureStdout(t, func() {
		fmt.Printf("%-9s%s (%s)\n", verb.progress, verb.actionText("force+files"), humanBytes(512))
	})
	if strings.Contains(strings.ToLower(out), "sync") || strings.Contains(strings.ToLower(out), "force") {
		t.Fatalf("mirror stage line = %q", out)
	}

	// Children summary in mirror wording.
	children := []childSync{
		{Rel: "external/a", State: "mirrored"},
		{Rel: "external/b", State: "identical"},
	}
	out = captureStdout(t, func() {
		printChildren(children, gitP2PArgs{Action: "mirror"})
	})
	if strings.Contains(strings.ToLower(out), "sync") || strings.Contains(strings.ToLower(out), "force") {
		t.Fatalf("mirror children output = %q", out)
	}
	if !strings.Contains(out, "1 mirrored, 1 already identical, 0 failed (of 2)") {
		t.Fatalf("mirror children summary = %q", out)
	}
}

// TestMirrorMappingHint: the way out of an ownership conflict says mirror, not
// sync.
func TestMirrorMappingHint(t *testing.T) {
	var buf bytes.Buffer
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	printMappingError(&gitp2p.MappingError{
		Remote: "/work/users/u/Projects/x",
		Owner:  &gitp2p.Owner{Source: "/Users/other/x", Host: "other.local"},
		This:   gitp2p.Owner{Source: "/Users/me/x", Host: "mac.local"},
	}, mirrorVerb)
	w.Close()
	os.Stderr = old
	_, _ = io.Copy(&buf, r)
	out := buf.String()
	if !strings.Contains(out, "hint: mirror somewhere else with --remote <path>") {
		t.Fatalf("mirror mapping hint = %q", out)
	}
	if strings.Contains(strings.ToLower(out), "sync") {
		t.Fatalf("mirror mapping hint mentions sync: %q", out)
	}
}

// TestMirrorHelpText: the mirror entry explains what it does without pointing at
// sync or a force flag; the sync entry stays for the careful path.
func TestMirrorHelpText(t *testing.T) {
	block := helpActionBlock(gitp2pHelp, "mirror")
	if block == "" {
		t.Fatalf("the help has no mirror entry:\n%s", gitp2pHelp)
	}
	lower := strings.ToLower(block)
	for _, banned := range []string{"sync", "force"} {
		if strings.Contains(lower, banned) {
			t.Fatalf("the mirror help entry mentions %q:\n%s", banned, block)
		}
	}
	if !strings.Contains(block, "identical") {
		t.Fatalf("the mirror entry does not say what it does:\n%s", block)
	}
	// The exit-code table names mirror too.
	if !strings.Contains(gitp2pHelp, "mirror 0 mirrored or already identical") {
		t.Fatal("the exit codes do not list mirror")
	}
}

// helpActionBlock returns the indented lines of one action entry.
func helpActionBlock(help, action string) string {
	lines := strings.Split(help, "\n")
	var out []string
	collecting := false
	for _, line := range lines {
		if strings.HasPrefix(line, "  "+action+" ") {
			collecting = true
			out = append(out, line)
			continue
		}
		if collecting {
			if strings.HasPrefix(line, "  ") && strings.HasPrefix(strings.TrimLeft(line, " "), "") && len(line)-len(strings.TrimLeft(line, " ")) > 4 {
				out = append(out, line)
				continue
			}
			break
		}
	}
	return strings.Join(out, "\n")
}

// TestRemoteLineNamesAMissingPath: a path that is not a checkout yet has no
// commit to show; printing its (empty) head and "dirty 0" reads like a real
// comparison.
func TestRemoteLineNamesAMissingPath(t *testing.T) {
	res := gitp2p.SyncResult{Remote: gitp2p.Facts{State: gitp2p.StatePathMissing}}
	if got := remoteLine(res); got != "remote   (missing)" {
		t.Fatalf("remote line = %q", got)
	}
	res.Remote = gitp2p.Facts{State: gitp2p.StatePathEmpty}
	if got := remoteLine(res); got != "remote   (empty)" {
		t.Fatalf("remote line = %q", got)
	}
	res.Remote = gitp2p.Facts{State: gitp2p.StatePathRepo, Head: "0123456789abcdef", Branch: "master", Dirty: 3}
	if got := remoteLine(res); got != "remote   012345678  master  dirty 3" {
		t.Fatalf("remote line = %q", got)
	}
}

// TestInitPlanLine: the first sync into a missing path says what it would set
// up, and how much would follow.
func TestInitPlanLine(t *testing.T) {
	parsed := gitP2PArgs{Local: "/tmp/x"}
	clean := gitp2p.SyncResult{Remote: gitp2p.Facts{State: gitp2p.StatePathMissing}}
	if got := initPlanLine(parsed, clean); !strings.Contains(got, "would create it as a worktree of the cached repository") ||
		!strings.Contains(got, "this checkout is clean") {
		t.Fatalf("clean plan = %q", got)
	}
	dirty := gitp2p.SyncResult{
		Remote: gitp2p.Facts{State: gitp2p.StatePathMissing},
		Paths:  2, Bytes: 2048,
	}
	if got := initPlanLine(parsed, dirty); !strings.Contains(got, "then send 2 file(s) (2.0 KiB)") {
		t.Fatalf("dirty plan = %q", got)
	}
}

// TestInitPlanStage: a dry run prints the plan instead of a comparison it could
// not have made.
func TestInitPlanStage(t *testing.T) {
	parsed := gitP2PArgs{Local: t.TempDir(), Action: "mirror", DryRun: true, Force: true}
	pr := &syncStagePrinter{parsed: parsed}
	res := gitp2p.SyncResult{
		Remote: gitp2p.Facts{State: gitp2p.StatePathMissing},
		Local:  gitp2p.Snapshot{Head: "a951ab4fa0000000000000000000000000000000", Dirty: 1},
		Action: "init", Paths: 1, Bytes: 300,
	}
	out := captureStdout(t, func() { pr.onStage("init-plan", res) })
	for _, want := range []string{
		"local    a951ab4fa",
		"remote   (missing)",
		"init     would create it as a worktree of the cached repository",
		"then send 1 file(s) (300 B)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("plan output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "identical") {
		t.Fatalf("a missing path must not read as identical:\n%s", out)
	}
}

// TestInitPlanStateWord: an init plan's verdict is "would create", not a no-op.
func TestInitPlanStateWord(t *testing.T) {
	mirror := verbFor("mirror")
	if got := mirror.stateWord(gitp2p.SyncResult{Action: "init"}, true); got != "would create" {
		t.Fatalf("state word = %q", got)
	}
	if got := mirror.stateWord(gitp2p.SyncResult{Noop: true}, true); got != mirror.noop {
		t.Fatalf("noop state word = %q, want %q", got, mirror.noop)
	}
}

// TestChildrenSummaryCountsWouldCreate: a planned child is reported, and is not
// a failure.
func TestChildrenSummaryCountsWouldCreate(t *testing.T) {
	children := []childSync{
		{Rel: "external/a", State: "would create", Detail: "worktree + 2 file(s) (2.0 KiB)"},
		{Rel: "external/b", State: "identical", Detail: "already identical"},
	}
	out := captureStdout(t, func() { printChildren(children, gitP2PArgs{Action: "mirror", DryRun: true}) })
	if !strings.Contains(out, "0 mirrored, 1 already identical, 1 would create, 0 failed (of 2)") {
		t.Fatalf("children summary = %q", out)
	}
	line := captureStdout(t, func() { printStateLine(verbFor("mirror"), "would create", children) })
	if strings.Contains(line, "children failed") {
		t.Fatalf("a planned child must not be counted as failed: %q", line)
	}
}

// TestUploadProgressReportsBytes: a first cache fill is hundreds of megabytes; the
// reader reports how much of the body has gone out so it does not look hung.
func TestUploadProgressReportsBytes(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 1<<20)
	reader := &uploadProgressReader{r: bytes.NewReader(payload), total: int64(len(payload)), prefix: "upload   "}
	out := captureStdout(t, func() {
		n, err := io.Copy(io.Discard, reader)
		if err != nil || n != int64(len(payload)) {
			t.Fatalf("copy = %d, %v", n, err)
		}
	})
	if !strings.Contains(out, "upload   ") || !strings.Contains(out, "100%") {
		t.Fatalf("progress = %q", out)
	}
	if !strings.Contains(out, humanBytes(int64(len(payload)))) {
		t.Fatalf("progress does not name the size: %q", out)
	}
}

// TestFetchArgsAskForProgress: a fetch from the pod reports its progress unless the
// run is quiet (--json), and never carries both --quiet and --progress.
func TestFetchArgsAskForProgress(t *testing.T) {
	cli := client.New("http://10.0.0.1:23712", "tok")
	loud := (&httpFetcher{cli: cli}).fetchArgs("http://10.0.0.1:23712/api/gitp2p/r", "abc123", "/tmp/dst")
	joined := strings.Join(loud, " ")
	for _, want := range []string{"fetch", "--progress", "http.lowSpeedLimit=1000", "http.lowSpeedTime=60", "http.extraHeader=Authorization: Bearer tok", "abc123"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "--quiet") {
		t.Fatalf("a loud fetch must not be quiet: %q", joined)
	}

	quiet := (&httpFetcher{cli: cli, quiet: true}).fetchArgs("http://x/api/gitp2p/r", "abc123", "/tmp/dst")
	js := strings.Join(quiet, " ")
	if !strings.Contains(js, "--quiet") || strings.Contains(js, "--progress") {
		t.Fatalf("quiet args = %q", js)
	}
}

// TestPrintFetchProgress: carriage-return updates are throttled, the remote's own
// lines and the 100% line always show, and the tail is kept for an error message.
func TestPrintFetchProgress(t *testing.T) {
	var stream strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&stream, "Receiving objects: %3d%% (%d/40), 1.0 MiB | 1.0 MiB/s\r", i*100/40, i)
	}
	stream.WriteString("\nremote: Enumerating objects: 40, done.\r\n")
	stream.WriteString("Receiving objects: 100% (40/40), 2.0 MiB | 1.0 MiB/s, done.\r\n")
	stream.WriteString("Resolving deltas: 100% (3/3), completed with 3 local objects.\r\n")

	var out, tail bytes.Buffer
	printed := printFetchProgress(strings.NewReader(stream.String()), &out, &tail, time.Hour)
	if printed >= 40 {
		t.Fatalf("progress was not throttled: %d lines", printed)
	}
	got := out.String()
	if !strings.Contains(got, "fetch    remote: Enumerating objects: 40, done.") {
		t.Fatalf("remote line missing from %q", got)
	}
	if !strings.Contains(got, "100% (40/40)") || !strings.Contains(got, "Resolving deltas") {
		t.Fatalf("final lines missing from %q", got)
	}
	if !strings.Contains(tail.String(), "Resolving deltas") {
		t.Fatalf("tail = %q", tail.String())
	}
}

// TestTailBufferKeepsTheEnd: the error message carries what git said last.
func TestTailBufferKeepsTheEnd(t *testing.T) {
	tail := newTailBuffer(16)
	tail.Write([]byte("0123456789abcdef"))
	tail.Write([]byte("XYZ"))
	if got := tail.String(); got != "3456789abcdefXYZ" {
		t.Fatalf("tail = %q", got)
	}
	if !strings.HasSuffix(tail.String(), "XYZ") {
		t.Fatalf("the newest bytes were dropped: %q", tail.String())
	}
}
