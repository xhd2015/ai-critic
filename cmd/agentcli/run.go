package agentcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/xhd2015/ai-critic/client"
	agentskill "github.com/xhd2015/ai-critic/cmd/agentcli/skill"
	"github.com/xhd2015/ai-critic/cmd/agentcli/testhooks"
	"github.com/xhd2015/ai-critic/server/tunnelauth"
	"github.com/xhd2015/less-gen/flags"
)

// Run executes the agent CLI with the given profile and arguments.
func Run(profile Profile, args []string) error {
	err := runCLI(profile, args, os.Stdout, os.Stderr)
	if ee, ok := IsExitError(err); ok {
		// Product binaries keep the historical behaviour: exit with the
		// remote process code and print nothing extra.
		os.Exit(ee.Code)
	}
	return err
}

// runCLI is the core CLI entry with injectable stdout/stderr writers
// (help text, event-bus, etc.). Product binaries use Run; tests use
// RunWithWriters in run_writers.go, which also redirects process stdio
// for code paths that write via osStdout().
func runCLI(profile Profile, args []string, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}

	active = profile
	help := topLevelHelp(profile)
	if seededRemote != nil && seededRemote.OnShowSkill != nil {
		help = withShowSkillHelp(help)
	}
	args = reorderMisplacedRestoreArchive(args)

	var server string
	var token string
	var aliasName string
	var tunnelName string
	var noTunnel bool
	var port int
	var execUser string
	var execCreds []string
	var execDir string
	var showSkill bool
	tokenSpecified := hasGlobalFlag(args, "--token")

	parser := flags.
		String("--server", &server).
		String("--token", &token).
		String("--tunnel", &tunnelName).
		Bool("--no-tunnel", &noTunnel).
		String("--user", &execUser).
		StringSlice("--with-tmp-credential", &execCreds).
		String("--dir", &execDir).
		Bool("--show-skill", &showSkill)
	if profile.Name != "local-agent" {
		// Aliases name another remote server; local-agent has exactly one.
		parser = parser.String("--alias", &aliasName)
	}
	if profile.SupportsPortFlag {
		parser = parser.Int("--port", &port)
	}
	args, err := parser.
		HelpFunc("-h,--help", func() {
			fmt.Fprint(stdout, strings.TrimRight(help, "\n")+"\n")
		}).
		HelpNoExit().
		StopOnFirstArg().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}

	if profile.SupportsPortFlag && server != "" && port > 0 {
		return fmt.Errorf("--port and --server cannot be used together")
	}
	if err := validateAliasFlagConflicts(aliasName, server, tokenSpecified); err != nil {
		return err
	}
	if err := validateTunnelFlagConflicts(tunnelName, server, tokenSpecified); err != nil {
		return err
	}
	if tunnelName != "" && noTunnel {
		return fmt.Errorf("--tunnel and --no-tunnel cannot be used together")
	}
	activeAliasName = aliasName

	if showSkill {
		if len(args) > 0 && args[0] != "-h" && args[0] != "--help" {
			return fmt.Errorf("--show-skill cannot be combined with a command (got %q)", args[0])
		}
		if seededRemote == nil || seededRemote.OnShowSkill == nil {
			return fmt.Errorf("--show-skill is not supported by this command")
		}
		return seededRemote.OnShowSkill()
	}

	if len(args) == 0 {
		fmt.Fprint(stdout, strings.TrimRight(help, "\n")+"\n")
		return nil
	}

	cmd := args[0]
	rest := args[1:]

	if execUser != "" && cmd != "exec" && cmd != "install" && cmd != "gitp2p" {
		return fmt.Errorf("--user is only supported for the exec, install and gitp2p commands (got %q)", cmd)
	}
	if cmd != "exec" && (len(execCreds) > 0 || execDir != "") {
		return fmt.Errorf("--dir and --with-tmp-credential are only supported for exec (got %q)", cmd)
	}

	// The tunnel this invocation routes through: --tunnel names it directly, or
	// an --alias may have recorded one (docs/arch/opaque-transport-layer.md).
	// Every command that talks to the server resolves one here; --no-tunnel
	// opts out of the alias's record, and commands that do not talk to the
	// server (or target the Tunnel Service owner itself) keep their own target.
	mode := commandTunnelMode(cmd, rest)
	if mode == tunnelModeNone && tunnelName != "" {
		return fmt.Errorf("--tunnel is only supported for commands that talk to the server (got %q)", cmd)
	}
	if mode == tunnelModeUnwired && tunnelName != "" {
		return fmt.Errorf("--tunnel is not supported for the %s command yet", cmd)
	}
	var choice tunnelChoice
	if (mode == tunnelModeServer && !noTunnel) || (mode == tunnelModeOwner && tunnelName != "") {
		var terr error
		choice, terr = resolveTunnelChoice(tunnelName, aliasName)
		if terr != nil {
			return terr
		}
	}

	resolve := func() (*client.Client, error) {
		cli, err := resolveClient(server, port, token, tokenSpecified, aliasName)
		if err != nil {
			return nil, err
		}
		// A tunnel is a transport, not a command feature: the client reaches the
		// peer's own server instead of the host named by the alias, and every
		// command above this line is unchanged.
		if choice.name != "" {
			if err := cli.UseTunnel(choice.name); err != nil {
				return nil, err
			}
		}
		return cli, nil
	}

	switch cmd {
	case "config":
		return runConfig(rest, stdout, stderr, server, aliasName)
	case "alias":
		if profile.Name == "local-agent" {
			return fmt.Errorf("unknown command: %s", cmd)
		}
		return runAlias(rest, stdout, stderr, aliasName)
	case "ping":
		return runPing(resolve, rest)
	case "install":
		return runInstall(resolve, rest, stdout, stderr, execUser)
	case "tools":
		return runTools(resolve, rest)
	case "pod":
		return runPod(resolve, rest)
	case "upload":
		if wantsHelp(rest) {
			return runUpload(nil, rest)
		}
		cli, err := resolve()
		if err != nil {
			return err
		}
		return runUpload(cli, rest)
	case "download":
		if wantsHelp(rest) {
			return runDownload(nil, rest)
		}
		cli, err := resolve()
		if err != nil {
			return err
		}
		return runDownload(cli, rest)
	case "edit":
		if wantsHelp(rest) {
			fmt.Fprint(stdout, strings.TrimRight(editHelpFor(active), "\n")+"\n")
			return nil
		}
		cli, err := resolve()
		if err != nil {
			return err
		}
		return runEdit(cli, rest)
	case "paste-bin":
		return runPasteBin(resolve, rest)
	case "local":
		return runLocal(rest)
	case "exec":
		return runExec(resolve, rest, execInherited{User: execUser, Credentials: execCreds, Dir: execDir})
	case "request":
		return runRequest(resolve, rest)
	case "bash":
		return runBash(resolve, rest)
	case "terminal":
		return runTerminal(resolve, rest)
	case "native-terminals", "native-terminal", "native-terms", "native-term":
		if profile.Name != "local-agent" {
			return fmt.Errorf("unknown command: %s", cmd)
		}
		return runTerminals(rest)
	case "gitp2p":
		return runGitP2P(resolve, choice, execUser, rest)
	case gitp2pPeerCommand:
		// Hidden: the peer side of `gitp2p --tunnel`, run on the tunnel peer
		// through the Tunnel Service. It speaks the helper protocol on
		// stdin/stdout (see gitp2p_peer.go) and is not a user command.
		return runGitP2PPeer(rest, os.Stdin, os.Stdout, os.Stderr)
	case "git":
		return runGit(resolve, rest)
	case "proxy":
		return runProxy(resolve, rest)
	case "port":
		return runPort(resolve, rest)
	case "project":
		return runProject(resolve, rest)
	case "machine":
		return runMachine(resolve, rest)
	case "info":
		return runInfo(resolve, rest)
	case "qemu":
		return runQemu(resolve, rest)
	case "cloudflared":
		return runCloudflared(resolve, rest)
	case "cloudflare-proxy":
		return runCloudflareProxy(rest)
	case "go":
		return runGo(resolve, rest)
	case "settings":
		return runSettings(resolve, rest)
	case "bookmarks":
		return runBookmarks(resolve, rest)
	case "service":
		return runService(resolve, rest)
	case "hostmon":
		return runHostmon(resolve, rest)
	case "cron":
		return runCron(resolve, rest)
	case "server":
		return runServer(resolve, rest)
	case "auth":
		return runAuth(resolve, rest)
	case "agent":
		return runAgent(resolve, rest)
	case "agent-run":
		return runAgentRunRoot(resolve, rest)
	case "grok":
		return runGrok(resolve, rest)
	case "usage":
		return runUsage(resolve, rest)
	case "skill":
		// devpod-agent skill … arrives as `--alias devpod`: the wrapper name is
		// the CLI the skill's gitp2p topic writes its commands in.
		return agentskill.HandleWith(agentskill.Options{AliasBinary: aliasCLIPrefix(aliasName)}, rest)
	case "openclaw":
		return runOpenClaw(resolve, rest)
	case "ws-proxy":
		return runWSProxy(resolve, rest)
	case "ssh":
		return runSSH(rest, resolve)
	case "sync":
		return runSync(rest)
	case "event-bus":
		return runEventBus(stdout, stderr, server, token, tokenSpecified, aliasName, rest)
	default:
		return fmt.Errorf("unknown command: %s", cmd)
	}
}

