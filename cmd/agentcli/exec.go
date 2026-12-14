package agentcli

import (
	"fmt"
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
  --user NAME                    run as that remote user through a login shell.
                                 The argv is forwarded element-for-element
                                 (/sbin/runuser -u NAME -- bash -lc
                                 'cd "$HOME" && exec "$@"' _ <argv...>), so
                                 quotes and spaces survive. A script must be
                                 wrapped explicitly: --user NAME ... exec --
                                 bash -lc '<script>'.
  --with-tmp-credential L:R      upload local file L to remote path R for the
                                 duration of this command only (repeatable).
                                 R may be absolute, "~/..." or relative to the
                                 target user's home. The file is created fresh
                                 (never overwriting an existing path) and is
                                 removed when the command ends, the client
                                 disconnects, or the server restarts.
  -h, --help

The same two flags are also accepted before the subcommand
('remote-agent --user NAME exec ...'); flags given after 'exec' win.

Examples:
  remote-agent exec ls -la /tmp
  remote-agent exec sh -c 'echo hi; sleep 1'
  remote-agent exec -- sh -c 'echo hi; sleep 1'
  remote-agent exec --user codelens-dev bash -lc 'cd ~/repos/x && go build ./...'
  remote-agent exec --user codelens-dev --with-tmp-credential ~/.ssh/k:~/.ssh/k git clone git@host:repo.git
`

// execInherited carries the exec flags already parsed at the top level.
type execInherited struct {
	User        string
	Credentials []string
}

type execFlags struct {
	User        string
	Credentials []string
}

// isExecFlagToken reports whether s starts a known exec-level flag (or the
// conventional "--" separator). Anything else means the command has begun.
func isExecFlagToken(s string) bool {
	if s == "--" {
		return true
	}
	for _, name := range []string{"--user", "--with-tmp-credential"} {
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
	flags := execFlags{User: inh.User, Credentials: append([]string(nil), inh.Credentials...)}
	if len(args) == 0 || !isExecFlagToken(args[0]) {
		return flags, args, nil
	}

	var user string
	var creds []string
	rest, err := lessflags.
		String("--user", &user).
		StringSlice("--with-tmp-credential", &creds).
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
	return flags, rest, nil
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
	wrapped := []string{"/sbin/runuser", "-u", user, "--", "bash", "-lc", runuserLoginShell, "_"}
	return append(wrapped, argv...)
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
	if len(rest) == 0 {
		return fmt.Errorf("exec requires <BINARY> [ARGS...]; see 'remote-agent exec --help'")
	}

	argv := rest
	if flags.User != "" {
		argv = wrapRunuserArgv(flags.User, rest)
	}
	creds, err := buildTmpCredentials(flags.Credentials)
	if err != nil {
		return err
	}

	interactive := term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	if interactive {
		return runExecInteractive(resolve, argv, flags.User, creds)
	}

	cli, err := resolve()
	if err != nil {
		return err
	}

	exitCode, err := cli.Exec(client.ExecRequest{
		Argv:           argv,
		User:           flags.User,
		TmpCredentials: creds,
	}, func(ev client.ExecEvent) {
		switch ev.Type {
		case "stdout":
			os.Stdout.WriteString(ev.Data)
		case "stderr":
			os.Stderr.WriteString(ev.Data)
		}
	})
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
