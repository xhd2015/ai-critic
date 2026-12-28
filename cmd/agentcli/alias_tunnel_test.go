package agentcli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/cmd/agentcli/testhooks"
	ptyclient "github.com/xhd2015/dot-pkgs/go-pkgs/shell/ptywrap/client"
)

func storeEntry(t *testing.T, home, name string) *aliasEntry {
	t.Helper()
	store := readAliasStoreFile(t, home)
	entry := store.Find(name)
	if entry == nil {
		t.Fatalf("alias %q is not in the store", name)
	}
	return entry
}

// TestAliasAddTunnelDefaultsToLocalServer: --tunnel alone points the alias at
// this machine's Tunnel Service, and the wrapper stays the plain forwarder.
func TestAliasAddTunnelDefaultsToLocalServer(t *testing.T) {
	home := aliasTestEnv(t)
	testhooks.SetDefaultPortForTest(23799)
	wantLocal := "http://localhost:23799"

	res := runAliasCLI(t, "alias", "add", "devpod", "--tunnel", "work.dev")
	if res.err != nil {
		t.Fatalf("alias add error = %v (stderr=%s)", res.err, res.stderr)
	}
	requireContains(t, res.stdout, "installed ~/.local/bin/devpod-agent (alias devpod → "+wantLocal+", tunnel work.dev)", "add stdout")
	requireContains(t, res.stderr, "warning: no token saved for "+wantLocal, "add stderr")

	entry := storeEntry(t, home, "devpod")
	if entry.Server != wantLocal || entry.Tunnel != "work.dev" {
		t.Fatalf("store entry = %+v, want server %q tunnel work.dev", *entry, wantLocal)
	}
	// The wrapper carries neither the tunnel nor the server: the store holds
	// both, so recording a tunnel rewrote nothing but the alias record.
	wrapper := readWrapper(t, home, "devpod-agent")
	if wrapper != wrapperBody("remote-agent", "devpod") {
		t.Fatalf("wrapper body = %q, want the plain forwarder", wrapper)
	}
	if strings.Contains(wrapper, "work.dev") || strings.Contains(wrapper, "23799") {
		t.Fatalf("wrapper names the tunnel or the server:\n%s", wrapper)
	}

	res = runAliasCLI(t, "alias", "list")
	if res.err != nil {
		t.Fatalf("list error = %v", res.err)
	}
	requireContains(t, res.stdout, "TUNNEL", "list header")
	requireContains(t, res.stdout, "work.dev", "list row")

	var list struct {
		Aliases []aliasListEntryJSON `json:"aliases"`
	}
	if err := json.Unmarshal([]byte(runAliasCLI(t, "alias", "list", "--json").stdout), &list); err != nil {
		t.Fatalf("unmarshal list json: %v", err)
	}
	if len(list.Aliases) != 1 || list.Aliases[0].Tunnel != "work.dev" || list.Aliases[0].Server != wantLocal {
		t.Fatalf("list json = %+v", list.Aliases)
	}

	res = runAliasCLI(t, "alias", "which", "devpod")
	if res.err != nil {
		t.Fatalf("which error = %v", res.err)
	}
	requireContains(t, res.stdout, "tunnel", "which text")
	requireContains(t, res.stdout, "work.dev", "which text")
	if strings.Contains(res.stdout, "stale") {
		t.Fatalf("which reports a stale wrapper after a tunnel was recorded:\n%s", res.stdout)
	}
	var which aliasWhichJSON
	if err := json.Unmarshal([]byte(runAliasCLI(t, "alias", "which", "devpod", "--json").stdout), &which); err != nil {
		t.Fatalf("unmarshal which json: %v", err)
	}
	if which.Tunnel != "work.dev" || !which.Identical {
		t.Fatalf("which json = %+v, want tunnel work.dev and an identical wrapper", which)
	}

	// Without --tunnel, --server is still required: an alias that adds nothing
	// to the default server is not a thing to record by accident.
	res = runAliasCLI(t, "alias", "add", "bare")
	if res.err == nil || !strings.Contains(res.err.Error(), "--server is required") {
		t.Fatalf("alias add without server err = %v", res.err)
	}
}