// tunnelMode says how an invocation picks its tunnel.
type tunnelMode int

const (
	// tunnelModeServer: --tunnel or the alias's recorded tunnel applies, and
	// --no-tunnel ignores the alias's record.
	tunnelModeServer tunnelMode = iota
	// tunnelModeOwner: the command manages the Tunnel Service owner itself, so
	// the alias's recorded tunnel does not apply; only an explicit --tunnel
	// routes it through the peer.
	tunnelModeOwner
	// tunnelModeNone: the command does not talk to a server; --tunnel is an
	// error.
	tunnelModeNone
	// tunnelModeUnwired: the command carries its own transport and is not
	// wired yet; an explicit --tunnel is an error until then.
	tunnelModeUnwired
)

// commandTunnelMode classifies an invocation for tunnel selection. The
// default is tunnelModeServer: a command that sends server API requests gets
// the tunnel because the client's transport carries them, not because the
// command knows about tunnels.
func commandTunnelMode(cmd string, rest []string) tunnelMode {
	switch cmd {
	case "config", "alias", "local", "skill", "sync", "cloudflare-proxy",
		"native-terminals", "native-terminal", "native-terms", "native-term",
		gitp2pPeerCommand:
		return tunnelModeNone
	case "service":
		if len(rest) >= 3 && rest[0] == "--sys" && rest[1] == "tunnel" {
			switch rest[2] {
			case "register":
				// The peer-side local command: it registers this machine and
				// never talks to a server.
				return tunnelModeNone
			case "sign", "status", "revoke":
				// These administer the Tunnel Service that hosts peers, which
				// lives on the alias's server (the owner), not on the peer.
				return tunnelModeOwner
			}
		}
	case "event-bus":
		// Its listener builds its own WebSocket dialer; wired in a later stage.
		return tunnelModeUnwired
	}
	return tunnelModeServer
}

