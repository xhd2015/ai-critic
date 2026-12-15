package agentcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/xhd2015/ai-critic/client"
	serverexec "github.com/xhd2015/ai-critic/server/exec"
)

const execTestToken = "exec-test-token"

// execArgs builds a full CLI invocation whose argv after 'exec' is exactly
// args. --server/--token precede the subcommand, and the root parser stops at
// the first positional, so everything after 'exec' is left untouched.
func execArgs(serverURL string, args []string) []string {
	return append([]string{"--server", serverURL, "--token", execTestToken, "exec"}, args...)
}

// execFakeServer records the argv of every /api/exec request and replies with
// a canned NDJSON stream, so tests assert the exact argv that reaches the wire.
type execFakeServer struct {
	server *httptest.Server

	mu       sync.Mutex
	reqArgv  [][]string
	reqStdin []byte
}

func newExecFakeServer(t *testing.T, stdout string) *execFakeServer {
	t.Helper()
	fake := &execFakeServer{}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/exec" {
			t.Errorf("unexpected request path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var req client.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode exec request: %v", err)
			return
		}
		fake.mu.Lock()
		fake.reqArgv = append(fake.reqArgv, req.Argv)
		fake.reqStdin = req.Stdin
		fake.mu.Unlock()

		w.Header().Set("Content-Type", "application/x-ndjson")
		if req.Stdin != nil {
			// A server that honours stdin says so; the client checks.
			w.Header().Set("X-Exec-Stdin", strconv.Itoa(len(req.Stdin)))
		}
		if stdout != "" {
			writeTestExecEvent(t, w, client.ExecEvent{Type: "stdout", Data: stdout})
		}
		writeTestExecEvent(t, w, client.ExecEvent{Type: "exit"})
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func writeTestExecEvent(t *testing.T, w http.ResponseWriter, ev client.ExecEvent) {
	t.Helper()
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal exec event: %v", err)
	}
	if _, err := fmt.Fprintf(w, "%s\n", data); err != nil {
		t.Errorf("write exec event: %v", err)
	}
}

func (f *execFakeServer) stdin() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.reqStdin)
}

func (f *execFakeServer) argvs() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqArgv)
}

// runExecCLI runs the CLI in-process with process stdio redirected to buffers.
// RunWithWriters swaps os.Stdout for a pipe, which both captures runExec's
// direct os.Stdout writes and keeps term.IsTerminal false, so the
// non-interactive (NDJSON) path is deterministic under any test runner.
func runExecCLI(t *testing.T, serverURL string, args []string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = RunWithWriters(RemoteProfile(), execArgs(serverURL, args), &out, &errOut)
	return out.String(), errOut.String(), err
}

// TestRunExecForwardsArgvWithoutLeadingSeparator pins the client-side
// separator contract: one leading '--' is consumed, everything else is
// forwarded verbatim (an internal '--' belongs to the remote binary).
func TestRunExecForwardsArgvWithoutLeadingSeparator(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "separator before binary",
			args: []string{"--", "sh", "-c", "echo yes"},
			want: []string{"sh", "-c", "echo yes"},
		},
		{
			name: "no separator unchanged",
			args: []string{"sh", "-c", "echo yes"},
			want: []string{"sh", "-c", "echo yes"},
		},
		{
			name: "internal separator preserved",
			args: []string{"echo", "--", "hi"},
			want: []string{"echo", "--", "hi"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newExecFakeServer(t, "yes\n")
			stdout, stderr, err := runExecCLI(t, fake.server.URL, tc.args)
			if err != nil {
				t.Fatalf("exec %v: %v (stderr: %s)", tc.args, err, stderr)
			}
			got := fake.argvs()
			if len(got) != 1 {
				t.Fatalf("exec requests = %v, want exactly 1", got)
			}
			if !slices.Equal(got[0], tc.want) {
				t.Fatalf("wire argv = %v, want %v", got[0], tc.want)
			}
			if stdout != "yes\n" {
				t.Fatalf("stdout = %q, want %q", stdout, "yes\n")
			}
		})
	}
}