// TestAliasAddTunnelWithServerNamesAnotherHost: with --server the peer is looked
// up on that address's Tunnel Service, and both values are recorded.
func TestAliasAddTunnelWithServerNamesAnotherHost(t *testing.T) {
	home := aliasTestEnv(t)
	res := runAliasCLI(t, "alias", "add", "web", "--server", "https://mac.example", "--tunnel", "work.dev")
	if res.err != nil {
		t.Fatalf("alias add error = %v (stderr=%s)", res.err, res.stderr)
	}
	requireContains(t, res.stdout, "installed ~/.local/bin/web-agent (alias web → https://mac.example, tunnel work.dev)", "add stdout")
	entry := storeEntry(t, home, "web")
	if entry.Server != "https://mac.example" || entry.Tunnel != "work.dev" {
		t.Fatalf("store entry = %+v", *entry)
	}
}

// TestAliasAddTunnelNoInstallAndDryRun: the tunnel shows up in both plans, and
// neither contacts a server.
func TestAliasAddTunnelNoInstallAndDryRun(t *testing.T) {
	aliasTestEnv(t)
	testhooks.SetDefaultPortForTest(23799)

	res := runAliasCLI(t, "alias", "add", "devpod", "--tunnel", "work.dev", "--no-install")
	if res.err != nil {
		t.Fatalf("add --no-install error = %v (stderr=%s)", res.err, res.stderr)
	}
	requireContains(t, res.stdout, "added alias devpod → http://localhost:23799 (no wrapper, tunnel work.dev)", "no-install stdout")

	res = runAliasCLI(t, "alias", "add", "dry", "--tunnel", "work.dev", "--dry-run")
	if res.err != nil {
		t.Fatalf("add --dry-run error = %v (stderr=%s)", res.err, res.stderr)
	}
	requireContains(t, res.stdout, "[dry-run] would add alias dry → http://localhost:23799 (tunnel work.dev)", "dry-run stdout")
}

// TestAliasAddTunnelNameIsValidated: --tunnel takes the same names the global
// flag does, and a malformed one is refused before anything is recorded.
func TestAliasAddTunnelNameIsValidated(t *testing.T) {
	home := aliasTestEnv(t)
	res := runAliasCLI(t, "alias", "add", "devpod", "--tunnel", "bad name")
	if res.err == nil || !strings.Contains(res.err.Error(), `invalid tunnel name "bad name"`) {
		t.Fatalf("invalid tunnel name err = %v", res.err)
	}
	requireNoFile(t, filepath.Join(home, ".ai-critic", "remote-agent-aliases.json"))
}

