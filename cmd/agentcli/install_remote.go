package agentcli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/client"
	shelllocalbin "github.com/xhd2015/dot-pkgs/go-pkgs/shell/localbin"
)

type installRemote interface {
	Home() (string, error)
	LookCommand(name string) (string, error)
	GoEnv(name string) (string, error)
	CheckExists(remotePath string) (bool, error)
	UploadExec(localPath, remotePath string) error
	ReadFile(remotePath string) (data []byte, exists bool, err error)
	WriteFile(remotePath string, data []byte) error
}

// execInstallRemote is the one implementation: every remote operation is a
// command on the pod, run as user: "" is the server's own user, so root and a
// named user are one code path with a single wrapper between them.
//
// It deliberately avoids the file APIs (GetHome / CheckPath / UploadFile):
// those write as the server process. A file has to be written by the user who
// will own it, and a shell is the only way to become that user.
type execInstallRemote struct {
	cli  *client.Client
	user string
}

// scriptArgv is argv for a POSIX shell script, run as user when one was named.
// No login shell: a profile may print, and this output is captured.
func scriptArgv(user, script string) []string {
	argv := []string{"/bin/sh", "-c", script}
	if user == "" {
		return argv
	}
	return append([]string{"/sbin/runuser", "-u", user, "--"}, argv...)
}

// loginArgv is argv for a command that needs the user's login environment
// (PATH, toolchains): the runuser wrapper supplies one for a named user, and
// root gets the same shell directly.
func loginArgv(user, shell string, argv ...string) []string {
	if user != "" {
		return wrapRunuserShellArgv(user, shell, argv)
	}
	return append([]string{shell, "-lc", runuserLoginShell, "_"}, argv...)
}

// installExitError is a command that ran and failed. It keeps the exit code so a
// probe can tell "no" from "broken".
type installExitError struct {
	code int
	msg  string
}

func (e *installExitError) Error() string { return e.msg }

// run executes argv on the pod, collecting stdout. A non-zero exit is an
// installExitError; err itself is reserved for the transport.
func (r execInstallRemote) run(argv []string, stdin []byte) (string, error) {
	var outBuf, errBuf bytes.Buffer
	code, err := r.cli.Exec(client.ExecRequest{Argv: argv, Stdin: stdin}, func(ev client.ExecEvent) {
		switch ev.Type {
		case "stdout":
			outBuf.WriteString(ev.Data)
		case "stderr":
			errBuf.WriteString(ev.Data)
		}
	})
	if err != nil {
		return "", err
	}
	if code != 0 {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = fmt.Sprintf("exit %d", code)
		}
		return outBuf.String(), &installExitError{code: code, msg: msg}
	}
	return outBuf.String(), nil
}

// script runs one shell script on the pod as the actor's user.
func (r execInstallRemote) script(script string, stdin []byte) (string, error) {
	return r.run(scriptArgv(r.user, script), stdin)
}

// login runs argv in a login shell as the actor's user.
func (r execInstallRemote) login(argv ...string) (string, error) {
	return r.run(loginArgv(r.user, "bash", argv...), nil)
}

func (r execInstallRemote) Home() (string, error) {
	out, err := r.script(`printf %s "$HOME"`, nil)
	if err != nil {
		return "", fmt.Errorf("read remote HOME: %w", err)
	}
	home := strings.TrimRight(strings.TrimSpace(out), "/")
	if home == "" {
		return "", fmt.Errorf("remote HOME is empty")
	}
	return home, nil
}

func (r execInstallRemote) LookCommand(name string) (string, error) {
	for _, shell := range []string{"bash", "zsh"} {
		out, err := r.run(loginArgv(r.user, shell, "sh", "-c", "command -v "+shellSingleQuote(name)), nil)
		if err != nil {
			continue // not on this shell's PATH
		}
		if p := strings.TrimSpace(out); p != "" {
			return p, nil
		}
	}
	return "", nil
}

func (r execInstallRemote) GoEnv(name string) (string, error) {
	for _, shell := range []string{"bash", "zsh"} {
		out, err := r.run(loginArgv(r.user, shell, "go", "env", name), nil)
		if err != nil {
			continue
		}
		return strings.TrimSpace(out), nil
	}
	return "", nil
}