// TestRunExecSeparatorWithoutBinaryFailsLocally covers 'exec --': the
// separator leaves no binary, so the CLI must fail before any HTTP call
// instead of asking the server to resolve a binary named "--".
func TestRunExecSeparatorWithoutBinaryFailsLocally(t *testing.T) {
	fake := newExecFakeServer(t, "")
	stdout, stderr, err := runExecCLI(t, fake.server.URL, []string{"--"})
	if err == nil {
		t.Fatal("exec -- should fail without a binary")
	}
	if !strings.Contains(err.Error(), "exec requires <BINARY> [ARGS...]") {
		t.Fatalf("error = %v, want the exec requires <BINARY> hint", err)
	}
	if got := fake.argvs(); len(got) != 0 {
		t.Fatalf("exec -- must not reach the server; requests = %v", got)
	}
	if stdout != "" || stderr != "" {
		t.Fatalf("stdout = %q, stderr = %q, want both empty", stdout, stderr)
	}
}

// TestRunExecHelpAfterSeparatorPrintsClientHelp covers 'exec -- --help': the
// separator is dropped first, so the only client-side token stays reachable.
func TestRunExecHelpAfterSeparatorPrintsClientHelp(t *testing.T) {
	fake := newExecFakeServer(t, "")
	stdout, stderr, err := runExecCLI(t, fake.server.URL, []string{"--", "--help"})
	if err != nil {
		t.Fatalf("exec -- --help: %v (stderr: %s)", err, stderr)
	}
	if !strings.Contains(stdout, "Usage: remote-agent exec <BINARY> [ARGS...]") {
		t.Fatalf("stdout = %q, want the exec usage", stdout)
	}
	if !strings.Contains(stdout, "A leading '--' separator is accepted and ignored") {
		t.Fatalf("help should document the accepted separator:\n%s", stdout)
	}
	if got := fake.argvs(); len(got) != 0 {
		t.Fatalf("help must not reach the server; requests = %v", got)
	}
}

// TestRunExecSeparatorEndToEnd runs the reported command against the real
// /api/exec handler (in-process), covering the full client path: root parse ->
// separator strip -> NDJSON stream -> remote exit code.
func TestRunExecSeparatorEndToEnd(t *testing.T) {
	mux := http.NewServeMux()
	serverexec.RegisterAPI(mux)
	server := httptest.NewServer(mux)
	defer server.Close()

	// Remote exit codes stay 0 here: runExec calls os.Exit on non-zero, which
	// would tear down the test process.
	t.Run("separator dropped then remote sh runs", func(t *testing.T) {
		stdout, stderr, err := runExecCLI(t, server.URL, []string{"--", "sh", "-c", "echo yes"})
		if err != nil {
			t.Fatalf("exec -- sh -c 'echo yes': %v (stderr: %s)", err, stderr)
		}
		if !strings.Contains(stdout, "yes") {
			t.Fatalf("stdout = %q, want the remote 'yes'", stdout)
		}
	})

	t.Run("internal separator reaches remote", func(t *testing.T) {
		stdout, stderr, err := runExecCLI(t, server.URL, []string{"echo", "--", "hi"})
		if err != nil {
			t.Fatalf("exec echo -- hi: %v (stderr: %s)", err, stderr)
		}
		if !strings.Contains(stdout, "-- hi") {
			t.Fatalf("stdout = %q, want the remote '-- hi'", stdout)
		}
	})
}

// runuserPrefix is the fixed head wrapRunuserArgv places in front of the user
// argv. Each element is load-bearing (see runuserLoginShell); a change here is a
// behaviour change, not a refactor, so the tests pin all seven.
// runuserPrefixDir is runuserPrefix with the inner cd replaced, for --dir cases.
func runuserPrefixDir(user, shell string) []string {
	return []string{"/sbin/runuser", "-u", user, "--", "bash", "-lc", shell, "_"}
}

