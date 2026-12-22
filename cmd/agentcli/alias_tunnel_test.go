package agentcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/cmd/agentcli/testhooks"
	"github.com/xhd2015/ai-critic/server/tunnel"
)

// aliasTunnelServer records what reached a server: a direct exec (/api/exec), a
// tunneled one (/api/tunnel/exec), or a ping. Both exec endpoints answer with a
// successful NDJSON stream, so the client path completes for real.
type aliasTunnelServer struct {
	*httptest.Server

	mu       sync.Mutex
	direct   [][]string
	tunneled [][]string
	tunnels  []string
	pings    int
	stdout   string
}

func newAliasTunnelServer(t *testing.T) *aliasTunnelServer {
	t.Helper()
	s := &aliasTunnelServer{stdout: "executed\n"}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ping":
			s.mu.Lock()
			s.pings++
			s.mu.Unlock()
			w.Write([]byte("pong"))
		case "/api/exec":
			var req client.ExecRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode direct exec request: %v", err)
				return
			}
			s.mu.Lock()
			s.direct = append(s.direct, req.Argv)
			s.mu.Unlock()
			writeTestExecEvent(t, w, client.ExecEvent{Type: "stdout", Data: s.stdout})
			writeTestExecEvent(t, w, client.ExecEvent{Type: "exit"})
		case "/api/tunnel/exec":
			var req tunnel.ExecRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode tunnel exec request: %v", err)
				return
			}
			s.mu.Lock()
			s.tunnels = append(s.tunnels, req.Tunnel)
			s.tunneled = append(s.tunneled, req.Argv)
			s.mu.Unlock()
			if len(req.Stdin) > 0 {
				w.Header().Set("X-Exec-Stdin", strconv.Itoa(len(req.Stdin)))
			}
			writeTestExecEvent(t, w, client.ExecEvent{Type: "stdout", Data: s.stdout})
			writeTestExecEvent(t, w, client.ExecEvent{Type: "exit"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Server.Close)
	return s
}

func (s *aliasTunnelServer) snapshot() (direct, tunneled [][]string, tunnels []string, pings int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]string(nil), s.direct...), append([][]string(nil), s.tunneled...), append([]string(nil), s.tunnels...), s.pings
}