// TestAliasUpdateTunnelKeepsWrapperStable: changing or clearing the tunnel only
// edits the store; the wrapper bytes and its installed state do not move.
func TestAliasUpdateTunnelKeepsWrapperStable(t *testing.T) {
	home := aliasTestEnv(t)
	if res := runAliasCLI(t, "alias", "add", "xdev", "--server", "https://x.dev"); res.err != nil {
		t.Fatalf("alias add error = %v (stderr=%s)", res.err, res.stderr)
	}
	before := readWrapper(t, home, "xdev-agent")

	res := runAliasCLI(t, "alias", "update", "xdev", "--tunnel", "work.dev")
	if res.err != nil {
		t.Fatalf("update --tunnel error = %v (stderr=%s)", res.err, res.stderr)
	}
	requireContains(t, res.stdout, "updated alias xdev (tunnel work.dev)", "update stdout")
	if got := storeEntry(t, home, "xdev").Tunnel; got != "work.dev" {
		t.Fatalf("store tunnel = %q", got)
	}
	if after := readWrapper(t, home, "xdev-agent"); after != before {
		t.Fatalf("a tunnel change rewrote the wrapper:\nbefore: %q\nafter:  %q", before, after)
	}

	which := runAliasCLI(t, "alias", "which", "xdev")
	requireContains(t, which.stdout, "work.dev", "which after update")
	var whichJSON aliasWhichJSON
	if err := json.Unmarshal([]byte(runAliasCLI(t, "alias", "which", "xdev", "--json").stdout), &whichJSON); err != nil {
		t.Fatalf("unmarshal which json: %v", err)
	}
	if !whichJSON.Identical || whichJSON.Tunnel != "work.dev" {
		t.Fatalf("which json = %+v", whichJSON)
	}

	// --dry-run plans the change and writes nothing.
	dry := runAliasCLI(t, "alias", "update", "xdev", "--tunnel", "prod", "--dry-run")
	if dry.err != nil {
		t.Fatalf("update --dry-run error = %v (stderr=%s)", dry.err, dry.stderr)
	}
	requireContains(t, dry.stdout, "[dry-run] would update alias xdev (tunnel: work.dev → prod)", "dry-run stdout")
	if got := storeEntry(t, home, "xdev").Tunnel; got != "work.dev" {
		t.Fatalf("dry-run changed the store: %q", got)
	}

	change := runAliasCLI(t, "alias", "update", "xdev", "--tunnel", "prod")
	if change.err != nil {
		t.Fatalf("update --tunnel prod error = %v", change.err)
	}
	requireContains(t, change.stdout, "updated alias xdev (tunnel: work.dev → prod)", "update stdout")

	clear := runAliasCLI(t, "alias", "update", "xdev", "--no-tunnel")
	if clear.err != nil {
		t.Fatalf("update --no-tunnel error = %v", clear.err)
	}
	requireContains(t, clear.stdout, "updated alias xdev (tunnel cleared)", "clear stdout")
	if got := storeEntry(t, home, "xdev").Tunnel; got != "" {
		t.Fatalf("store tunnel after --no-tunnel = %q", got)
	}
	if after := readWrapper(t, home, "xdev-agent"); after != before {
		t.Fatalf("clearing a tunnel rewrote the wrapper")
	}

	// A tunnel is optional detail; a malformed one, or both flags, are refused
	// and leave the record alone.
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"both flags", []string{"alias", "update", "xdev", "--tunnel", "work.dev", "--no-tunnel"}, "--tunnel and --no-tunnel cannot be used together"},
		{"bad name", []string{"alias", "update", "xdev", "--tunnel", "bad name"}, `invalid tunnel name "bad name"`},
	} {
		res := runAliasCLI(t, tc.args...)
		if res.err == nil || !strings.Contains(res.err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", tc.name, res.err, tc.want)
		}
	}
}

// TestAliasUpdateServerKeepsTunnel: --server moves the host the peer is looked
// up on and leaves the recorded tunnel as it was.
func TestAliasUpdateServerKeepsTunnel(t *testing.T) {
	home := aliasTestEnv(t)
	if res := runAliasCLI(t, "alias", "add", "xdev", "--server", "https://x.dev", "--tunnel", "work.dev"); res.err != nil {
		t.Fatalf("alias add error = %v (stderr=%s)", res.err, res.stderr)
	}
	res := runAliasCLI(t, "alias", "update", "xdev", "--server", "https://y.dev")
	if res.err != nil {
		t.Fatalf("update --server error = %v (stderr=%s)", res.err, res.stderr)
	}
	requireContains(t, res.stdout, "updated alias xdev (server: https://x.dev → https://y.dev)", "update stdout")
	entry := storeEntry(t, home, "xdev")
	if entry.Server != "https://y.dev" || entry.Tunnel != "work.dev" {
		t.Fatalf("store entry = %+v, want the new server and the kept tunnel", *entry)
	}
}