func runuserPrefix(user string) []string {
	return []string{"/sbin/runuser", "-u", user, "--", "bash", "-lc", `cd "$HOME" && exec "$@"`, "_"}
}

// TestWrapRunuserArgvPreservesArgvBoundaries pins the reason this wrapper stopped
// joining: `sh -c 'cd /tmp && pwd'` must reach runuser as three argv elements. A
// strings.Join made it one string, the login shell then claimed the `&&`, and the
// script silently ran in the wrong directory.
func TestWrapRunuserArgvPreservesArgvBoundaries(t *testing.T) {
	cases := []struct {
		name string
		argv []string
	}{
		{name: "shell script stays one element", argv: []string{"sh", "-c", "cd /tmp && pwd"}},
		{name: "quotes preserved", argv: []string{"sh", "-c", `printf '[%s]\n' "$1"`, "sh", `a b  c`}},
		{name: "multiline script", argv: []string{"bash", "-lc", "for f in a b; do\n  echo $f\ndone"}},
		{name: "simple command", argv: []string{"id", "-un"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := wrapRunuserArgv("codelens-dev", tc.argv)
			want := append(runuserPrefix("codelens-dev"), tc.argv...)
			if !slices.Equal(got, want) {
				t.Fatalf("argv = %v, want %v", got, want)
			}
		})
	}
}

// TestWrapRunuserArgvKeepsLoginShellAndChdir pins the two properties that `-u`
// does not provide by itself. Dropping `-l` loses the user's toolchain (a
// codelens-dev command would pick up go1.24 from the root PATH instead of
// ~/toolchains/go1.19); dropping `cd "$HOME"` leaves the process in the caller's
// cwd (/root), which an unprivileged pod user cannot write to.
func TestWrapRunuserArgvKeepsLoginShellAndChdir(t *testing.T) {
	got := wrapRunuserArgv("codelens-dev", []string{"id", "-un"})

	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "bash -lc") {
		t.Fatalf("argv = %v, want a `bash -lc` login shell", got)
	}
	if !strings.Contains(joined, `cd "$HOME"`) {
		t.Fatalf("argv = %v, want an explicit cd \"$HOME\"", got)
	}
	if slices.Contains(got, "-c") {
		t.Fatalf("argv = %v, must not use runuser -c (it would re-parse argv)", got)
	}
	if slices.Contains(got, "-l") {
		t.Fatalf("argv = %v, must not pass -l to runuser (mutually exclusive with -u)", got)
	}
}

// TestRunExecUserWireArgv asserts the wrapper as it actually reaches the wire,
// not just the helper's return value: the fake server records the exact argv.
func TestRunExecUserWireArgv(t *testing.T) {
	fake := newExecFakeServer(t, "codelens-dev\n")
	userArgv := []string{"sh", "-c", "cd /tmp && pwd"}
	args := append([]string{"--user", "codelens-dev", "--"}, userArgv...)

	if _, stderr, err := runExecCLI(t, fake.server.URL, args); err != nil {
		t.Fatalf("exec --user: %v (stderr: %s)", err, stderr)
	}

	got := fake.argvs()
	if len(got) != 1 {
		t.Fatalf("exec requests = %v, want exactly 1", got)
	}
	want := append(runuserPrefix("codelens-dev"), userArgv...)
	if !slices.Equal(got[0], want) {
		t.Fatalf("wire argv = %v, want %v", got[0], want)
	}
	// The script must be one element on the wire, not split at the spaces.
	if last := got[0][len(got[0])-1]; last != "cd /tmp && pwd" {
		t.Fatalf("script element = %q, want the whole string", last)
	}
}