// seedTunnelAliases gives a subtest its own HOME and one fake server carrying two
// aliases: "work" records tunnel work.dev, "plain" records none. The server's
// token is saved, so neither alias warns.
func seedTunnelAliases(t *testing.T) (*aliasTunnelServer, string) {
	t.Helper()
	aliasTestEnv(t)
	srv := newAliasTunnelServer(t)
	if res := runAliasCLIStdin(t, "tok\n", "config", "set", "--server", srv.URL, "--token-stdin"); res.err != nil {
		t.Fatalf("config set token error = %v (stderr=%s)", res.err, res.stderr)
	}
	if res := runAliasCLI(t, "alias", "add", "work", "--server", srv.URL, "--tunnel", "work.dev"); res.err != nil {
		t.Fatalf("alias add work error = %v (stderr=%s)", res.err, res.stderr)
	}
	if res := runAliasCLI(t, "alias", "add", "plain", "--server", srv.URL); res.err != nil {
		t.Fatalf("alias add plain error = %v (stderr=%s)", res.err, res.stderr)
	}
	return srv, srv.URL
}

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
// commands that use one: --tunnel wins, the alias's recorded tunnel applies when
// --tunnel is absent, and the two must name the same peer.
func TestAliasTunnelResolution(t *testing.T) {
	t.Run("alias records the tunnel", func(t *testing.T) {
		srv, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec through the alias error = %v (stderr=%s)", res.err, res.stderr)
		}
		if res.stdout != "executed\n" {
			t.Fatalf("stdout = %q", res.stdout)
		}
		direct, tunneled, tunnels, _ := srv.snapshot()
		if len(direct) != 0 {
			t.Fatalf("the direct exec endpoint was called: %v", direct)
		}
		if len(tunneled) != 1 || strings.Join(tunneled[0], " ") != "echo hi" {
			t.Fatalf("tunneled argvs = %v", tunneled)
		}
		if len(tunnels) != 1 || tunnels[0] != "work.dev" {
			t.Fatalf("tunnels = %v, want [work.dev]", tunnels)
		}
	})

	t.Run("the same name on both is allowed", func(t *testing.T) {
		srv, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "--tunnel", "work.dev", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec error = %v (stderr=%s)", res.err, res.stderr)
		}
		_, tunneled, tunnels, _ := srv.snapshot()
		if len(tunneled) != 1 || tunnels[0] != "work.dev" {
			t.Fatalf("tunnels = %v tunneled = %v", tunnels, tunneled)
		}
	})

	t.Run("two different names are refused", func(t *testing.T) {
		srv, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "--tunnel", "prod", "exec", "echo", "hi")
		want := `--tunnel "prod" does not match tunnel "work.dev" recorded on alias "work" (omit --tunnel, or run 'remote-agent alias update work --tunnel prod')`
		if res.err == nil || res.err.Error() != want {
			t.Fatalf("err = %v, want %q", res.err, want)
		}
		direct, tunneled, _, _ := srv.snapshot()
		if len(direct) != 0 || len(tunneled) != 0 {
			t.Fatalf("a refused tunnel still reached the server: direct=%v tunneled=%v", direct, tunneled)
		}
	})

	t.Run("explicit tunnel on an alias without one", func(t *testing.T) {
		srv, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "plain", "--tunnel", "work.dev", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec error = %v (stderr=%s)", res.err, res.stderr)
		}
		direct, tunneled, tunnels, _ := srv.snapshot()
		if len(direct) != 0 || len(tunneled) != 1 || tunnels[0] != "work.dev" {
			t.Fatalf("direct=%v tunneled=%v tunnels=%v", direct, tunneled, tunnels)
		}
	})

	t.Run("alias without a tunnel stays direct", func(t *testing.T) {
		srv, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "plain", "exec", "echo", "hi")
		if res.err != nil {
			t.Fatalf("exec error = %v (stderr=%s)", res.err, res.stderr)
		}
		direct, tunneled, _, _ := srv.snapshot()
		if len(direct) != 1 || len(tunneled) != 0 {
			t.Fatalf("direct=%v tunneled=%v", direct, tunneled)
		}
	})

	t.Run("commands without a tunnel ignore the alias record", func(t *testing.T) {
		srv, _ := seedTunnelAliases(t)
		res := runAliasCLI(t, "--alias", "work", "ping")
		if res.err != nil {
			t.Fatalf("ping error = %v (stderr=%s)", res.err, res.stderr)
		}
		_, tunneled, _, pings := srv.snapshot()
		if pings != 1 || len(tunneled) != 0 {
			t.Fatalf("pings = %d tunneled = %v, want a direct ping", pings, tunneled)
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

// TestAliasTunnelInteractiveExec: a live session cannot cross a tunnel. An
// alias's recorded tunnel yields to a direct session with a note; an explicit
// --tunnel is still refused.
func TestAliasTunnelInteractiveExec(t *testing.T) {
	var stderr bytes.Buffer
	if err := applyInteractiveTunnel("work.dev", "work", &stderr); err != nil {
		t.Fatalf("alias tunnel interactive error = %v", err)
	}
	requireContains(t, stderr.String(), `note: alias "work" records tunnel "work.dev"; an interactive session runs directly on the server`, "note")

	stderr.Reset()
	err := applyInteractiveTunnel("work.dev", "", &stderr)
	if err == nil || !strings.Contains(err.Error(), "exec: --tunnel does not support interactive PTY sessions") {
		t.Fatalf("explicit tunnel interactive err = %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("an explicit refusal wrote a note: %q", stderr.String())
	}

	if err := applyInteractiveTunnel("", "", &stderr); err != nil {
		t.Fatalf("no tunnel error = %v", err)
	}
}

// aliasPeerServer answers /api/tunnel/exec by running the gitp2p peer helper
// in-process (the way a real tunnel peer would) and rejects every other path,
// so a test can prove gitp2p went through the tunnel and nowhere else.
type aliasPeerServer struct {
	*httptest.Server

	env gitp2pPeerEnv

	mu    sync.Mutex
	argvs [][]string
	paths []string
}

func newAliasPeerServer(t *testing.T, env gitp2pPeerEnv) *aliasPeerServer {
	t.Helper()
	s := &aliasPeerServer{env: env}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		if r.URL.Path != "/api/tunnel/exec" {
			t.Errorf("unexpected request %s %s (gitp2p must go through the tunnel)", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var req tunnel.ExecRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode tunnel exec request: %v", err)
			return
		}
		s.mu.Lock()
		s.argvs = append(s.argvs, req.Argv)
		s.mu.Unlock()
		if req.Tunnel != "work.dev" || len(req.Argv) < 3 || req.Argv[1] != gitp2pPeerCommand {
			t.Errorf("tunnel exec came in wrong: tunnel=%q argv=%q", req.Tunnel, req.Argv)
			http.Error(w, "unexpected tunnel request", http.StatusBadRequest)
			return
		}
		var out, errOut bytes.Buffer
		code := 0
		if err := runGitP2PPeerWith(s.env, req.Argv[2:], bytes.NewReader(req.Stdin), &out, &errOut); err != nil {
			fmt.Fprintln(&errOut, err.Error())
			code = 1
		}
		if len(req.Stdin) > 0 {
			w.Header().Set("X-Exec-Stdin", strconv.Itoa(len(req.Stdin)))
		}
		if out.Len() > 0 {
			writeTestExecEvent(t, w, client.ExecEvent{Type: "stdout", Data: out.String()})
		}
		if errOut.Len() > 0 {
			writeTestExecEvent(t, w, client.ExecEvent{Type: "stderr", Data: errOut.String()})
		}
		writeTestExecEvent(t, w, client.ExecEvent{Type: "exit", Code: code})
	}))
	t.Cleanup(s.Server.Close)
	return s
}

// TestAliasTunnelRoutesGitP2PThroughThePeer: an alias that records a tunnel
// makes plain `gitp2p status` use it — the peer answers hello and facts, and no
// direct /api/gitp2p request is made.
func TestAliasTunnelRoutesGitP2PThroughThePeer(t *testing.T) {
	// aliasTestEnv narrows PATH to the fake remote-agent; gitp2p needs git, so
	// the real PATH stays behind it (the fake still resolves first).
	origPath := os.Getenv("PATH")
	aliasTestEnv(t)
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+origPath)
	t.Setenv("DEVNET_HOME", t.TempDir())
	peerEnv, root := peerTestEnv(t)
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

	srv := newAliasPeerServer(t, peerEnv)
	if res := runAliasCLIStdin(t, "tok\n", "config", "set", "--server", srv.URL, "--token-stdin"); res.err != nil {
		t.Fatalf("config set token error = %v (stderr=%s)", res.err, res.stderr)
	}
	if res := runAliasCLI(t, "alias", "add", "work", "--server", srv.URL, "--tunnel", "work.dev"); res.err != nil {
		t.Fatalf("alias add error = %v (stderr=%s)", res.err, res.stderr)
	}

	res := runAliasCLI(t, "--alias", "work", "gitp2p", "--local", local, "--remote", remote, "status")
	if res.err != nil {
		t.Fatalf("gitp2p status error = %v\nstdout: %s\nstderr: %s", res.err, res.stdout, res.stderr)
	}
	requireContains(t, res.stdout, "tunnel   work.dev", "status stdout")
	requireContains(t, res.stdout, "remote   "+head[:9], "status stdout")

	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, p := range srv.paths {
		if !strings.HasPrefix(p, "/api/tunnel/") {
			t.Fatalf("gitp2p talked to %s instead of the tunnel", p)
		}
	}
	var ops []string
	for _, argv := range srv.argvs {
		ops = append(ops, argv[2])
	}
	if strings.Join(ops, ",") != "hello,request" {
		t.Fatalf("peer operations = %v, want hello then a facts request", ops)
	}
}

// TestAliasTunnelHelpDocumentsTheRecord: the help says what --tunnel records and
// where the peer is looked up.
func TestAliasTunnelHelpDocumentsTheRecord(t *testing.T) {
	cases := []struct {
		help string
		want []string
	}{
		{aliasHelp, []string{"--tunnel NAME", "exec and gitp2p", "the tunnel lives in the store"}},
		{aliasAddHelp, []string{"--tunnel NAME", "this machine's server", "http://localhost:23712", "remote-agent alias add devpod --tunnel work.dev"}},
		{aliasUpdateHelp, []string{"--tunnel NAME", "--no-tunnel", "embeds neither the server nor the tunnel"}},
		{aliasListHelp, []string{"recorded tunnel"}},
	}
	for _, tc := range cases {
		for _, want := range tc.want {
			if !strings.Contains(tc.help, want) {
				t.Errorf("help missing %q:\n%s", want, tc.help)
			}
		}
	}
}
