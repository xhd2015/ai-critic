package agentcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/xhd2015/ai-critic/client"
)

func TestRunInstall_Help(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := RunWithWriters(RemoteProfile(), []string{"install", "--help"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("help: %v", err)
	}
	got := stdout.String()
	if !strings.Contains(got, "Usage: remote-agent install <cmd>") {
		t.Fatalf("stdout=%q", got)
	}
	if !strings.Contains(got, "--dir DIR") {
		t.Fatalf("missing --dir: %q", got)
	}
	for _, env := range []string{"INSTALL_TO_DIR", "INSTALL_GOOS", "INSTALL_GOARCH"} {
		if !strings.Contains(got, env) {
			t.Fatalf("missing %s: %q", env, got)
		}
	}
}

func TestRunInstall_RequiresCmd(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := RunWithWriters(RemoteProfile(), []string{"install"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "install requires <cmd>") {
		t.Fatalf("err=%v", err)
	}
}

func TestRunInstall_NoCandidate(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/empty\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := RunWithWriters(RemoteProfile(), []string{"install", "missing", "--dir", dir}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), `no install candidate for "missing"`) {
		t.Fatalf("err=%v", err)
	}
	// First stderr line must be the discover marker (no silent scan).
	first := strings.Split(strings.TrimSpace(stderr.String()), "\n")[0]
	if !strings.HasPrefix(first, "[1/4] discover") {
		t.Fatalf("first stderr line=%q want [1/4] discover…\n%s", first, stderr.String())
	}
	if !strings.Contains(stderr.String(), "notice: scanning cmd/ and script/") {
		t.Fatalf("missing scan notice:\n%s", stderr.String())
	}
}

func TestFormatInstallBuildNotice(t *testing.T) {
	got := formatInstallBuildNotice("linux", "amd64", []string{"go", "build", "-o", "/tmp/x", "./cmd/local-agent"}, true)
	want := "GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o /tmp/x ./cmd/local-agent"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestResolveInstallTarget_Flags(t *testing.T) {
	goos, goarch, src, warn := resolveInstallTarget(client.New("http://127.0.0.1:1", ""), "linux", "arm64")
	if goos != "linux" || goarch != "arm64" || src != "flags" || warn != "" {
		t.Fatalf("goos=%s goarch=%s src=%s warn=%q", goos, goarch, src, warn)
	}
}

func TestPlanRemoteInstallDest_SystemPathFallsBack(t *testing.T) {
	dest := planRemoteInstallDest("jq", "/home/u", "/usr/bin/jq", "", "")
	if dest.Primary != "/home/u/.local/bin/jq" {
		t.Fatalf("primary=%s", dest.Primary)
	}
	if dest.SystemWarning == "" || !strings.Contains(dest.SystemWarning, "/usr/bin/jq") {
		t.Fatalf("warning=%q", dest.SystemWarning)
	}
}

// TestPlanRemoteInstallDest_AlwaysLocalBin: the destination is the user's own
// ~/.local/bin whatever is already on their PATH — that existing copy becomes an
// extra the same build is also written to.
func TestPlanRemoteInstallDest_AlwaysLocalBin(t *testing.T) {
	dest := planRemoteInstallDest("wrk", "/home/u", "/home/u/go/bin/wrk", "/home/u/go/bin", "/home/u/go")
	if dest.Primary != "/home/u/.local/bin/wrk" {
		t.Fatalf("primary=%+v", dest.Primary)
	}
	if dest.SystemWarning != "" {
		t.Fatalf("a copy under home is not a system path: %q", dest.SystemWarning)
	}
	want := map[string]bool{"/home/u/go/bin/wrk": true}
	if len(dest.Extras) == 0 || !want[dest.Extras[0]] {
		t.Fatalf("extras=%v", dest.Extras)
	}
	// A copy already in ~/.local/bin is not its own extra.
	same := planRemoteInstallDest("wrk", "/home/u", "/home/u/.local/bin/wrk", "", "")
	if len(same.Extras) != 0 {
		t.Fatalf("extras=%v", same.Extras)
	}
}

func TestFilterExistingExtras(t *testing.T) {
	dest := remoteInstallDest{
		Primary: "/home/u/go/bin/wrk",
		Extras:  []string{"/home/u/.local/bin/wrk", "/home/u/go/bin/wrk"},
	}
	out, err := filterExistingExtras(dest, func(p string) (bool, error) {
		return p == "/home/u/.local/bin/wrk", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Extras) != 1 || out.Extras[0] != "/home/u/.local/bin/wrk" {
		t.Fatalf("extras=%v", out.Extras)
	}
}

func TestCollectStagingBinary_RequiresNamed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err := collectStagingBinary(dir, "wrk")
	if err == nil || !strings.Contains(err.Error(), "INSTALL_TO_DIR") {
		t.Fatalf("err=%v", err)
	}
}

func TestCollectStagingBinary_NamedAndExtra(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "wrk"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra"), []byte("y"), 0o755); err != nil {
		t.Fatal(err)
	}
	built, extras, err := collectStagingBinary(dir, "wrk")
	if err != nil {
		t.Fatal(err)
	}
	if built != filepath.Join(dir, "wrk") {
		t.Fatalf("built=%s", built)
	}
	if len(extras) != 1 || extras[0] != "extra" {
		t.Fatalf("extras=%v", extras)
	}
}

func TestRemotePathUnderHome(t *testing.T) {
	if !remotePathUnderHome("/home/u/.local/bin/wrk", "/home/u") {
		t.Fatal("expected under home")
	}
	if remotePathUnderHome("/usr/bin/wrk", "/home/u") {
		t.Fatal("system path")
	}
}

func TestDestWritesLocalBin(t *testing.T) {
	if !destWritesLocalBin(remoteInstallDest{Primary: "/home/u/.local/bin/wrk"}, "/home/u") {
		t.Fatal("primary local bin")
	}
	if destWritesLocalBin(remoteInstallDest{Primary: "/home/u/go/bin/wrk"}, "/home/u") {
		t.Fatal("gopath is not local bin")
	}
}

// installExecStub answers /api/exec with a fixed stdout and exit code, recording
// every argv and stdin so a test can assert what the actor asked the pod to do.
type installExecStub struct {
	server *httptest.Server

	mu       sync.Mutex
	argv     [][]string
	stdin    [][]byte
	stdout   string
	exitCode int
}

func newInstallExecStub(t *testing.T, stdout string, exitCode int) *installExecStub {
	t.Helper()
	stub := &installExecStub{stdout: stdout, exitCode: exitCode}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/exec" {
			http.NotFound(w, r)
			return
		}
		var req client.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode exec request: %v", err)
			return
		}
		stub.mu.Lock()
		stub.argv = append(stub.argv, req.Argv)
		if req.Stdin != nil {
			stub.stdin = append(stub.stdin, req.Stdin)
		}
		stub.mu.Unlock()

		w.Header().Set("Content-Type", "application/x-ndjson")
		if req.Stdin != nil {
			w.Header().Set("X-Exec-Stdin", strconv.Itoa(len(req.Stdin)))
		}
		if stub.stdout != "" {
			writeTestExecEvent(t, w, client.ExecEvent{Type: "stdout", Data: stub.stdout})
		}
		writeTestExecEvent(t, w, client.ExecEvent{Type: "exit", Code: stub.exitCode})
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *installExecStub) lastArgv() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.argv) == 0 {
		return nil
	}
	return s.argv[len(s.argv)-1]
}

