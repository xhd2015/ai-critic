package agentcli

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// embeddedGitP2PServer is a real gitp2p API (the same handler the server
// mounts) over a temporary root, so an in-process run exercises every request.
func embeddedGitP2PServer(t *testing.T) (serverURL string, root string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(gitp2p.NewHTTPHandler(gitp2p.HTTPOptions{
		Repos:     []string{root},
		CacheRoot: filepath.Join(root, "cache"),
	}))
	t.Cleanup(srv.Close)
	return srv.URL, root
}

// TestRunRemoteGitP2PUsesTheHostsStore is the embedder contract: a host that
// passes Remote.GitP2P owns the owner id and the cache location, and the run
// writes nothing into the CLI's own ~/.ai-critic or ~/.devnet.
func TestRunRemoteGitP2PUsesTheHostsStore(t *testing.T) {
	home := isolateGitP2PHome(t)
	serverURL, root := embeddedGitP2PServer(t)
	local := initGitRepo(t)
	remote := filepath.Join(root, "mirror", "demo")

	hostDir := filepath.Join(t.TempDir(), "devnet-like-host")
	scratch := filepath.Join(hostDir, "gitp2p-scratch")
	rc := Remote{
		Server: serverURL,
		GitP2P: GitP2POptions{
			ConfigFile:         filepath.Join(hostDir, "gitp2p.json"),
			OwnerID:            "host-agent",
			ScratchDir:         scratch,
			IgnoreLegacy:       true,
			DisableOwnerIDSeed: true,
		},
	}

	run := func(args ...string) (string, error) {
		var out, errOut bytes.Buffer
		err := RunRemote(rc, args, &out, &errOut)
		if err != nil {
			t.Fatalf("%v: %v\nstderr: %s", args, err, errOut.String())
		}
		return out.String(), nil
	}

	// First mirror creates the remote worktree and claims it as host-agent.
	if _, err := run("gitp2p", "mirror", "--local", local, "--remote", remote); err != nil {
		return
	}
	out, _ := run("gitp2p", "status", "--local", local, "--remote", remote, "--json")
	var report struct {
		Target  infoTarget    `json:"target"`
		Mapping *gitp2p.Owner `json:"mapping"`
		State   string        `json:"state"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("status json %q: %v", out, err)
	}
	if report.Mapping == nil || report.Mapping.OwnerID != "host-agent" {
		t.Fatalf("mapping = %+v, want owner_id host-agent (what the host passed)", report.Mapping)
	}
	if report.State != string(gitp2p.StateIdentical) {
		t.Fatalf("state = %q", report.State)
	}
	if _, err := os.Stat(filepath.Join(home, ".ai-critic", "remote-agent-gitp2p.json")); !os.IsNotExist(err) {
		t.Fatalf("the run wrote the CLI's own config (err %v)", err)
	}

	// A commit only the remote has forces a fetch into the host's cache.
	cmdRunGit(t, remote, "config", "user.email", "t@example.com")
	cmdRunGit(t, remote, "config", "user.name", "t")
	writeFile(t, remote, "a.txt", "peer\n")
	cmdRunGit(t, remote, "add", "-A")
	cmdRunGit(t, remote, "commit", "-q", "-m", "peer")

	var out2, errOut bytes.Buffer
	err := RunRemote(rc, []string{"gitp2p", "status", "--local", local, "--remote", remote}, &out2, &errOut)
	if ee, ok := IsExitError(err); !ok || ee.Code != 2 {
		t.Fatalf("status after a peer commit: err = %v (stderr %s), want exit 2", err, errOut.String())
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the fetch used no cache under the host's directory %s (entries %v, err %v)", scratch, entries, err)
	}
	for _, decoy := range []string{
		filepath.Join(home, ".ai-critic", "gitp2p-scratch"),
		filepath.Join(home, ".devnet"),
	} {
		if _, err := os.Stat(decoy); !os.IsNotExist(err) {
			t.Fatalf("the run touched %s (err %v)", decoy, err)
		}
	}
	if strings.Contains(out2.String(), "in sync") {
		t.Fatalf("stdout claims a sync that did not happen:\n%s", out2.String())
	}
}

// TestRunRemoteKeepsTheHostsSettingsThroughResolve: an embedder's resolver
// answers only server and token; it must not strip the other host settings.
func TestRunRemoteKeepsTheHostsSettingsThroughResolve(t *testing.T) {
	isolateGitP2PHome(t)
	hostDir := t.TempDir()
	rc := Remote{
		Resolve: func() (Remote, error) {
			return Remote{Server: "https://resolved.example", Token: "resolved-token"}, nil
		},
		DataDir: hostDir,
		GitP2P: GitP2POptions{
			OwnerID:    "resolved-host-agent",
			ScratchDir: filepath.Join(hostDir, "scratch"),
		},
	}
	seededRemote = &rc
	defer func() { seededRemote = nil }()
	cli, err := resolveClient("", 0, "", false, "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if cli.Server != "https://resolved.example" || cli.Token != "resolved-token" {
		t.Fatalf("client = %s %q, want the resolved server and token", cli.Server, cli.Token)
	}
	// The run's own accessor reads the seeded host settings, which a resolver
	// returning a bare Remote must not have wiped out.
	if got := gitp2pOptionsOf(); got.OwnerID != "resolved-host-agent" || got.ScratchDir != filepath.Join(hostDir, "scratch") {
		t.Fatalf("the resolver dropped the host's gitp2p settings: %+v", got)
	}
	if got := remoteDataDir(); got != hostDir {
		t.Fatalf("DataDir = %q, want %q", got, hostDir)
	}
}
