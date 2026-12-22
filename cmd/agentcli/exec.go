package agentcli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/server/tmpcred"
	ptyclient "github.com/xhd2015/dot-pkgs/go-pkgs/shell/ptywrap/client"
	lessflags "github.com/xhd2015/less-flags"
)

const execHelp = `Usage: remote-agent exec [OPTIONS] <BINARY> [ARGS...]

Run a subprocess on the server. In non-interactive mode, stdout and stderr
are streamed back to this machine as they are produced; the client's exit
code mirrors the remote exit code.

When stdin/stdout are attached to an interactive terminal, 'exec' switches
to a PTY-backed mode so the remote process can receive live user input.

Arguments after the command are forwarded verbatim, so 'exec ls -la /tmp'
needs no separator. A leading '--' is accepted and ignored.

Options (must come before the command):
  --tunnel NAME                  run the command on a peer registered on the
                                 server's Tunnel Service instead of on the
                                 server itself (cannot be combined with --server
                                 or --token; an --alias may record a tunnel, and
                                 an explicit --tunnel must match it). --user
                                 needs a peer registered as root (or as an
                                 account allowed to act for others); a peer
                                 registered as an ordinary user serves only that
                                 user. --with-tmp-credential is not supported.
  --user NAME                    run as that remote user through a login shell.
                                 The argv is forwarded element-for-element
                                 (/sbin/runuser -u NAME -- bash -lc
                                 'cd "$HOME" && exec "$@"' _ <argv...>), so
                                 quotes and spaces survive. A script must be
                                 wrapped explicitly: --user NAME ... exec --
                                 bash -lc '<script>'.
  --dir DIR                      working directory for the command: "~/..." is
                                 relative to the target user's home, an absolute
                                 path is used as-is, and a relative path is
                                 taken from that home. Default: the user's home
                                 with --user, the server's directory without.
  --with-tmp-credential L:R      lend local file L to the remote path R for the
                                 duration of this command only (repeatable). Use
                                 it instead of copying a secret to the pod.
                                 R may be absolute, "~/..." or relative to the
                                 target user's home. The file is created fresh
                                 (never overwriting an existing path) and is
                                 removed when the command ends, the client
                                 disconnects, or the server restarts.
  -h, --help

The same two flags are also accepted before the subcommand
('remote-agent --user NAME exec ...'); flags given after 'exec' win.

A command-less exec runs the script that arrives on stdin, so a multi-line
script needs no local quoting at all (indent the heredoc body freely, the shell
does not):

remote-agent exec --user me --dir '~/ws/x' <<'EOF'
set -e
go vet ./...
go test ./...
EOF

Examples:
  remote-agent exec ls -la /tmp
  remote-agent exec sh -c 'echo hi; sleep 1'
  remote-agent exec -- sh -c 'echo hi; sleep 1'
  remote-agent exec --user codelens-dev --dir '~/repos/x' go build ./...
  remote-agent exec --with-tmp-credential ~/.npmrc:~/.npmrc npm publish
`

// execInherited carries the exec flags already parsed at the top level.
type execInherited struct {
	User        string
	Credentials []string
	Dir         string
	// Tunnel names a peer registered on the server's Tunnel Service. Empty
	// means a direct server exec.
	Tunnel string
	// TunnelAlias names the alias that recorded Tunnel, "" when --tunnel named
	// it directly. An interactive session cannot go through a tunnel, and an
	// alias is a user asking for that server rather than for a tunnel, so it
	// falls back to a direct session with a note; an explicit --tunnel refuses.
	TunnelAlias string
}

type execFlags struct {
	User        string
	Credentials []string
	Dir         string
}

// isExecFlagToken reports whether s starts a known exec-level flag (or the
// conventional "--" separator). Anything else means the command has begun.
func isExecFlagToken(s string) bool {
	if s == "--" {
		return true
	}
	for _, name := range []string{"--user", "--with-tmp-credential", "--dir"} {
		if s == name || strings.HasPrefix(s, name+"=") {
			return true
		}
	}
	return false
}