// TestInstallActorWrapsUser: root and a named user are the same code path; the
// runuser wrapper is the only difference.
func TestInstallActorWrapsUser(t *testing.T) {
	root := execInstallRemote{cli: client.New("http://127.0.0.1:1", ""), user: ""}
	got := scriptArgv(root.user, "true")
	if len(got) != 3 || got[0] != "/bin/sh" || got[1] != "-c" {
		t.Fatalf("root script argv = %v", got)
	}
	named := scriptArgv("codelens-dev", "true")
	want := []string{"/sbin/runuser", "-u", "codelens-dev", "--", "/bin/sh", "-c", "true"}
	if strings.Join(named, "|") != strings.Join(want, "|") {
		t.Fatalf("named script argv = %v, want %v", named, want)
	}

	logRoot := loginArgv("", "bash", "go", "env")
	if logRoot[0] != "bash" || logRoot[1] != "-lc" {
		t.Fatalf("root login argv = %v", logRoot)
	}
	logNamed := loginArgv("modern-go", "bash", "go", "env")
	if logNamed[0] != "/sbin/runuser" || logNamed[3] != "--" || logNamed[4] != "bash" || logNamed[5] != "-lc" {
		t.Fatalf("named login argv = %v", logNamed)
	}
}

// TestInstallActorRunsAsUser: Home, check, read and write all go through one
// script channel, wrapped when a user is named — and the home comes from that
// user's own shell, not from the server's file API.
func TestInstallActorRunsAsUser(t *testing.T) {
	stub := newInstallExecStub(t, "/home/codelens-dev\n", 0)
	actor := execInstallRemote{cli: client.New(stub.server.URL, ""), user: "codelens-dev"}

	home, err := actor.Home()
	if err != nil {
		t.Fatal(err)
	}
	if home != "/home/codelens-dev" {
		t.Fatalf("home = %q", home)
	}
	argv := stub.lastArgv()
	if len(argv) < 6 || argv[0] != "/sbin/runuser" || argv[2] != "codelens-dev" || argv[4] != "/bin/sh" {
		t.Fatalf("home argv = %v", argv)
	}

	if _, err := actor.CheckExists("/home/codelens-dev/.bashrc"); err != nil {
		t.Fatal(err)
	}
	argv = stub.lastArgv()
	if argv[len(argv)-1] != "test -f '/home/codelens-dev/.bashrc'" {
		t.Fatalf("check argv = %v", argv)
	}

	if err := actor.WriteFile("/home/codelens-dev/.bashrc", []byte("x\n")); err != nil {
		t.Fatal(err)
	}
	if len(stub.stdin) == 0 || string(stub.stdin[len(stub.stdin)-1]) != "x\n" {
		t.Fatalf("stdin = %q", stub.stdin)
	}
	if argv = stub.lastArgv(); argv[len(argv)-1] != "cat > '/home/codelens-dev/.bashrc'" {
		t.Fatalf("write argv = %v", argv)
	}
}