// TestAliasTunnelResolution drives the CLI's effective-tunnel rule through the
// transport: an alias that records a tunnel makes the client dial the peer's
// own server, and no command carries a tunnel branch of its own.
func TestAliasTunnelResolution(t *testing.T) {
	t.Run("alias records the tunnel", func(t *testing.T) {
		world, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec through the alias error = %v (stderr=%s)", res.err, res.stderr)
		}
		if res.stdout != "executed\n" {
			t.Fatalf("stdout = %q", res.stdout)
		}
		ownerExecs, podExecs, _ := world.snapshot()
		if len(ownerExecs) != 0 {
			t.Fatalf("the alias server's own /api/exec was called: %+v", ownerExecs)
		}
		if len(podExecs) != 1 || strings.Join(podExecs[0].Argv, " ") != "echo hi" {
			t.Fatalf("pod execs = %+v", podExecs)
		}
		if world.dialCount() == 0 {
			t.Fatal("no tunnel dial was opened")
		}
		if world.legacyCount() != 0 {
			t.Fatalf("the legacy /api/tunnel/exec route was called %d times", world.legacyCount())
		}
	})

	t.Run("the same name on both is allowed", func(t *testing.T) {
		world, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "--tunnel", "work.dev", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec error = %v (stderr=%s)", res.err, res.stderr)
		}
		_, podExecs, _ := world.snapshot()
		if len(podExecs) != 1 {
			t.Fatalf("pod execs = %+v", podExecs)
		}
	})

	t.Run("two different names are refused", func(t *testing.T) {
		world, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "--tunnel", "prod", "exec", "echo", "hi")
		want := `--tunnel "prod" does not match tunnel "work.dev" recorded on alias "work" (omit --tunnel, or run 'remote-agent alias update work --tunnel prod')`
		if res.err == nil || res.err.Error() != want {
			t.Fatalf("err = %v, want %q", res.err, want)
		}
		ownerExecs, podExecs, _ := world.snapshot()
		if len(ownerExecs) != 0 || len(podExecs) != 0 || world.dialCount() != 0 {
			t.Fatalf("a refused tunnel still reached a server: owner=%v pod=%v dials=%d", ownerExecs, podExecs, world.dialCount())
		}
	})

	t.Run("explicit tunnel on an alias without one", func(t *testing.T) {
		world, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "plain", "--tunnel", "work.dev", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec error = %v (stderr=%s)", res.err, res.stderr)
		}
		ownerExecs, podExecs, _ := world.snapshot()
		if len(ownerExecs) != 0 || len(podExecs) != 1 {
			t.Fatalf("owner=%+v pod=%+v, want the pod only", ownerExecs, podExecs)
		}
	})

	t.Run("alias without a tunnel stays direct", func(t *testing.T) {
		world, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "plain", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec error = %v (stderr=%s)", res.err, res.stderr)
		}
		ownerExecs, podExecs, _ := world.snapshot()
		if len(ownerExecs) != 1 || len(podExecs) != 0 {
			t.Fatalf("owner=%+v pod=%+v", ownerExecs, podExecs)
		}
	})

	t.Run("server commands follow the alias record", func(t *testing.T) {
		world, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "ping")
		if res.err != nil {
			t.Fatalf("ping error = %v (stderr=%s)", res.err, res.stderr)
		}
		if world.pingCount() != 0 || world.podPingCount() != 1 || world.dialCount() == 0 {
			t.Fatalf("owner pings = %d pod pings = %d dials = %d, want the ping through the peer",
				world.pingCount(), world.podPingCount(), world.dialCount())
		}
	})

	t.Run("unknown alias is still reported as such", func(t *testing.T) {
		seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "nope", "--tunnel", "work.dev", "exec", "echo", "hi")
		if res.err == nil || !strings.Contains(res.err.Error(), `unknown alias "nope"`) {
			t.Fatalf("err = %v, want the unknown alias", res.err)
		}
	})
}

// TestResolveTunnelChoice pins the settled choice itself: which name wins and
// whether it came from an alias.
func TestResolveTunnelChoice(t *testing.T) {
	aliasTestEnv(t)
	if res := runAliasCLI(t, "alias", "add", "work", "--server", "https://x.dev", "--tunnel", "work.dev"); res.err != nil {
		t.Fatalf("alias add error = %v (stderr=%s)", res.err, res.stderr)
	}

	got, err := resolveTunnelChoice("", "")
	if err != nil || got.name != "" {
		t.Fatalf("no tunnel = %+v, %v", got, err)
	}
	got, err = resolveTunnelChoice("work.dev", "")
	if err != nil || got.name != "work.dev" || !got.fromFlag() {
		t.Fatalf("flag tunnel = %+v, %v (want fromFlag)", got, err)
	}
	got, err = resolveTunnelChoice("", "work")
	if err != nil || got.name != "work.dev" || got.alias != "work" || got.fromFlag() {
		t.Fatalf("alias tunnel = %+v, %v", got, err)
	}
	got, err = resolveTunnelChoice("work.dev", "work")
	if err != nil || got.name != "work.dev" {
		t.Fatalf("agreeing names = %+v, %v", got, err)
	}
	if _, err := resolveTunnelChoice("prod", "work"); err == nil || !strings.Contains(err.Error(), `recorded on alias "work"`) {
		t.Fatalf("disagreeing names err = %v", err)
	}
	got, err = resolveTunnelChoice("", "unknown")
	if err != nil || got.name != "" {
		t.Fatalf("unknown alias = %+v, %v (resolveClient reports it)", got, err)
	}
	got, err = resolveTunnelChoice("", "plain-missing")
	if err != nil || got.name != "" {
		t.Fatalf("alias without a tunnel = %+v, %v", got, err)
	}
}

