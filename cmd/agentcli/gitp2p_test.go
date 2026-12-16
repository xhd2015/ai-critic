package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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

// TestPathMappingRoundTrip: a mapped remote path is remembered, so a later run
// needs neither --remote nor --user for that checkout.
func TestPathMappingRoundTrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DEVNET_HOME", home)

	local := t.TempDir()
	if _, ok := lookupMapping(local, ""); ok {
		t.Fatal("a fresh mapping file must be empty")
	}
	saveMapping(pathMapping{Local: local, Remote: "/work/users/u/workspaces/x", User: "u", Origin: "github.com/a/x"})
	got, ok := lookupMapping(local, "")
	if !ok {
		t.Fatal("the mapping was not saved")
	}
	if got.Remote != "/work/users/u/workspaces/x" || got.User != "u" {
		t.Fatalf("mapping = %+v", got)
	}
	// A different user does not reuse another user's remote path.
	if _, ok := lookupMapping(local, "someone-else"); ok {
		t.Fatal("a mapping for user u must not answer for another user")
	}
	// Saving again replaces rather than duplicates.
	saveMapping(pathMapping{Local: local, Remote: "/work/users/u/workspaces/y", User: "u"})
	if _, ok := lookupMapping(local, "u"); !ok {
		t.Fatal("mapping lost after re-save")
	}
	f := loadMappings()
	if len(f.Mappings) != 1 {
		t.Fatalf("%d mappings, want 1", len(f.Mappings))
	}
	if f.Mappings[0].Remote != "/work/users/u/workspaces/y" {
		t.Fatalf("mapping = %+v", f.Mappings[0])
	}
}

// TestPrintInitNamesTheCache: the first sync has to say where the objects came
// from and what it created.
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

// TestResolveRemotePathKeepsARecordedMapping: an explicit target remembered once
// keeps winning over the derivation (the mapping is the user's decision).
func TestResolveRemotePathKeepsARecordedMapping(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	local := filepath.Join(t.TempDir(), "repo")

	first := gitP2PArgs{Action: "sync", Local: local, Remote: "~/ws/custom", User: "modern-go"}
	if err := resolveRemotePath(nil, &first); err != nil {
		t.Fatal(err)
	}
	second := gitP2PArgs{Action: "sync", Local: local}
	if err := resolveRemotePath(nil, &second); err != nil {
		t.Fatal(err)
	}
	if second.Remote != "~/ws/custom" {
		t.Fatalf("remote = %q, want the recorded mapping", second.Remote)
	}
	if second.User != "modern-go" {
		t.Fatalf("user = %q, want the recorded user", second.User)
	}
	if second.RemoteDerived {
		t.Fatal("a recorded mapping is not derived")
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
		Owner:  &gitp2p.Owner{Source: "/Users/other/ai-critic", Host: "other.local", RecordedAt: "2026-12-15T19:02:11+08:00"},
		This:   gitp2p.Owner{Source: "/Users/me/ai-critic", Host: "mac.local"},
	})
	_ = w.Close()
	os.Stderr = orig
	_, _ = io.Copy(&buf, r)
	out := buf.String()
	for _, want := range []string{
		"mapped to another checkout",
		"/Users/other/ai-critic",
		"other.local",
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
		Remote: gitp2p.Facts{Mapping: &gitp2p.Owner{Source: "/me/repo", Host: "mac"}},
		Owner:  gitp2p.Owner{Source: "/me/repo", Host: "mac"},
	}
	if got := mappedLine(mine); got != "this checkout" {
		t.Fatalf("mine = %q", got)
	}
	theirs := gitp2p.SyncResult{
		Remote: gitp2p.Facts{Mapping: &gitp2p.Owner{Source: "/them/repo", Host: "other"}},
		Owner:  gitp2p.Owner{Source: "/me/repo", Host: "mac"},
	}
	if got := mappedLine(theirs); !strings.Contains(got, "/them/repo") {
		t.Fatalf("theirs = %q", got)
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

// TestStaleDerivedMappingIsDerivedAgain: a mapping written by an older rule (the
// flattened target) must not pin the checkout to it — the loop has to keep
// working without the user deleting anything. The flattened layout is gone now
// that nesting is supported, so the mirror is derived again.
func TestStaleDerivedMappingIsDerivedAgain(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	// A workspace checkout, whose record was written while nested checkouts were
	// still pushed to a flattened target.
	ws := filepath.Join(home, "dsh-ws-migrate")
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

	// The stale entry: a derived (non-explicit) flattened target, exactly what the
	// older version wrote.
	stale := "~/gitp2p/Projects+dsh-ws-migrate"
	saveMapping(pathMapping{Local: ws, Remote: stale, User: "modern-go"})

	parsed := gitP2PArgs{Action: "sync", Local: ws}
	if err := resolveRemotePathWith(context.Background(), nil, &parsed); err != nil {
		t.Fatal(err)
	}
	want := pathfmt.TildeHome(ws)
	if parsed.Remote != want {
		t.Fatalf("remote = %q, want the re-derived mirror %q", parsed.Remote, want)
	}
	if parsed.User != "modern-go" {
		t.Fatalf("user = %q, want the recorded user to survive", parsed.User)
	}
	// The refreshed record no longer carries the stale target.
	m, ok := lookupMapping(ws, "")
	if !ok || m.Remote != want {
		t.Fatalf("mapping = %+v, want it rewritten to %q", m, want)
	}
	if m.Explicit {
		t.Fatal("a derived target is not an explicit choice")
	}
}

// TestRecordedExplicitTargetIsKept: a --remote the user typed once still wins,
// even when the derivation would say something else.
func TestRecordedExplicitTargetIsKept(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	local := initGitRepo(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	custom := filepath.Join(home, "dsh-custom-target")
	first := gitP2PArgs{Action: "sync", Local: local, Remote: custom}
	if err := resolveRemotePathWith(context.Background(), nil, &first); err != nil {
		t.Fatal(err)
	}
	if !first.RemoteExplicit {
		t.Fatal("--remote on the command line is explicit")
	}
	m, ok := lookupMapping(local, "")
	if !ok || !m.Explicit || m.Remote != custom {
		t.Fatalf("mapping = %+v, want an explicit record of %q", m, custom)
	}

	second := gitP2PArgs{Action: "sync", Local: local}
	if err := resolveRemotePathWith(context.Background(), nil, &second); err != nil {
		t.Fatal(err)
	}
	if second.Remote != custom {
		t.Fatalf("remote = %q, want the recorded explicit target %q", second.Remote, custom)
	}
	if !second.RemoteExplicit {
		t.Fatal("a recorded explicit target stays explicit")
	}
}

// TestRecordedExplicitTargetThatCannotHoldACheckoutIsDerivedAgain: the record is a
// memory, not a contract — if that directory is occupied, derive as usual.
func TestRecordedExplicitTargetThatCannotHoldACheckoutIsDerivedAgain(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	local := filepath.Join(home, "dsh-leaf-explicit")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(local) })
	cmdRunGit(t, local, "init", "-q", ".")
	cmdRunGit(t, local, "config", "user.email", "t@example.com")
	cmdRunGit(t, local, "config", "user.name", "t")
	cmdRunGit(t, local, "config", "core.hooksPath", filepath.Join(local, ".git", "hooks-disabled"))
	writeFile(t, local, "a.txt", "a\n")
	cmdRunGit(t, local, "add", "-A")
	cmdRunGit(t, local, "commit", "-q", "-m", "init")

	occupied := "~/dsh-occupied-target"
	saveMapping(pathMapping{Local: local, Remote: occupied, User: "modern-go", Explicit: true})
	probe := &recordingFacts{answer: func(remote string) gitp2p.Facts {
		if remote == occupied {
			return gitp2p.Facts{State: gitp2p.StatePathNotEmpty}
		}
		return gitp2p.Facts{State: gitp2p.StatePathMissing}
	}}
	parsed := gitP2PArgs{Action: "sync", Local: local}
	if err := resolveRemotePathWith(context.Background(), probe, &parsed); err != nil {
		t.Fatal(err)
	}
	if want := pathfmt.TildeHome(local); parsed.Remote != want {
		t.Fatalf("remote = %q, want the derived %q", parsed.Remote, want)
	}
	if parsed.RemoteExplicit {
		t.Fatal("a re-derived target is not the user's explicit choice")
	}
}