// TestInstallActorMissingFile: exit 3 is "not there", anything else is broken.
func TestInstallActorMissingFile(t *testing.T) {
	missing := newInstallExecStub(t, "", 3)
	actor := execInstallRemote{cli: client.New(missing.server.URL, "")}
	if data, exists, err := actor.ReadFile("/home/u/.bashrc"); err != nil || exists || data != nil {
		t.Fatalf("missing: data=%q exists=%v err=%v", data, exists, err)
	}

	broken := newInstallExecStub(t, "", 1)
	actor = execInstallRemote{cli: client.New(broken.server.URL, "")}
	if _, _, err := actor.ReadFile("/home/u/.bashrc"); err == nil {
		t.Fatal("a broken read must be an error, not missing")
	}
}

// TestInstallActorCheckExistsDistinguishesNoFromBroken: a non-zero test is "no";
// a transport failure is still an error.
func TestInstallActorCheckExistsNo(t *testing.T) {
	stub := newInstallExecStub(t, "", 1)
	actor := execInstallRemote{cli: client.New(stub.server.URL, "")}
	exists, err := actor.CheckExists("/home/u/nope")
	if err != nil || exists {
		t.Fatalf("exists=%v err=%v", exists, err)
	}

	down := execInstallRemote{cli: client.New("http://127.0.0.1:1", "")}
	if _, err := down.CheckExists("/home/u/nope"); err == nil {
		t.Fatal("an unreachable server must be an error")
	}
}