// parseExecArgs applies the exec-level flags on top of the inherited ones.
// Exec-level values replace inherited ones. When the first token is not one of
// our flags the whole argument list is the remote command (historical
// behaviour: 'exec ls -la' and 'exec --version' are forwarded untouched).
func parseExecArgs(args []string, inh execInherited) (execFlags, []string, error) {
	flags := execFlags{User: inh.User, Credentials: append([]string(nil), inh.Credentials...), Dir: inh.Dir}
	if len(args) == 0 || !isExecFlagToken(args[0]) {
		return flags, args, nil
	}

	var user, dir string
	var creds []string
	rest, err := lessflags.
		String("--user", &user).
		StringSlice("--with-tmp-credential", &creds).
		String("--dir", &dir).
		StopOnFirstArg().
		Parse(args)
	if err != nil {
		return execFlags{}, nil, err
	}
	if user != "" {
		flags.User = user
	}
	if len(creds) > 0 {
		flags.Credentials = creds
	}
	if dir != "" {
		if err := validateExecDir(dir); err != nil {
			return execFlags{}, nil, err
		}
		flags.Dir = dir
	}
	return flags, rest, nil
}

// validateExecDir rejects a "~user/..." path: the wrapper can only expand "~"
// against the home of the user it already switched to.
func validateExecDir(dir string) error {
	if strings.HasPrefix(dir, "~") && dir != "~" && !strings.HasPrefix(dir, "~/") {
		return fmt.Errorf("--dir %q: only ~/, an absolute path, or a path relative to the user's home is supported", dir)
	}
	return nil
}