// TestChildrenSummaryAndExit pins the roll-up a fan-out prints and the exit code
// it produces: an error outranks a conflict, and a conflict outranks success.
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

// TestRecordedTargetOwnedByAnotherCheckoutIsDerivedAgain: a remembered explicit
// target that another checkout has since claimed must not make every sync fail —
// the mapping is a memory, so the target is derived again and the run works.
func TestRecordedTargetOwnedByAnotherCheckoutIsDerivedAgain(t *testing.T) {
	t.Setenv("DEVNET_HOME", t.TempDir())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	local := filepath.Join(home, "dsh-owned-elsewhere")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(local) })
	cmdRunGit(t, local, "init", "-q", ".")
	cmdRunGit(t, local, "config", "user.email", "t@example.com")
	cmdRunGit(t, local, "config", "user.name", "t")
	cmdRunGit(t, local, "config", "core.hooksPath", filepath.Join(local, ".git", "hooks-disabled"))
	writeFile(t, local, "a.txt", "a\n")
	cmdRunGit(t, local, "add", "-A")
	cmdRunGit(t, local, "commit", "-q", "-m", "init")

	// A recorded explicit target, now owned by a different checkout (this is what
	// an old experiment leaves behind on a real machine).
	poisoned := "~/Projects/someone-elses-workspace"
	saveMapping(pathMapping{Local: local, Remote: poisoned, User: "modern-go", Explicit: true})
	probe := &recordingFacts{answer: func(remote string) gitp2p.Facts {
		if remote == poisoned {
			return gitp2p.Facts{
				State:   gitp2p.StatePathRepo,
				Mapping: &gitp2p.Owner{Source: "/Users/xhd2015/other/checkout", Host: "mac-a"},
			}
		}
		return gitp2p.Facts{State: gitp2p.StatePathMissing}
	}}
	parsed := gitP2PArgs{Action: "sync", Local: local}
	if err := resolveRemotePathWith(context.Background(), probe, &parsed); err != nil {
		t.Fatal(err)
	}
	if want := pathfmt.TildeHome(local); parsed.Remote != want {
		t.Fatalf("remote = %q, want the derived %q", parsed.Remote, want)
	}
	if parsed.RemoteExplicit {
		t.Fatal("a re-derived target is not the user's explicit choice")
	}
	// And the record is repaired, so the next run is quiet.
	if m, ok := lookupMapping(local, ""); !ok || m.Remote != parsed.Remote || m.Explicit {
		t.Fatalf("mapping = %+v", m)
	}
}

// TestSkippedLineNamesExecutables: the executables left out of a snapshot are
// reported, so a smaller `dirty` count is explained rather than puzzling.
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
