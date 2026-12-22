package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// TestGitP2PPeerHelloReportsTheRunnerAccount: hello names the account the helper
// runs as and whether it can act for another one. That answer is what decides
// whether --user can be honoured over a tunnel, so it has to be on the wire.
func TestGitP2PPeerHelloReportsTheRunnerAccount(t *testing.T) {
	env, root := peerTestEnv(t)
	var out, errOut bytes.Buffer
	if err := runGitP2PPeerWith(env, []string{"hello"}, nil, &out, &errOut); err != nil {
		t.Fatalf("hello: %v (stderr %q)", err, errOut.String())
	}
	var hello gitp2pPeerHello
	if err := json.Unmarshal(out.Bytes(), &hello); err != nil {
		t.Fatalf("decode hello %q: %v", out.String(), err)
	}
	if hello.Protocol != gitp2pPeerProtocol {
		t.Fatalf("protocol = %d, want %d", hello.Protocol, gitp2pPeerProtocol)
	}
	if hello.Runner != peerUserName() {
		t.Fatalf("runner = %q, want %q", hello.Runner, peerUserName())
	}
	if hello.CanSwitch != peerCanServeOtherUsers() {
		t.Fatalf("can_switch = %v, want %v (geteuid decides it)", hello.CanSwitch, peerCanServeOtherUsers())
	}
	if hello.Home == "" {
		t.Fatal("hello carries no home for the runner account")
	}
	if len(hello.AllowedRoots) == 0 || hello.AllowedRoots[0] != root {
		t.Fatalf("allowed roots = %q, want %q first", hello.AllowedRoots, root)
	}
}

// TestPeerServesTheTargetUsersHome: a path outside the configured roots is
// served when it belongs to the account the request names — that home is where
// "~" points and where a sync writes. A peer that cannot act for the account
// answers no, so the client reports the misconfiguration instead of failing on
// a chown later.
func TestPeerServesTheTargetUsersHome(t *testing.T) {
	_, root := peerTestEnv(t)
	me := peerUserName()
	myHome, err := gitp2p.ExpandUser("~", me)
	if err != nil || myHome == "" {
		t.Skip("no home for the current user")
	}
	env := gitp2pPeerEnv{repos: []string{root}, tempDir: t.TempDir()}
	inside := filepath.Join(myHome, "Projects", "demo")

	if !env.pathAllowedFor(inside, me) {
		t.Fatalf("%s was refused for its own account %q (roots %q)", inside, me, env.repos)
	}
	if env.pathAllowedFor(inside, "") {
		t.Fatal("a path outside the roots was served without naming its account")
	}
	if env.pathAllowedFor(inside, "someone-else-entirely") {
		t.Fatalf("a foreign account was served while the peer runs as %q", me)
	}
	// The configured roots stay authoritative: they need no account at all.
	if !env.pathAllowed(filepath.Join(root, "mirror", "demo")) {
		t.Fatal("a path under the configured roots was refused")
	}
	// A sibling that only shares a name prefix is not inside the home.
	if env.pathAllowedFor(myHome+"-backup/x", me) {
		t.Fatalf("%s-backup was treated as inside the home", myHome)
	}
}

// TestPeerRootsComeFromTheEnvironment: a host whose checkouts do not live under
// /work says where they are, so the peer serves them and nothing more.
func TestPeerRootsComeFromTheEnvironment(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	t.Setenv(peerRootsEnv, first+", "+second)

	env := defaultGitP2PPeerEnv()
	var got []string
	for _, r := range env.repos {
		if r == first || r == second {
			got = append(got, r)
		}
	}
	if len(got) != 2 {
		t.Fatalf("roots = %q, want both %q and %q from %s", env.repos, first, second, peerRootsEnv)
	}
	for _, r := range env.repos {
		if r == "/work/repos" || r == "/work/users" {
			t.Fatalf("roots = %q: the /work defaults must give way to %s", env.repos, peerRootsEnv)
		}
	}
}