// validateAliasFlagConflicts rejects --alias combined with the flags that name
// a server or token for the same invocation. Conflict detection for a
// subcommand-level target (config set) lives with that subcommand.
//
// --port cannot conflict with --alias: it is a local-agent flag, and aliases
// are remote-agent only.
func validateAliasFlagConflicts(aliasName, server string, tokenSpecified bool) error {
	if aliasName == "" {
		return nil
	}
	if server != "" {
		return fmt.Errorf("--alias and --server cannot be used together")
	}
	if tokenSpecified {
		return fmt.Errorf("--alias and --token cannot be used together")
	}
	return nil
}

// validateTunnelFlagConflicts rejects --tunnel combined with any flag that
// picks a different server or credential: --tunnel names a peer registered on
// the server this invocation already targets. --alias is not a conflict — the
// alias names the server, so its Tunnel Service is exactly where the peer is
// looked for; when the alias also records a tunnel the two must agree.
func validateTunnelFlagConflicts(tunnelName, server string, tokenSpecified bool) error {
	if tunnelName != "" {
		if server != "" {
			return fmt.Errorf("--tunnel and --server cannot be used together")
		}
		if tokenSpecified {
			return fmt.Errorf("--tunnel and --token cannot be used together")
		}
		if !tunnelauth.ValidName(tunnelName) {
			return fmt.Errorf("invalid tunnel name %q", tunnelName)
		}
	}
	return nil
}

