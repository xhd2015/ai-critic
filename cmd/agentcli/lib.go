package agentcli

import (
	"errors"
	"fmt"
	"io"

	lessflags "github.com/xhd2015/less-flags"
)

// Remote is an explicit server+token pair supplied by an embedder such as
// devnet's `work.dev remote-agent`. When set, the CLI talks to that server
// only: it never reads ~/.ai-critic/*-config.json and never needs
// --server/--token on the command line, so the credential stays out of argv.
type Remote struct {
	Server string
	Token  string
}

// ExitError reports the remote process exit code. The remote-agent binary
// turns it into os.Exit; in-process embedders (RunRemote) get it back as an
// error and decide the exit status themselves.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit code %d", e.Code) }

// IsExitError reports whether err carries a remote exit code.
func IsExitError(err error) (*ExitError, bool) {
	var ee *ExitError
	if errors.As(err, &ee) {
		return ee, true
	}
	return nil, false
}

// seededRemote is process-wide: agentcli keeps profile/config state in
// package variables, so one process talks to one remote at a time.
var seededRemote *Remote

// RunRemote runs the agent CLI against an explicit remote. It never calls
// os.Exit: a non-zero remote exit code comes back as *ExitError. Output goes
// through RunWithWriters, which swaps process stdio for the duration, so
// callers must not invoke RunRemote concurrently.
func RunRemote(rc Remote, args []string, stdout, stderr io.Writer) error {
	seededRemote = &rc
	defer func() { seededRemote = nil }()
	return RunWithWriters(RemoteProfile(), args, stdout, stderr)
}

// ExecPreview is what a dry run needs to know about one exec invocation.
type ExecPreview struct {
	// User is the remote user the command would run as (may be empty).
	User string
	// Credentials are the LOCAL:REMOTE pairs as written on the command line.
	Credentials []string
	// Argv is the final argv sent to the server (already runuser-wrapped).
	Argv []string
}

// PreviewExec parses args the way `remote-agent <args...>` would for the exec
// subcommand, without reading credential files or contacting any server. It
// exists so wrappers (devnet) can show a truthful dry run.
func PreviewExec(args []string) (ExecPreview, error) {
	var user string
	var creds []string
	rest, err := lessflags.
		String("--user", &user).
		StringSlice("--with-tmp-credential", &creds).
		StopOnFirstArg().
		Parse(args)
	if err != nil {
		return ExecPreview{}, err
	}
	if len(rest) == 0 || rest[0] != "exec" {
		return ExecPreview{}, fmt.Errorf("preview: expected the exec subcommand, got %v", rest)
	}
	flags, cmd, err := parseExecArgs(rest[1:], execInherited{User: user, Credentials: creds})
	if err != nil {
		return ExecPreview{}, err
	}
	cmd = stripLeadingDashDash(cmd)
	argv := cmd
	if flags.User != "" && len(cmd) > 0 {
		argv = wrapRunuserArgv(flags.User, cmd)
	}
	return ExecPreview{User: flags.User, Credentials: flags.Credentials, Argv: argv}, nil
}