func (r execInstallRemote) CheckExists(remotePath string) (bool, error) {
	_, err := r.script("test -f "+shellSingleQuote(remotePath), nil)
	if err == nil {
		return true, nil
	}
	if _, isExit := err.(*installExitError); isExit {
		return false, nil
	}
	return false, err
}

// ReadFile answers exists=false for a missing path; any other failure
// is an error. The script uses exit 3 for "missing", so the two cannot be
// confused with a broken shell or a permission problem.
func (r execInstallRemote) ReadFile(remotePath string) ([]byte, bool, error) {
	q := shellSingleQuote(remotePath)
	out, err := r.script(fmt.Sprintf("if [ ! -f %s ]; then exit 3; fi\ncat %s", q, q), nil)
	if err != nil {
		if ee, ok := err.(*installExitError); ok && ee.code == 3 {
			return nil, false, nil
		}
		return nil, false, err
	}
	return []byte(out), true, nil
}

func (r execInstallRemote) WriteFile(remotePath string, data []byte) error {
	_, err := r.script("cat > "+shellSingleQuote(remotePath), data)
	return err
}

// UploadExec stages the binary next to its destination and lets the user it
// belongs to put it in place: `install -m 0755` creates a new file, so ownership
// is right without a chown. The staging file lives in the user's own directory
// (not /tmp, whose sticky bit would forbid that user to remove a file uploaded
// by the server), and the streamed upload keeps its progress bar.
func (r execInstallRemote) UploadExec(localPath, dest string) error {
	q := shellSingleQuote
	dir := path.Dir(dest)
	if _, err := r.script("mkdir -p "+q(dir), nil); err != nil {
		return err
	}
	tmp := path.Join(dir, fmt.Sprintf(".%s.incoming-%d-%d", path.Base(dest), os.Getpid(), time.Now().UnixNano()))
	if _, err := r.cli.UploadFile(localPath, tmp, client.UploadOptions{}, printUploadProgress); err != nil {
		return err
	}
	if _, err := r.script(installUploadScript(tmp, dest), nil); err != nil {
		// Do not leave the staged copy behind on failure.
		_, _ = r.script("rm -f "+q(tmp), nil)
		return err
	}
	return nil
}

// installUploadScript moves the staged binary into place as whoever runs it: a
// fresh file by `install`, so the owner is the user doing the install, and the
// destination directory created for them likewise.
func installUploadScript(tmp, dest string) string {
	q := shellSingleQuote
	return fmt.Sprintf(
		"set -e\ninstall -m 0755 %s %s\nrm -f %s",
		q(tmp), q(dest), q(tmp),
	)
}

type remoteInstallDest struct {
	Primary       string
	Extras        []string
	SystemWarning string
}

// planRemoteInstallDest puts every install in the user's own ~/.local/bin. A
// copy that is already on the user's PATH (a go/bin binary, say) becomes
// an extra the same build is also written to, so nothing stale shadows it.
func planRemoteInstallDest(binName, home, lookPath, gobin, gopath string) remoteInstallDest {
	localBin := path.Join(home, ".local", "bin", binName)
	var extras []string
	addExtra := func(p string) {
		if p == "" || p == localBin || !remotePathUnderHome(p, home) {
			return
		}
		for _, e := range extras {
			if e == p {
				return
			}
		}
		extras = append(extras, p)
	}

	dest := remoteInstallDest{Primary: localBin}
	if lookPath != "" {
		if remotePathUnderHome(lookPath, home) {
			addExtra(lookPath)
		} else {
			dest.SystemWarning = fmt.Sprintf("remote LookPath is %s; not overwriting a system path", lookPath)
		}
	}
	if gobin = strings.TrimSpace(gobin); gobin != "" {
		addExtra(path.Join(gobin, binName))
	}
	if gopath = strings.TrimSpace(gopath); gopath != "" {
		if i := strings.IndexByte(gopath, ':'); i >= 0 {
			gopath = gopath[:i]
		}
		addExtra(path.Join(gopath, "bin", binName))
	}

	// Extras are "existing copies"; the caller CheckExists-filters them.
	dest.Extras = extras
	return dest
}