// TestTunnelFetchNamesTheTargetAccount: the peer expands "~" for the account the
// run serves, so the fetch request has to carry it — the runner's own home is
// not where a --user run writes.
func TestTunnelFetchNamesTheTargetAccount(t *testing.T) {
	var sent []gitp2pPeerFetchRequest
	run := func(_ string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
		if len(argv) < 3 || argv[2] != "fetch" {
			return 2, io.EOF
		}
		var req gitp2pPeerFetchRequest
		if err := json.Unmarshal(stdin, &req); err != nil {
			return 1, err
		}
		sent = append(sent, req)
		return 1, io.EOF // stop before the local git fetch
	}
	hello := gitp2pPeerHello{Protocol: gitp2pPeerProtocol, Runner: "root", Home: "/root", CanSwitch: true, Binary: "/usr/local/bin/remote-agent"}
	ep, err := newTunnelGitP2PEndpoint(func(tunnel string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
		if len(argv) >= 3 && argv[2] == "hello" {
			return 0, writePeerJSON(stdout, hello)
		}
		return run(tunnel, argv, stdin, stdout, stderr)
	}, &gitP2PArgs{Tunnel: "work.dev", User: "modern-go"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	_ = ep.FetchCommit(context.Background(), "~/Projects/demo", "abc123", t.TempDir(), true)
	if len(sent) != 1 {
		t.Fatalf("fetch requests = %d, want 1", len(sent))
	}
	if sent[0].User != "modern-go" {
		t.Fatalf("fetch user = %q, want modern-go", sent[0].User)
	}
	if sent[0].Repo != "~/Projects/demo" {
		t.Fatalf("fetch repo = %q", sent[0].Repo)
	}
}

// TestRootPeerServesTwoAccounts drives one root peer twice with two different
// --user values: both runs reach the peer, each carrying its own account, so a
// single peer per host is enough. (A non-root peer cannot do this, which is what
// TestTunnelPeerUserRules covers.)
func TestRootPeerServesTwoAccounts(t *testing.T) {
	peerEnv, root := peerTestEnv(t)
	var requests []gitp2pPeerRequest
	run := func(_ string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
		if len(argv) < 3 {
			return 2, io.EOF
		}
		switch argv[2] {
		case "hello":
			return 0, writePeerJSON(stdout, gitp2pPeerHello{
				Protocol: gitp2pPeerProtocol, Runner: "root", Home: "/root",
				CanSwitch: true, Binary: "/usr/local/bin/remote-agent",
			})
		case "request":
			var req gitp2pPeerRequest
			if err := json.Unmarshal(stdin, &req); err != nil {
				return 1, err
			}
			requests = append(requests, req)
			return 0, writePeerJSON(stdout, gitp2pPeerResponse{Status: http.StatusOK, Body: []byte(`{"state":"missing"}`)})
		}
		return 2, io.EOF
	}
	_ = peerEnv
	for _, user := range []string{"modern-go", "codelens-dev"} {
		ep, err := newTunnelGitP2PEndpoint(run, &gitP2PArgs{Tunnel: "work.dev", User: user})
		if err != nil {
			t.Fatalf("--user %s: %v", user, err)
		}
		if _, err := (&httpFacts{ep: ep, user: user}).Facts(context.Background(), "~/Projects/demo", gitp2p.FactsRequest{}); err != nil {
			t.Fatalf("facts as %s: %v", user, err)
		}
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want one per account", len(requests))
	}
	for i, want := range []string{"modern-go", "codelens-dev"} {
		var body struct {
			User string `json:"user"`
		}
		if err := json.Unmarshal(requests[i].Body, &body); err != nil {
			t.Fatalf("request %d body %q: %v", i, requests[i].Body, err)
		}
		if body.User != want {
			t.Fatalf("request %d user = %q, want %q (one peer, two accounts)", i, body.User, want)
		}
		if !strings.HasPrefix(requests[i].Path, "/api/gitp2p/") {
			t.Fatalf("request %d path = %q", i, requests[i].Path)
		}
	}
	_ = root
}

// TestExecRefusesTmpCredentialsOverTunnel: a tunnel forwards argv and stdin
// only, so a credential installed on the server would never reach the peer.
// Saying so beats running the command without the file it expects.
func TestExecRefusesTmpCredentialsOverTunnel(t *testing.T) {
	dir := t.TempDir()
	cred := filepath.Join(dir, "token.txt")
	if err := os.WriteFile(cred, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	err := RunWithWriters(RemoteProfile(), []string{
		"--tunnel", "work.dev", "exec", "--with-tmp-credential", cred + ":~/.token", "hostname",
	}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "--with-tmp-credential is not supported through --tunnel") {
		t.Fatalf("err = %v, want the tunnel credential refusal", err)
	}
}

// TestExecTunnelUserHelp: the help has to say that --user depends on how the
// peer was registered, or the limitation reads as a bug.
func TestExecTunnelUserHelp(t *testing.T) {
	for _, want := range []string{
		"--user\n                                 needs a peer registered as root",
		"--with-tmp-credential is not supported",
		"an --alias may record a tunnel",
	} {
		if !strings.Contains(execHelp, want) {
			t.Errorf("exec help missing %q", want)
		}
	}
}

// TestGitP2PHelpExplainsTunnelUsers: gitp2p's help says what a root peer buys.
func TestGitP2PHelpExplainsTunnelUsers(t *testing.T) {
	for _, want := range []string{"registered as root it serves any --user", "registered as\n                an ordinary account it serves only that account"} {
		if !strings.Contains(gitp2pHelp, want) {
			t.Errorf("gitp2p help missing %q", want)
		}
	}
}

// TestTunnelFactsUseTheRequestedUser is the seam the whole model rests on: the
// facts call for a --user run carries that user, which is what makes the peer
// expand "~" into that account's home.
func TestTunnelFactsUseTheRequestedUser(t *testing.T) {
	var got []byte
	run := func(_ string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
		if len(argv) >= 3 && argv[2] == "hello" {
			return 0, writePeerJSON(stdout, gitp2pPeerHello{Protocol: gitp2pPeerProtocol, Runner: "root", CanSwitch: true, Binary: "b"})
		}
		var req gitp2pPeerRequest
		if err := json.Unmarshal(stdin, &req); err != nil {
			return 1, err
		}
		got = req.Body
		return 0, writePeerJSON(stdout, gitp2pPeerResponse{Status: http.StatusOK, Body: []byte(`{"state":"missing","path":"/work/users/modern-go/Projects/demo"}`)})
	}
	ep, err := newTunnelGitP2PEndpoint(run, &gitP2PArgs{Tunnel: "work.dev", User: "modern-go"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	facts, err := (&httpFacts{ep: ep, user: "modern-go"}).Facts(context.Background(), "~/Projects/demo", gitp2p.FactsRequest{})
	if err != nil {
		t.Fatalf("facts: %v", err)
	}
	if facts.Path != "/work/users/modern-go/Projects/demo" {
		t.Fatalf("facts path = %q", facts.Path)
	}
	var body struct {
		User string `json:"user"`
	}
	if err := json.Unmarshal(got, &body); err != nil {
		t.Fatalf("decode facts request %q: %v", got, err)
	}
	if body.User != "modern-go" {
		t.Fatalf("facts request user = %q, want modern-go", body.User)
	}
}

// TestTunnelEndpointUserFieldIsWhatTheRunServes: the endpoint keeps the account
// the run serves (--user) apart from the account the peer runs as, so the fetch
// and the printed target agree.
func TestTunnelEndpointUserFieldIsWhatTheRunServes(t *testing.T) {
	hello := gitp2pPeerHello{Protocol: gitp2pPeerProtocol, Runner: "root", Home: "/root", CanSwitch: true, Binary: "b"}
	calls := 0
	parsed := &gitP2PArgs{Tunnel: "work.dev", User: "modern-go"}
	ep, err := newTunnelGitP2PEndpoint(fakeHelloRunner(t, &calls, hello), parsed)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if ep.runner != "root" || ep.user != "modern-go" {
		t.Fatalf("runner = %q, target user = %q", ep.runner, ep.user)
	}
	if parsed.User != "modern-go" {
		t.Fatalf("parsed.User = %q, want the account the run serves", parsed.User)
	}
}

// TestPeerGitTrustsTheRepoItServes: a peer running as root works in another
// account's checkout, where git refuses to run without a safe.directory
// exception. The exception travels with the invocation, not in a machine-wide
// config, so one peer can serve any number of accounts.
func TestPeerGitTrustsTheRepoItServes(t *testing.T) {
	repo := t.TempDir()
	args := safeDirArgs(repo)
	if len(args) != 2 || args[0] != "-c" || !strings.HasPrefix(args[1], "safe.directory=") {
		t.Fatalf("safeDirArgs = %q, want -c safe.directory=<abs>", args)
	}
	if want := "safe.directory=" + repo; args[1] != want {
		t.Fatalf("safeDirArgs = %q, want %q", args, want)
	}
	if got := safeDirArgs(""); got != nil {
		t.Fatalf("safeDirArgs(\"\") = %q, want nil", got)
	}
}