// TestAliasTunnelInteractiveExec: an interactive exec is an ordinary server API
// call (/api/exec/ws), so it crosses the tunnel like every other request. The
// pty client the CLI builds addresses the peer's plain-HTTP server and dials
// through the same transport.
func TestAliasTunnelInteractiveExec(t *testing.T) {
	world, _ := seedTunnelAliases(t)
	cli := client.New(world.owner.URL, "tok")
	if err := cli.UseTunnel("work.dev"); err != nil {
		t.Fatalf("UseTunnel: %v", err)
	}
	pc := ptyClientFrom(cli)
	if !strings.HasPrefix(pc.BaseURL, "http://") {
		t.Fatalf("pty base = %q, want the peer's plain http base", pc.BaseURL)
	}
	if pc.DialContext == nil {
		t.Fatal("pty client has no DialContext: a pty session would bypass the tunnel")
	}

	code, err := ptyclient.RunExec(pc, ptyclient.ExecOptions{
		Argv:         []string{"id"},
		SkipTTYCheck: true,
		Stdin:        strings.NewReader(""),
		Stdout:       io.Discard,
	})
	if err != nil {
		t.Fatalf("pty exec through the tunnel: %v", err)
	}
	if code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	wsExecs := world.wsExecs()
	if len(wsExecs) != 1 || strings.Join(wsExecs[0], " ") != "id" {
		t.Fatalf("pod ws execs = %v, want [[id]]", wsExecs)
	}
	if world.legacyCount() != 0 {
		t.Fatalf("the legacy /api/tunnel/exec route was called %d times", world.legacyCount())
	}
}

// TestAliasTunnelRoutesGitP2PThroughThePeer: an alias that records a tunnel
// makes plain `gitp2p status` reach the peer's own gitp2p handler, carrying the
// user the run serves.
func TestAliasTunnelRoutesGitP2PThroughThePeer(t *testing.T) {
	origPath := os.Getenv("PATH")
	root := t.TempDir()
	remote := filepath.Join(root, "mirror", "demo")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	cmdRunGit(t, remote, "init", "-q", ".")
	cmdRunGit(t, remote, "config", "user.email", "t@example.com")
	cmdRunGit(t, remote, "config", "user.name", "t")
	writeFile(t, remote, "a.txt", "a\n")
	cmdRunGit(t, remote, "add", "-A")
	cmdRunGit(t, remote, "commit", "-q", "-m", "init")
	out, err := exec.Command("git", "-C", remote, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(string(out))

	local := filepath.Join(t.TempDir(), "local")
	if out, err := exec.Command("git", "clone", "-q", remote, local).CombinedOutput(); err != nil {
		t.Fatalf("clone local: %v\n%s", err, out)
	}

	world, _ := seedTunnelAliasesWith(t, root)
	t.Setenv("DEVNET_HOME", t.TempDir())
	// aliasTestEnv narrowed PATH to the fake remote-agent; gitp2p needs git.
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+origPath)

	res := runAliasCLI(t, "--alias", "work", "gitp2p", "--local", local, "--remote", remote, "status")
	if res.err != nil {
		t.Fatalf("gitp2p status error = %v\nstdout: %s\nstderr: %s", res.err, res.stdout, res.stderr)
	}
	requireContains(t, res.stdout, "tunnel   work.dev", "status stdout")
	requireContains(t, res.stdout, "remote   "+head[:9], "status stdout")

	_, _, podPaths := world.snapshot()
	var facts int
	for _, p := range podPaths {
		if !strings.HasPrefix(p, "/api/gitp2p/") {
			t.Fatalf("gitp2p talked to %s on the pod, want /api/gitp2p/", p)
		}
		if strings.HasSuffix(p, "/facts") {
			facts++
		}
	}
	if facts == 0 {
		t.Fatalf("no facts request reached the pod: %v", podPaths)
	}
	if world.legacyCount() != 0 {
		t.Fatalf("the legacy /api/tunnel/exec route was called %d times", world.legacyCount())
	}
}