func filterExistingExtras(dest remoteInstallDest, exists func(string) (bool, error)) (remoteInstallDest, error) {
	var kept []string
	for _, p := range dest.Extras {
		if p == dest.Primary {
			continue
		}
		ok, err := exists(p)
		if err != nil {
			return dest, err
		}
		if ok {
			kept = append(kept, p)
		}
	}
	dest.Extras = kept
	return dest, nil
}

func remotePathUnderHome(p, home string) bool {
	p = path.Clean(p)
	home = path.Clean(home)
	if p == home {
		return true
	}
	return strings.HasPrefix(p, home+"/")
}

func destWritesLocalBin(dest remoteInstallDest, home string) bool {
	localDir := path.Join(home, ".local", "bin")
	if path.Dir(dest.Primary) == localDir {
		return true
	}
	for _, e := range dest.Extras {
		if path.Dir(e) == localDir {
			return true
		}
	}
	return false
}

func ensureRemoteLocalBinPATH(r installRemote, home string, dryRun bool, stdout, stderr io.Writer) error {
	createFiles := []string{
		path.Join(home, ".bash_profile"),
		path.Join(home, ".bashrc"),
		path.Join(home, ".zshrc"),
	}
	existOnly := []string{
		path.Join(home, ".zprofile"),
		path.Join(home, ".profile"),
	}
	canonical := shelllocalbin.CheckerBlock()
	var updated []string
	for _, f := range createFiles {
		action, err := patchRemoteRC(r, f, canonical, true, dryRun)
		if err != nil {
			fmt.Fprintf(stderr, "warning: could not update %s: %v\n", f, err)
			continue
		}
		printRemoteRC(stdout, stderr, f, action, dryRun)
		if action == "created" || action == "appended" || action == "replaced" {
			updated = append(updated, f)
		}
	}
	for _, f := range existOnly {
		exists, err := r.CheckExists(f)
		if err != nil || !exists {
			continue
		}
		action, err := patchRemoteRC(r, f, canonical, false, dryRun)
		if err != nil {
			fmt.Fprintf(stderr, "warning: could not update %s: %v\n", f, err)
			continue
		}
		printRemoteRC(stdout, stderr, f, action, dryRun)
		if action == "created" || action == "appended" || action == "replaced" {
			updated = append(updated, f)
		}
	}
	if dryRun {
		return nil
	}
	if len(updated) > 0 {
		names := make([]string, len(updated))
		for i, f := range updated {
			names[i] = "~/" + path.Base(f)
		}
		fmt.Fprintf(stderr, "Added ~/.local/bin to PATH in %s\n", strings.Join(names, ", "))
		return nil
	}
	fmt.Fprintf(stderr, "PATH already includes ~/.local/bin\n")
	return nil
}

func printRemoteRC(stdout, stderr io.Writer, remotePath, action string, dryRun bool) {
	name := "~/" + path.Base(remotePath)
	if !dryRun {
		return
	}
	_ = stdout
	switch action {
	case "created":
		fmt.Fprintf(stderr, "would: create %s (PATH checker)\n", name)
	case "appended":
		fmt.Fprintf(stderr, "would: append %s (PATH checker)\n", name)
	case "replaced":
		fmt.Fprintf(stderr, "would: replace %s (PATH checker)\n", name)
	case "unchanged":
		fmt.Fprintf(stderr, "skip: %s (PATH checker already present)\n", name)
	}
}

func patchRemoteRC(r installRemote, remotePath, canonical string, create, dryRun bool) (action string, err error) {
	data, exists, err := r.ReadFile(remotePath)
	if err != nil {
		return "", err
	}
	if !exists {
		if !create {
			return "skipped_missing", nil
		}
		if dryRun {
			return "created", nil
		}
		if err := r.WriteFile(remotePath, []byte(canonical)); err != nil {
			return "", err
		}
		return "created", nil
	}
	newContent, action, _ := shelllocalbin.ApplyChecker(string(data), canonical)
	if action == "unchanged" || dryRun {
		return action, nil
	}
	if err := r.WriteFile(remotePath, []byte(newContent)); err != nil {
		return "", err
	}
	return action, nil
}