// TestRunExecWithoutUserForwardsArgvUnchanged is the regression guard for the
// no --user path: it must keep sending the user's argv verbatim, with no
// runuser wrapper at all.
func TestRunExecWithoutUserForwardsArgvUnchanged(t *testing.T) {
	for _, argv := range [][]string{
		{"sh", "-c", "cd /tmp && pwd"},
		{"id", "-un"},
		{"sh", "-c", `printf '[%s]\n' "$1"`, "sh", "a b  c"},
	} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			fake := newExecFakeServer(t, "ok\n")
			if _, stderr, err := runExecCLI(t, fake.server.URL, argv); err != nil {
				t.Fatalf("exec %v: %v (stderr: %s)", argv, err, stderr)
			}
			got := fake.argvs()
			if len(got) != 1 {
				t.Fatalf("exec requests = %v, want exactly 1", got)
			}
			if !slices.Equal(got[0], argv) {
				t.Fatalf("wire argv = %v, want %v (no wrapper without --user)", got[0], argv)
			}
		})
	}
}

// TestPreviewExecMatchesRunExec pins --dry-run honesty: the argv it prints must
// be element-for-element what runExec would send. They share wrapRunuserArgv, and
// this test keeps that true.
//
// The two entry points take different shapes on purpose: PreviewExec consumes the
// full `remote-agent <args>` tail (so it includes the `exec` subcommand), while
// runExecCLI prepends `--server/--token/exec` itself and therefore takes only the
// post-`exec` args.
func TestPreviewExecMatchesRunExec(t *testing.T) {
	for _, tc := range []struct {
		name        string
		previewArgs []string
		execArgs    []string
	}{
		{
			name:        "with user",
			previewArgs: []string{"--user", "codelens-dev", "exec", "--", "sh", "-c", "cd /tmp && pwd"},
			execArgs:    []string{"--user", "codelens-dev", "--", "sh", "-c", "cd /tmp && pwd"},
		},
		{
			name:        "without user",
			previewArgs: []string{"exec", "--", "sh", "-c", "cd /tmp && pwd"},
			execArgs:    []string{"--", "sh", "-c", "cd /tmp && pwd"},
		},
		{
			name:        "user simple command",
			previewArgs: []string{"--user", "modern-go", "exec", "--", "id", "-un"},
			execArgs:    []string{"--user", "modern-go", "--", "id", "-un"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview, err := PreviewExec(tc.previewArgs)
			if err != nil {
				t.Fatalf("preview %v: %v", tc.previewArgs, err)
			}
			fake := newExecFakeServer(t, "ok\n")
			if _, stderr, err := runExecCLI(t, fake.server.URL, tc.execArgs); err != nil {
				t.Fatalf("exec %v: %v (stderr: %s)", tc.execArgs, err, stderr)
			}
			got := fake.argvs()
			if len(got) != 1 {
				t.Fatalf("exec requests = %v, want exactly 1", got)
			}
			if !slices.Equal(preview.Argv, got[0]) {
				t.Fatalf("preview argv = %v, want the wire argv %v", preview.Argv, got[0])
			}
		})
	}
}

// TestExecDirShellFragment: --dir is rendered into the wrapper script, so "~"
// has to become the home of the user the wrapper already switched to.
func TestExecDirShellFragment(t *testing.T) {
	cases := map[string]string{
		"":                       `cd "$HOME" && exec "$@"`,
		"~":                      `cd "$HOME" && exec "$@"`,
		"~/workspaces/ai-critic": `cd "$HOME"/'workspaces/ai-critic' && exec "$@"`,
		"/work/repos/ai-critic":  `cd '/work/repos/ai-critic' && exec "$@"`,
		"workspaces/ai-critic":   `cd "$HOME"/'workspaces/ai-critic' && exec "$@"`,
		"~/dir with space":       `cd "$HOME"/'dir with space' && exec "$@"`,
		"~/it's-here":            `cd "$HOME"/'it'\''s-here' && exec "$@"`,
	}
	for dir, want := range cases {
		if got := execLoginShell(dir); got != want {
			t.Fatalf("execLoginShell(%q)\n got %s\nwant %s", dir, got, want)
		}
	}
}

