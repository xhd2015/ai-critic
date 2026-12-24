package agentcli

import (
	"bytes"
	"encoding/json"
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