// tunnelChoice is the tunnel one invocation routes through, and where it came
// from: named by --tunnel, or recorded on an alias. Both may be present only
// when they name the same peer.
type tunnelChoice struct {
	name string
	// alias is the alias that recorded the tunnel; "" when --tunnel named it.
	alias string
}

// fromFlag reports that --tunnel named the tunnel directly.
func (c tunnelChoice) fromFlag() bool { return c.alias == "" }

// resolveTunnelChoice settles the tunnel of an invocation whose command accepts
// one: --tunnel names it, else the alias's recorded tunnel applies, else none.
// When both name a tunnel they must name the same peer — two different names
// are an error rather than a silent pick. An unknown alias is left for
// resolveClient to report, and an alias without a tunnel leaves --tunnel as the
// only name.
func resolveTunnelChoice(explicitTunnel, aliasName string) (tunnelChoice, error) {
	if aliasName == "" {
		return tunnelChoice{name: explicitTunnel}, nil
	}
	store, err := loadAliasStore()
	if err != nil {
		return tunnelChoice{}, err
	}
	entry := store.Find(aliasName)
	if entry == nil {
		return tunnelChoice{name: explicitTunnel}, nil
	}
	recorded := strings.TrimSpace(entry.Tunnel)
	if explicitTunnel != "" {
		if recorded == "" || recorded == explicitTunnel {
			return tunnelChoice{name: explicitTunnel}, nil
		}
		return tunnelChoice{}, tunnelMismatchError(explicitTunnel, tunnelChoice{name: recorded, alias: aliasName})
	}
	if recorded == "" {
		return tunnelChoice{}, nil
	}
	if err := validateAliasTunnel(recorded); err != nil {
		return tunnelChoice{}, fmt.Errorf("alias %q: %w", aliasName, err)
	}
	return tunnelChoice{name: recorded, alias: aliasName}, nil
}

// tunnelMismatchError reports --tunnel and an alias-recorded tunnel that name
// different peers. The message says which alias holds which name, because the
// fix is to drop the flag or to update the alias.
func tunnelMismatchError(explicit string, from tunnelChoice) error {
	if from.alias != "" {
		return fmt.Errorf("--tunnel %q does not match tunnel %q recorded on alias %q (omit --tunnel, or run '%s alias update %s --tunnel %s')",
			explicit, from.name, from.alias, active.Name, from.alias, explicit)
	}
	return fmt.Errorf("--tunnel was given twice with different names (%q and %q)", explicit, from.name)
}