// TestWrapExecArgvDir covers the three shapes: user+dir, dir only, neither.
func TestWrapExecArgvDir(t *testing.T) {
	cmd := []string{"go", "test", "./..."}

	withUser := wrapExecArgv(execFlags{User: "modern-go", Dir: "~/ws/x"}, cmd)
	want := append([]string{"/sbin/runuser", "-u", "modern-go", "--", "bash", "-lc",
		`cd "$HOME"/'ws/x' && exec "$@"`, "_"}, cmd...)
	if !slices.Equal(withUser, want) {
		t.Fatalf("user+dir argv = %v", withUser)
	}

	dirOnly := wrapExecArgv(execFlags{Dir: "/work/x"}, cmd)
	wantDir := append([]string{"/bin/bash", "-lc", `cd '/work/x' && exec "$@"`, "_"}, cmd...)
	if !slices.Equal(dirOnly, wantDir) {
		t.Fatalf("dir-only argv = %v", dirOnly)
	}

	plain := wrapExecArgv(execFlags{}, cmd)
	if !slices.Equal(plain, cmd) {
		t.Fatalf("no flags must leave argv untouched: %v", plain)
	}
}

// TestParseExecArgsDir: --dir is accepted before and after the command begins,
// and the later one wins, like --user.
func TestParseExecArgsDir(t *testing.T) {
	flags, rest, err := parseExecArgs([]string{"--dir", "~/a", "id"}, execInherited{Dir: "~/inherited"})
	if err != nil {
		t.Fatal(err)
	}
	if flags.Dir != "~/a" || len(rest) != 1 || rest[0] != "id" {
		t.Fatalf("flags=%+v rest=%v", flags, rest)
	}
	// inherited value applies when the exec level does not override it
	flags, _, err = parseExecArgs([]string{"id"}, execInherited{Dir: "~/inherited"})
	if err != nil {
		t.Fatal(err)
	}
	if flags.Dir != "~/inherited" {
		t.Fatalf("inherited dir lost: %+v", flags)
	}
	// a ~user path cannot be resolved for another user
	if _, _, err := parseExecArgs([]string{"--dir", "~other/x", "id"}, execInherited{}); err == nil {
		t.Fatal("expected a rejection for a ~user path")
	}
}

// withStdin replaces os.Stdin for one call: a pipe is what a heredoc looks like
// to the CLI, and it is never a terminal.
func withStdin(t *testing.T, content string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Write from a goroutine: a pipe holds 64 KiB, and an oversize-stdin test
	// would deadlock waiting for a reader that has not started yet.
	go func() {
		_, _ = w.WriteString(content)
		_ = w.Close()
	}()
	prev := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = prev
		_ = r.Close()
	})
}

// TestRunExecScriptFromStdin: no command means "run this script", handed to a
// login shell of the target user, in the requested directory.
func TestRunExecScriptFromStdin(t *testing.T) {
	fake := newExecFakeServer(t, "ran\n")
	withStdin(t, "set -e\necho hi\n")

	stdout, stderr, err := runExecCLI(t, fake.server.URL, []string{"--user", "modern-go", "--dir", "~/ws/x"})
	if err != nil {
		t.Fatalf("exec: %v (stderr: %s)", err, stderr)
	}
	if stdout != "ran\n" {
		t.Fatalf("stdout = %q", stdout)
	}
	argvs := fake.argvs()
	if len(argvs) != 1 {
		t.Fatalf("requests = %v", argvs)
	}
	want := append(runuserPrefixDir("modern-go", `cd "$HOME"/'ws/x' && exec "$@"`), "bash", "-l")
	if !slices.Equal(argvs[0], want) {
		t.Fatalf("wire argv = %v, want %v", argvs[0], want)
	}
	if got := fake.stdin(); got != "set -e\necho hi\n" {
		t.Fatalf("stdin on the wire = %q", got)
	}
}