// TestInstallUploadScript: one script makes the directory, puts the file there
// as whoever runs it, and removes the staged copy.
func TestInstallUploadScript(t *testing.T) {
	got := installUploadScript("/tmp/remote-agent-install-1", "/home/codelens-dev/.local/bin/marcus")
	for _, want := range []string{
		"mkdir -p '/home/codelens-dev/.local/bin'",
		"install -m 0755 '/tmp/remote-agent-install-1' '/home/codelens-dev/.local/bin/marcus'",
		"rm -f '/tmp/remote-agent-install-1'",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("script missing %q:\n%s", want, got)
		}
	}
}

// fakeInstallRemote is an in-memory actor for the rc-patching path: files live
// in a map keyed by absolute path.
type fakeInstallRemote struct {
	home  string
	files map[string]string
	wrote []string
}

func (f *fakeInstallRemote) Home() (string, error)              { return f.home, nil }
func (f *fakeInstallRemote) LookCommand(string) (string, error) { return "", nil }
func (f *fakeInstallRemote) GoEnv(string) (string, error)       { return "", nil }
func (f *fakeInstallRemote) CheckExists(p string) (bool, error) {
	_, ok := f.files[p]
	return ok, nil
}
func (f *fakeInstallRemote) UploadExec(string, string) error { return nil }
func (f *fakeInstallRemote) ReadFile(p string) ([]byte, bool, error) {
	v, ok := f.files[p]
	return []byte(v), ok, nil
}
func (f *fakeInstallRemote) WriteFile(p string, data []byte) error {
	f.files[p] = string(data)
	f.wrote = append(f.wrote, p)
	return nil
}

// TestInstallHelpDocumentsUser: --user is part of the contract, and the help
// says what this command is not.
func TestInstallHelpDocumentsUser(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := RunWithWriters(RemoteProfile(), []string{"install", "--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	got := stdout.String()
	for _, want := range []string{
		"Usage: remote-agent install <cmd> [--dir DIR] [--user NAME] [options]",
		"--user NAME",
		"Not a package manager",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("help missing %q:\n%s", want, got)
		}
	}
}

// TestUserFlagIsAllowedForInstallOnly: --user before the command is now for
// exec and install; another command still refuses it.
func TestUserFlagIsAllowedForInstallOnly(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := RunWithWriters(RemoteProfile(), []string{"--user", "modern-go", "ping"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "only supported for the exec and install") {
		t.Fatalf("err = %v", err)
	}
}

// TestEnsureRemoteLocalBinPATHPatchesTheUsersRC: the rc files that get the
// checker block are the user's own, and a second run finds the block and leaves
// the file alone.
func TestEnsureRemoteLocalBinPATHPatchesTheUsersRC(t *testing.T) {
	fr := &fakeInstallRemote{home: "/home/codelens-dev", files: map[string]string{}}
	var stdout, stderr bytes.Buffer
	if err := ensureRemoteLocalBinPATH(fr, fr.home, false, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".bash_profile", ".bashrc", ".zshrc"} {
		p := "/home/codelens-dev/" + name
		body, ok := fr.files[p]
		if !ok {
			t.Fatalf("%s was not written; wrote %v", p, fr.wrote)
		}
		if !strings.Contains(body, "BEGIN ~/.local/bin checker") {
			t.Fatalf("%s has no checker block: %q", p, body)
		}
	}
	if len(fr.files) != 3 {
		t.Fatalf("only the three files that are created may appear: %v", fr.files)
	}

	// Second run: unchanged, nothing written.
	before := len(fr.wrote)
	stdout.Reset()
	stderr.Reset()
	if err := ensureRemoteLocalBinPATH(fr, fr.home, false, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if len(fr.wrote) != before {
		t.Fatalf("a adulthood rewrote %d files on the second run", len(fr.wrote)-before)
	}
}

// TestInstallUserFlagParsing: --user after the command and the global --user
// both name the pod user; an empty or malformed name is not a user name.
func TestInstallUserFlagParsing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/empty\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	err := RunWithWriters(RemoteProfile(), []string{"install", "missing", "--dir", dir, "--user", "bad name"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "invalid --user") {
		t.Fatalf("err = %v", err)
	}
}