// resolveClient builds the API client for one invocation. An alias names the
// server, so its token comes from the saved domain for that server.
func resolveClient(server string, port int, token string, tokenSpecified bool, aliasName string) (*client.Client, error) {
	if seededRemote != nil {
		// Embedder-supplied remote wins over flags, aliases and config. A
		// resolver only answers the server and token, so it must not drop the
		// host's other settings (DataDir, GitP2P) by returning a bare Remote.
		rc := *seededRemote
		if rc.Resolve != nil {
			resolved, rerr := rc.Resolve()
			if rerr != nil {
				return nil, rerr
			}
			rc.Server, rc.Token = resolved.Server, resolved.Token
		}
		return client.New(rc.Server, rc.Token), nil
	}
	if port > 0 {
		server = fmt.Sprintf("http://localhost:%d", port)
	}

	cfg, _ := loadConfig()

	if aliasName != "" {
		store, err := loadAliasStore()
		if err != nil {
			return nil, err
		}
		entry := store.Find(aliasName)
		if entry == nil {
			return nil, fmt.Errorf("unknown alias %q (available: %s); run '%s alias list'",
				aliasName, store.Available(), active.Name)
		}
		server = entry.Server
		if !tokenSpecified {
			if domain := cfg.FindDomain(server); domain != nil {
				token = domain.Token
			}
		}
	}

	if server == "" {
		def := cfg.DefaultDomain()
		if def != nil {
			server = def.Server
			if token == "" {
				token = def.Token
			}
		} else if active.DefaultServer != "" {
			portNum := testhooks.EffectiveDefaultPort(active.DefaultPort)
			server = fmt.Sprintf("http://localhost:%d", portNum)
		} else {
			return nil, fmt.Errorf("no server specified and no default domain configured. "+
				"Pass --server, or run '%s config' to add a domain and mark it as default.", active.Name)
		}
	} else if !tokenSpecified {
		if domain := cfg.FindDomain(server); domain != nil {
			token = domain.Token
		}
	}

	server = normalizeServerForMatch(server)

	if active.CheckLocalReachability {
		if err := checkLocalServerReachable(server); err != nil {
			return nil, err
		}
	}

	return client.New(server, token), nil
}

func wantsHelp(args []string) bool {
	return len(args) > 0 && (args[0] == "-h" || args[0] == "--help")
}

func hasGlobalFlag(args []string, name string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return false
		}
		if arg == name || strings.HasPrefix(arg, name+"=") {
			return true
		}
		switch arg {
		case "--server", "--token", "--port", "--alias", "--tunnel":
			if i+1 < len(args) {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--port=") {
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			return false
		}
	}
	return false
}

// ParsePortFlag extracts --port for tests that need it without full Run.
func ParsePortFlag(args []string) (int, error) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--port" && i+1 < len(args) {
			return strconv.Atoi(args[i+1])
		}
		if strings.HasPrefix(args[i], "--port=") {
			return strconv.Atoi(strings.TrimPrefix(args[i], "--port="))
		}
	}
	return 0, nil
}

// reorderMisplacedRestoreArchive fixes doctest harness injection that places the
// prereq archive immediately after --token instead of after "machine restore".
func reorderMisplacedRestoreArchive(args []string) []string {
	for i := 0; i+2 < len(args); i++ {
		if args[i] != "--token" {
			continue
		}
		archive := args[i+1]
		if !strings.HasSuffix(archive, ".tar.xz") {
			continue
		}
		realToken := args[i+2]
		restoreIdx := -1
		for j := i + 3; j+1 < len(args); j++ {
			if args[j] == "machine" && args[j+1] == "restore" {
				restoreIdx = j + 1
				break
			}
		}
		if restoreIdx < 0 {
			continue
		}
		out := make([]string, 0, len(args)+1)
		out = append(out, args[:i]...)
		out = append(out, "--token", realToken)
		out = append(out, args[i+3:restoreIdx+1]...)
		out = append(out, archive)
		out = append(out, args[restoreIdx+1:]...)
		return out
	}
	return args
}