// TestRunExecStdinGoesToTheCommand: with a command, the same stdin is that
// command's input, not a script.
func TestRunExecStdinGoesToTheCommand(t *testing.T) {
	fake := newExecFakeServer(t, "3\n")
	withStdin(t, "a\nb\nc\n")

	if _, stderr, err := runExecCLI(t, fake.server.URL, []string{"wc", "-l"}); err != nil {
		t.Fatalf("exec: %v (stderr: %s)", err, stderr)
	}
	if got := fake.argvs(); !slices.Equal(got[0], []string{"wc", "-l"}) {
		t.Fatalf("wire argv = %v", got[0])
	}
	if got := fake.stdin(); got != "a\nb\nc\n" {
		t.Fatalf("stdin on the wire = %q", got)
	}
}

// TestRunExecNoCommandNoStdinFailsLocally: an empty pipe with no command must
// not become a silent no-op that exits 0.
func TestRunExecNoCommandNoStdinFailsLocally(t *testing.T) {
	fake := newExecFakeServer(t, "")
	withStdin(t, "")

	_, _, err := runExecCLI(t, fake.server.URL, nil)
	if err == nil {
		t.Fatal("expected a local error")
	}
	if !strings.Contains(err.Error(), "script on stdin") {
		t.Fatalf("error = %v", err)
	}
	if len(fake.argvs()) != 0 {
		t.Fatalf("nothing may be sent: %v", fake.argvs())
	}
}

// TestRunExecRejectsOversizeStdin keeps one request small.
func TestRunExecRejectsOversizeStdin(t *testing.T) {
	fake := newExecFakeServer(t, "")
	withStdin(t, strings.Repeat("x", client.MaxExecStdin+1))

	_, _, err := runExecCLI(t, fake.server.URL, nil)
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("error = %v", err)
	}
	if len(fake.argvs()) != 0 {
		t.Fatalf("nothing may be sent: %v", fake.argvs())
	}
}

// TestRunExecStdinNeedsAServerThatSupportsIt: an older server ignores the field,
// which would run the script nowhere; the client must say so.
func TestRunExecStdinNeedsAServerThatSupportsIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No X-Exec-Stdin header: exactly what a pre-stdin server returns.
		w.Header().Set("Content-Type", "application/x-ndjson")
		writeTestExecEvent(t, w, client.ExecEvent{Type: "exit"})
	}))
	t.Cleanup(srv.Close)
	withStdin(t, "echo hi\n")

	_, _, err := runExecCLI(t, srv.URL, nil)
	if err == nil || !strings.Contains(err.Error(), "ignored stdin") {
		t.Fatalf("error = %v", err)
	}
}

// TestPreviewExecScriptFromStdin: a dry run describes the shape and never reads
// stdin (it would swallow the script).
func TestPreviewExecScriptFromStdin(t *testing.T) {
	preview, err := PreviewExec([]string{"--user", "modern-go", "--dir", "~/ws/x", "exec"})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.ScriptFromStdin {
		t.Fatal("ScriptFromStdin = false")
	}
	want := append(runuserPrefixDir("modern-go", `cd "$HOME"/'ws/x' && exec "$@"`), "bash", "-l")
	if !slices.Equal(preview.Argv, want) {
		t.Fatalf("argv = %v, want %v", preview.Argv, want)
	}
}

// TestMain detaches the test binary from the ambient stdin: exec now reads a
// piped stdin, and an inherited pipe that never reaches EOF would block every
// unrelated test. Tests that need input install their own with withStdin.
func TestMain(m *testing.M) {
	if null, err := os.Open(os.DevNull); err == nil {
		prev := os.Stdin
		os.Stdin = null
		code := m.Run()
		os.Stdin = prev
		_ = null.Close()
		os.Exit(code)
	}
	os.Exit(m.Run())
}