// dirShellFragment renders --dir for the shell wrapper. `~` is bound to the home
// of the user the wrapper has already switched to, so the client never needs to
// know that path: "~/x" becomes "$HOME"/x.
func dirShellFragment(dir string) string {
	switch {
	case dir == "~":
		return `"$HOME"`
	case strings.HasPrefix(dir, "~/"):
		return `"$HOME"/` + shellSingleQuote(dir[2:])
	case strings.HasPrefix(dir, "/"):
		return shellSingleQuote(dir)
	default:
		return `"$HOME"/` + shellSingleQuote(dir)
	}
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// execLoginShell is the script the wrapper hands to `bash -lc`: start in the
// requested directory, then exec the argv that follows untouched.
func execLoginShell(dir string) string {
	if dir == "" {
		return runuserLoginShell
	}
	return "cd " + dirShellFragment(dir) + ` && exec "$@"`
}

// runuserLoginShell is the inner shell wrapper that carries argv across the
// privilege boundary without re-parsing it.
//
// runuser has two mutually exclusive shapes. `-c '<string>'` (the su-compatible
// one) takes ONE string, so forwarding argv forced a strings.Join that destroyed
// every argument boundary: `sh -c 'cd /tmp && pwd'` arrived as three tokens, the
// outer login shell claimed the `&&`, and quoted or space-bearing arguments were
// flattened. `-u <user> -- <command>` execs the command directly, so boundaries
// survive.
//
// `-u` cannot carry `-l` (runuser rejects the combination), which is why the
// login shell moves here, into bash. Each piece is load-bearing:
//
//   - `-l` applies ~/.profile. Without it a user's toolchain is lost; codelens-dev
//     would resolve go1.24 from the root PATH instead of ~/toolchains/go1.19.
//   - `cd "$HOME"` restores the working directory. `-c` used to start in the
//     target user's home; `-u` inherits the caller's, which is /root and is not
//     writable by an unprivileged pod user.
//   - `exec "$@"` hands the remaining argv back verbatim; nothing is re-parsed,
//     so quotes, spaces, `$` and globs reach the command untouched.
//   - `_` occupies $0 so the real first argument is $1.
const runuserLoginShell = `cd "$HOME" && exec "$@"`

// wrapRunuserArgv runs the command as another user through a login shell so
// the target user's ~/.profile applies, forwarding argv element-for-element.
func wrapRunuserArgv(user string, argv []string) []string {
	return wrapRunuserArgvIn(user, "", argv)
}

// wrapRunuserArgvIn runs the command as user, starting in dir ("" = the user's
// home, which is where the wrapper always started before --dir existed).
func wrapRunuserArgvIn(user, dir string, argv []string) []string {
	wrapped := []string{"/sbin/runuser", "-u", user, "--", "bash", "-lc", execLoginShell(dir), "_"}
	return append(wrapped, argv...)
}

// wrapRunuserShellArgv is the same wrapper with a chosen login shell, for the
// probes that try one shell and then another (bash, zsh) to find a toolchain.
func wrapRunuserShellArgv(user, shell string, argv []string) []string {
	wrapped := []string{"/sbin/runuser", "-u", user, "--", shell, "-lc", runuserLoginShell, "_"}
	return append(wrapped, argv...)
}

// wrapDirArgv applies --dir without --user: the server runs the command as
// itself, so the directory has to come from a shell wrapper here.
func wrapDirArgv(dir string, argv []string) []string {
	if dir == "" {
		return argv
	}
	wrapped := []string{"/bin/bash", "-lc", execLoginShell(dir), "_"}
	return append(wrapped, argv...)
}

// wrapExecArgv picks the right wrapper for the flags that were given.
func wrapExecArgv(flags execFlags, argv []string) []string {
	if flags.User != "" {
		return wrapRunuserArgvIn(flags.User, flags.Dir, argv)
	}
	return wrapDirArgv(flags.Dir, argv)
}

// buildTmpCredentials reads every local:remote pair and obfuscates the bytes.
func buildTmpCredentials(pairs []string) ([]client.ExecTmpCredential, error) {
	out := make([]client.ExecTmpCredential, 0, len(pairs))
	for _, pair := range pairs {
		local, remote, ok := strings.Cut(pair, ":")
		if !ok {
			return nil, fmt.Errorf("--with-tmp-credential %q: want LOCAL:REMOTE", pair)
		}
		local = strings.TrimSpace(local)
		remote = strings.TrimSpace(remote)
		if local == "" || remote == "" {
			return nil, fmt.Errorf("--with-tmp-credential %q: LOCAL and REMOTE must both be non-empty", pair)
		}
		info, err := os.Stat(local)
		if err != nil {
			return nil, fmt.Errorf("--with-tmp-credential %q: %w", pair, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("--with-tmp-credential %q: %s is not a regular file", pair, local)
		}
		if info.Size() > tmpcred.MaxFileSize {
			return nil, fmt.Errorf("--with-tmp-credential %q: %d bytes exceeds the %d byte limit", pair, info.Size(), tmpcred.MaxFileSize)
		}
		data, err := os.ReadFile(local)
		if err != nil {
			return nil, fmt.Errorf("--with-tmp-credential %q: %w", pair, err)
		}
		out = append(out, client.ExecTmpCredential{
			Path: remote,
			Data: tmpcred.Obfuscate(data),
			Mode: tmpcred.OnlyMode,
		})
	}
	return out, nil
}

// scriptShellArgv is what a command-less `exec` runs: a login shell reading the
// script from stdin.
var scriptShellArgv = []string{"bash", "-l"}

// readExecStdin reads a piped stdin, so a script can be handed over without any
// local quoting. A terminal is never read (that would hang waiting for EOF);
// with no command the input has to be non-empty, or nothing would run.
func readExecStdin(scriptMode bool) ([]byte, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		if scriptMode {
			return nil, fmt.Errorf("exec requires <BINARY> [ARGS...], or a script on stdin: " +
				"exec <<'EOF' … EOF; see 'remote-agent exec --help'")
		}
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, client.MaxExecStdin+1))
	if err != nil {
		return nil, fmt.Errorf("read stdin: %w", err)
	}
	if len(data) > client.MaxExecStdin {
		return nil, fmt.Errorf("stdin is larger than %d MiB; run the file on the server instead", client.MaxExecStdin>>20)
	}
	if len(data) == 0 {
		if scriptMode {
			return nil, fmt.Errorf("exec requires <BINARY> [ARGS...], or a script on stdin: " +
				"exec <<'EOF' … EOF; see 'remote-agent exec --help'")
		}
		return nil, nil
	}
	return data, nil
}

