package agentcli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	lessflags "github.com/xhd2015/less-flags"
)

// Remote is an explicit server+token pair supplied by an embedder such as
// devnet's `work.dev remote-agent`. When set, the CLI talks to that server
// only: it never reads ~/.ai-critic/*-config.json and never needs
// --server/--token on the command line, so the credential stays out of argv.
type Remote struct {
	Server string
	Token  string

	// Resolve, when set, defers the server/token lookup until a client is
	// actually needed. `--show-skill` and help therefore never touch the
	// network, the embedder's cache, or SPL (which can take seconds and fails
	// when the target is unreachable). Server/Token may be left empty.
	Resolve func() (Remote, error)

	// OnShowSkill prints the host CLI's own embedded skill and returns nil.
	// A nil func means "this host has no skill": --show-skill is rejected
	// instead of silently printing nothing, and it is left out of --help.
	OnShowSkill func() error

	// DataDir is the host's data directory, used where the CLI saves something
	// for the current server (`info --save`). Empty means ~/.ai-critic.
	DataDir string

	// GitP2P names where gitp2p keeps this machine's identity and cache. The
	// zero value keeps the CLI's own defaults (~/.ai-critic), which is what the
	// standalone remote-agent binary uses; an embedder that owns its own state
	// directory passes its paths here, so the two agree on one owner id and
	// never write into each other's home.
	GitP2P GitP2POptions
}

// GitP2POptions overrides gitp2p's machine-local locations. Every field is
// optional; empty means the default named in the comment.
type GitP2POptions struct {
	// ConfigFile holds version, owner_id and scratch_dir.
	// Default: ~/.ai-critic/<profile>-gitp2p.json
	ConfigFile string
	// OwnerID is the identity recorded as the owner of a remote worktree. It is
	// compared with the record on the remote, so two machines sharing an id
	// would read each other's checkouts as their own.
	// Default: GITP2P_OWNER_ID, the config's owner_id, an old devnet record
	// (migrated once), then the hostname.
	OwnerID string
	// ScratchDir is the cache root, one repository per local/remote pair below
	// it. Default: the config's scratch_dir, else gitp2p-scratch beside the
	// config file.
	ScratchDir string
	// LegacyHomes are old per-machine directories read once to migrate an owner
	// id and existing cache entries. Default: devnet's home, so a machine that
	// synced before the store moved keeps its identity and cache.
	LegacyHomes []string
	// IgnoreLegacy turns that compatibility read off.
	IgnoreLegacy bool
	// DisableOwnerIDSeed stops writing a migrated owner id back into ConfigFile.
	// An embedder whose own config already holds the id sets it: its file stays
	// the single source of truth.
	DisableOwnerIDSeed bool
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

// remoteDataDir is the data directory the current host named, if any.
func remoteDataDir() string {
	if seededRemote == nil {
		return ""
	}
	return seededRemote.DataDir
}

// activeAliasName is the --alias the current command connected through: the
// server's saved documents are named after it when it is set.
var activeAliasName string

// RunRemote runs the agent CLI against an explicit remote. It never calls
// os.Exit: a non-zero remote exit code comes back as *ExitError. Output goes
// through RunWithWriters, which swaps process stdio for the duration, so
// callers must not invoke RunRemote concurrently.
func RunRemote(rc Remote, args []string, stdout, stderr io.Writer) error {
	seededRemote = &rc
	defer func() { seededRemote = nil }()
	return RunWithWriters(RemoteProfile(), args, stdout, stderr)
}

// withShowSkillHelp inserts the --show-skill line into a host CLI's help text,
// just above the -h line of the global options block. Only hosts that supplied
// OnShowSkill call this, so binaries without a skill never advertise the flag.
func withShowSkillHelp(help string) string {
	const anchor = "  -h, --help      Show this help"
	const line = "  --show-skill    Print this CLI's embedded skill and exit\n"
	if !strings.Contains(help, anchor) {
		return help
	}
	return strings.Replace(help, anchor, line+anchor, 1)
}

// ExecPreview is what a dry run needs to know about one exec invocation.
type ExecPreview struct {
	// User is the remote user the command would run as (may be empty).
	User string
	// Dir is the directory the command would start in (empty = default).
	Dir string
	// ScriptFromStdin means no command was given: the run would execute
	// `bash -l` with whatever script arrives on stdin. A preview never reads
	// stdin (it would consume the script).
	ScriptFromStdin bool
	// Credentials are the LOCAL:REMOTE pairs as written on the command line.
	Credentials []string
	// Argv is the final argv sent to the server (already runuser-wrapped).
	Argv []string
}

// PreviewExec parses args the way `remote-agent <args...>` would for the exec
// subcommand, without reading credential files or contacting any server. It
// exists so wrappers (devnet) can show a truthful dry run.
func PreviewExec(args []string) (ExecPreview, error) {
	var user, dir string
	var creds []string
	rest, err := lessflags.
		String("--user", &user).
		StringSlice("--with-tmp-credential", &creds).
		String("--dir", &dir).
		StopOnFirstArg().
		Parse(args)
	if err != nil {
		return ExecPreview{}, err
	}
	if len(rest) == 0 || rest[0] != "exec" {
		return ExecPreview{}, fmt.Errorf("preview: expected the exec subcommand, got %v", rest)
	}
	flags, cmd, err := parseExecArgs(rest[1:], execInherited{User: user, Credentials: creds, Dir: dir})
	if err != nil {
		return ExecPreview{}, err
	}
	cmd = stripLeadingDashDash(cmd)
	scriptFromStdin := len(cmd) == 0
	if scriptFromStdin {
		cmd = scriptShellArgv
	}
	return ExecPreview{
		User: flags.User, Dir: flags.Dir, Credentials: flags.Credentials,
		Argv: wrapExecArgv(flags, cmd), ScriptFromStdin: scriptFromStdin,
	}, nil
}