// TestExecTunnelSendsTmpCredentials: a tunneled exec is a normal /api/exec call,
// so the credentials and the user travel with it instead of being refused.
func TestExecTunnelSendsTmpCredentials(t *testing.T) {
	dir := t.TempDir()
	cred := filepath.Join(dir, "token.txt")
	if err := os.WriteFile(cred, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	world, _ := seedTunnelAliases(t)
	res := runAliasCLI(t, "--alias", "work", "exec", "--with-tmp-credential", cred+":~/.token", "hostname")
	if res.err != nil {
		t.Fatalf("exec error = %v (stderr=%s)", res.err, res.stderr)
	}
	_, podExecs, _ := world.snapshot()
	if len(podExecs) != 1 {
		t.Fatalf("pod execs = %+v", podExecs)
	}
	if len(podExecs[0].TmpCredentials) != 1 || podExecs[0].TmpCredentials[0].Path != "~/.token" {
		t.Fatalf("tmp credentials = %+v", podExecs[0].TmpCredentials)
	}
}

// TestExecTunnelHelpCoversTheTransport: the help describes the transport, not
// the old limitations of an argv-only tunnel.
func TestExecTunnelHelpCoversTheTransport(t *testing.T) {
	for _, want := range []string{
		"--tunnel NAME",
		"an --alias may record a",
		"--with-tmp-credential and",
		"interactive session all work",
	} {
		if !strings.Contains(execHelp, want) {
			t.Errorf("exec help missing %q", want)
		}
	}
	if strings.Contains(execHelp, "is not supported") {
		t.Error("exec help still describes the argv-only tunnel restrictions")
	}
}

// TestGitP2PFetchThroughTunnelReachesThePeer: git fetch is a subprocess that
// cannot use the client's dialer, so the CLI hands it a loopback proxy that
// forwards each request through the client. The commit arrives from the peer's
// server, not from the alias's.
func TestGitP2PFetchThroughTunnelReachesThePeer(t *testing.T) {
	origPath := os.Getenv("PATH")
	root := t.TempDir()
	remote := filepath.Join(root, "mirror", "demo")
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	cmdRunGit(t, remote, "init", "-q", ".")
	cmdRunGit(t, remote, "config", "user.email", "t@example.com")
	cmdRunGit(t, remote, "config", "user.name", "t")
	writeFile(t, remote, "a.txt", "a\n")
	cmdRunGit(t, remote, "add", "-A")
	cmdRunGit(t, remote, "commit", "-q", "-m", "init")

	local := filepath.Join(t.TempDir(), "local")
	if out, err := exec.Command("git", "clone", "-q", remote, local).CombinedOutput(); err != nil {
		t.Fatalf("clone local: %v\n%s", err, out)
	}
	// A commit the local clone has never seen: only a real fetch brings it in.
	writeFile(t, remote, "b.txt", "b\n")
	cmdRunGit(t, remote, "add", "-A")
	cmdRunGit(t, remote, "commit", "-q", "-m", "second")
	out, err := exec.Command("git", "-C", remote, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(string(out))

	world, _ := seedTunnelAliasesWith(t, root)
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+origPath)

	cli := client.New(world.owner.URL, "tok")
	if err := cli.UseTunnel("work.dev"); err != nil {
		t.Fatalf("UseTunnel: %v", err)
	}
	ep := newGitP2PEndpoint(cli)
	if err := (&endpointFetcher{ep: ep, quiet: true}).Fetch(context.Background(), remote, sha, local); err != nil {
		t.Fatalf("fetch through tunnel: %v", err)
	}
	typ, err := exec.Command("git", "-C", local, "cat-file", "-t", sha).Output()
	if err != nil || strings.TrimSpace(string(typ)) != "commit" {
		t.Fatalf("fetched commit type = %q err = %v, want a commit in the local store", typ, err)
	}
	_, _, podPaths := world.snapshot()
	sawUploadPack := false
	for _, p := range podPaths {
		if strings.Contains(p, "git-upload-pack") || strings.Contains(p, "info/refs") {
			sawUploadPack = true
		}
	}
	if !sawUploadPack {
		t.Fatalf("the pod saw no git smart-HTTP request: %v", podPaths)
	}
}

// TestAliasTunnelHelpDocumentsTheRecord: the help says what --tunnel records and
// where the peer is looked up.
func TestAliasTunnelHelpDocumentsTheRecord(t *testing.T) {
	cases := []struct {
		help string
		want []string
	}{
		{aliasHelp, []string{"--tunnel NAME", "the server commands", "the tunnel lives in the store"}},
		{aliasAddHelp, []string{"--tunnel NAME", "this machine's server", "http://localhost:23712", "remote-agent alias add devpod --tunnel work.dev"}},
		{aliasUpdateHelp, []string{"--tunnel NAME", "--no-tunnel", "embeds neither the server nor the tunnel"}},
		{aliasListHelp, []string{"recorded tunnel"}},
		{topLevelHelp(RemoteProfile()), []string{"--tunnel NAME", "--no-tunnel"}},
	}
	for _, tc := range cases {
		for _, want := range tc.want {
			if !strings.Contains(tc.help, want) {
				t.Errorf("help missing %q:\n%s", want, tc.help)
			}
		}
	}
}

// pathInList reports whether paths contains want.
func pathInList(paths []string, want string) bool {
	for _, p := range paths {
		if p == want {
			return true
		}
	}
	return false
}

// TestAliasTunnelCarriesDownloadUploadQemu: every resolve()-based server command
// reaches the tunnel peer, not the alias's server. None of these commands has a
// tunnel branch; the client's dial seam carries them.
func TestAliasTunnelCarriesDownloadUploadQemu(t *testing.T) {
	world, _ := seedTunnelAliases(t)
	dir := t.TempDir()

	local := filepath.Join(dir, "hello.txt")
	res := runAliasCLI(t, "--alias", "work", "download", "/pod/hello.txt", local)
	if res.err != nil {
		t.Fatalf("download error = %v (stderr=%s)", res.err, res.stderr)
	}
	data, err := os.ReadFile(local)
	if err != nil || string(data) != "hello" {
		t.Fatalf("downloaded = %q (err %v), want hello", data, err)
	}

	src := filepath.Join(dir, "up.txt")
	if err := os.WriteFile(src, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	res = runAliasCLI(t, "--alias", "work", "upload", src, "/pod/uploaded.txt")
	if res.err != nil {
		t.Fatalf("upload error = %v (stderr=%s)", res.err, res.stderr)
	}

	res = runAliasCLI(t, "--alias", "work", "qemu", "status")
	if res.err != nil {
		t.Fatalf("qemu status error = %v (stderr=%s)", res.err, res.stderr)
	}

	podPaths := world.podPathList()
	for _, want := range []string{
		"/api/files/download",
		"/api/files/upload/init",
		"/api/files/upload/chunk",
		"/api/files/upload/complete",
		"/api/remote-agent/qemu/status/stream",
	} {
		if !pathInList(podPaths, want) {
			t.Errorf("pod saw no %s (paths=%v)", want, podPaths)
		}
	}
	if world.dialCount() == 0 {
		t.Fatal("no tunnel dial was opened")
	}
	ownerPaths := world.ownerPathList()
	for _, p := range []string{"/api/files/download", "/api/files/upload/init", "/api/remote-agent/qemu/status/stream"} {
		if pathInList(ownerPaths, p) {
			t.Errorf("owner saw %s; the command did not go through the tunnel", p)
		}
	}
}

// TestAliasTunnelNoTunnelOptsOut: --no-tunnel ignores the alias's recorded
// tunnel and talks to its server directly.
func TestAliasTunnelNoTunnelOptsOut(t *testing.T) {
	world, _ := seedTunnelAliases(t)
	res := runAliasCLI(t, "--alias", "work", "--no-tunnel", "ping")
	if res.err != nil {
		t.Fatalf("ping --no-tunnel error = %v (stderr=%s)", res.err, res.stderr)
	}
	if world.pingCount() != 1 || world.dialCount() != 0 {
		t.Fatalf("owner pings = %d dials = %d, want a direct ping", world.pingCount(), world.dialCount())
	}
}

// TestTunnelOwnerAdminDefaultsToOwner: the Tunnel Service admin commands manage
// the owner that hosts peers, so the alias's recorded tunnel does not apply;
// an explicit --tunnel routes them to the peer's own service.
func TestTunnelOwnerAdminDefaultsToOwner(t *testing.T) {
	world, _ := seedTunnelAliases(t)
	res := runAliasCLI(t, "--alias", "work", "service", "--sys", "tunnel", "status")
	if res.err != nil {
		t.Fatalf("tunnel status error = %v (stderr=%s)", res.err, res.stderr)
	}
	if world.dialCount() != 0 {
		t.Fatalf("dials = %d, want the owner's Tunnel Service", world.dialCount())
	}
	if !pathInList(world.ownerPathList(), "/api/tunnel/status") {
		t.Fatalf("owner tunnel status not called: %v", world.ownerPathList())
	}
	if pathInList(world.podPathList(), "/api/tunnel/status") {
		t.Fatalf("pod tunnel status called: %v", world.podPathList())
	}

	peerWorld, _ := seedTunnelAliases(t)
	res = runAliasCLI(t, "--alias", "work", "--tunnel", "work.dev", "service", "--sys", "tunnel", "status")
	if res.err != nil {
		t.Fatalf("tunnel status --tunnel error = %v (stderr=%s)", res.err, res.stderr)
	}
	if !pathInList(peerWorld.podPathList(), "/api/tunnel/status") {
		t.Fatalf("pod tunnel status not called: %v", peerWorld.podPathList())
	}
}

// TestAliasTunnelCarriesEventBusListen: the listener's WebSocket follows the
// alias's tunnel instead of dialling the alias's server.
func TestAliasTunnelCarriesEventBusListen(t *testing.T) {
	world, _ := seedTunnelAliases(t)
	res := runAliasCLI(t, "--alias", "work", "event-bus", "listen", "--max-events", "1")
	if res.err != nil {
		t.Fatalf("event-bus listen error = %v (stderr=%s)", res.err, res.stderr)
	}
	if !strings.Contains(res.stdout, "test.event") {
		t.Fatalf("event-bus stdout = %q, want the pod event", res.stdout)
	}
	if !pathInList(world.podPathList(), "/api/event-bus/ws") {
		t.Fatalf("pod saw no event-bus websocket: %v", world.podPathList())
	}
	if pathInList(world.ownerPathList(), "/api/event-bus/ws") {
		t.Fatalf("owner saw the event-bus websocket: %v", world.ownerPathList())
	}
	if world.dialCount() == 0 {
		t.Fatal("no tunnel dial was opened")
	}
}

// TestAgentProxyLineFollowsTunnel: a browser cannot reach the peer, so a
// tunneled session says so instead of printing the alias's server URL.
func TestAgentProxyLineFollowsTunnel(t *testing.T) {
	direct := client.New("https://owner.example", "")
	line, warning := agentProxyLine(direct, "sess-1")
	if warning != "" || line != "https://owner.example/api/custom-agents/sessions/sess-1/proxy" {
		t.Fatalf("direct line = %q, warning = %q", line, warning)
	}

	tunnelled := client.New("https://owner.example", "")
	if err := tunnelled.UseTunnel("work.dev"); err != nil {
		t.Fatalf("UseTunnel: %v", err)
	}
	line, warning = agentProxyLine(tunnelled, "sess-1")
	if warning == "" {
		t.Fatal("tunnelled proxy line has no warning")
	}
	if strings.Contains(line, "https://") || !strings.Contains(line, "/api/custom-agents/sessions/sess-1/proxy") {
		t.Fatalf("tunnelled line = %q, want the peer path without the owner URL", line)
	}
}