// runExec is the client-side implementation of 'remote-agent exec'.
//
// Arguments after the command are forwarded verbatim, so users can pass flags
// of their own ('remote-agent exec ls -la'). Only a leading '--' and the
// documented exec flags are interpreted client-side.
func runExec(resolve func() (*client.Client, error), args []string, inh execInherited) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Print(execHelp)
		return nil
	}

	flags, rest, err := parseExecArgs(args, inh)
	if err != nil {
		return err
	}
	rest = stripLeadingDashDash(rest)
	scriptMode := len(rest) == 0

	// A piped stdin becomes the command's input. With no command at all the
	// script itself is the command, run by a login shell of the target user.
	stdinBytes, err := readExecStdin(scriptMode)
	if err != nil {
		return err
	}
	if scriptMode {
		rest = scriptShellArgv
	}

	argv := wrapExecArgv(flags, rest)
	creds, err := buildTmpCredentials(flags.Credentials)
	if err != nil {
		return err
	}

	if inh.Tunnel != "" && len(creds) > 0 {
		// The tunnel forwards argv and stdin only: a credential installed on the
		// server would never reach the peer, so refuse instead of silently
		// running without it.
		return fmt.Errorf("exec: --with-tmp-credential is not supported through --tunnel")
	}

	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	if interactive {
		if tunnelErr := applyInteractiveTunnel(inh.Tunnel, inh.TunnelAlias, os.Stderr); tunnelErr != nil {
			return tunnelErr
		}
		return runExecInteractive(resolve, argv, flags.User, creds)
	}

	cli, err := resolve()
	if err != nil {
		return err
	}

	req := client.ExecRequest{
		Stdin:          stdinBytes,
		Argv:           argv,
		User:           flags.User,
		TmpCredentials: creds,
	}
	handler := func(ev client.ExecEvent) {
		switch ev.Type {
		case "stdout":
			os.Stdout.WriteString(ev.Data)
		case "stderr":
			os.Stderr.WriteString(ev.Data)
		}
	}
	var exitCode int
	if inh.Tunnel != "" {
		exitCode, err = cli.TunnelExec(inh.Tunnel, req, handler)
	} else {
		exitCode, err = cli.Exec(req, handler)
	}
	if err != nil {
		return err
	}

	if exitCode != 0 {
		// Report the remote exit code: the binary maps it to os.Exit, an
		// in-process embedder (RunRemote) maps it to its own exit status.
		return &ExitError{Code: normalizeExitCode(exitCode)}
	}
	return nil
}

// applyInteractiveTunnel settles what an interactive 'exec' does with the
// invocation's tunnel. A PTY cannot cross a tunnel, so an explicit --tunnel is
// refused; a tunnel recorded on an --alias falls back to a direct session with a
// note, because the alias names the server and a live session is what the user
// asked for.
func applyInteractiveTunnel(tunnel, alias string, stderr io.Writer) error {
	if tunnel == "" {
		return nil
	}
	if alias == "" {
		return fmt.Errorf("exec: --tunnel does not support interactive PTY sessions; pipe stdin instead")
	}
	if stderr != nil {
		fmt.Fprintf(stderr, "note: alias %q records tunnel %q; an interactive session runs directly on the server\n", alias, tunnel)
	}
	return nil
}

func runExecInteractive(resolve func() (*client.Client, error), args []string, user string, creds []client.ExecTmpCredential) error {
	cli, err := resolve()
	if err != nil {
		return err
	}

	c := &ptyclient.Client{
		BaseURL:   cli.Server,
		AuthToken: cli.Token,
	}
	opts := ptyclient.ExecOptions{
		Argv:           args,
		User:           user,
		TmpCredentials: toPtyCredentials(creds),
	}
	exitCode, err := ptyclient.RunExec(c, opts)
	if err != nil {
		return err
	}
	if exitCode != 0 {
		return &ExitError{Code: normalizeExitCode(exitCode)}
	}
	return nil
}

// toPtyCredentials maps the request type onto the PTY client's type (same JSON,
// separate modules).
func toPtyCredentials(creds []client.ExecTmpCredential) []ptyclient.ExecTmpCredential {
	if len(creds) == 0 {
		return nil
	}
	out := make([]ptyclient.ExecTmpCredential, 0, len(creds))
	for _, c := range creds {
		out = append(out, ptyclient.ExecTmpCredential{Path: c.Path, Data: c.Data, Mode: c.Mode})
	}
	return out
}

// normalizeExitCode clamps an arbitrary integer into the 1..255 range that
// os.Exit accepts portably. -1 (our "killed by signal" sentinel) becomes 255.
func normalizeExitCode(code int) int {
	if code <= 0 {
		return 255
	}
	if code > 255 {
		return 255
	}
	return code
}
