package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// peerTestEnv is a peer whose roots, cache and temp directory are all
// temporary: the helper runs against directories the test owns instead of the
// pod's /work/repos.
func peerTestEnv(t *testing.T) (gitp2pPeerEnv, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	cache := filepath.Join(root, "cache")
	for _, dir := range []string{root, cache} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return gitp2pPeerEnv{repos: []string{root}, cacheRoot: cache, tempDir: t.TempDir()}, root
}

// inProcessPeerRunner runs the helper the way a tunnel peer would: the same
// argv, stdin and stdout, in this process, against env's directories.
func inProcessPeerRunner(t *testing.T, env gitp2pPeerEnv) gitp2pPeerRunner {
	t.Helper()
	return func(_ string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
		if len(argv) < 2 || argv[0] == "" || argv[1] != gitp2pPeerCommand {
			return 2, fmt.Errorf("unexpected peer argv %q", argv)
		}
		if err := runGitP2PPeerWith(env, argv[2:], bytes.NewReader(stdin), stdout, stderr); err != nil {
			fmt.Fprintln(stderr, err.Error())
			return 1, nil
		}
		return 0, nil
	}
}

// tunnelTestEndpoint connects to env's in-process peer the way runGitP2P does.
func tunnelTestEndpoint(t *testing.T, env gitp2pPeerEnv) *tunnelGitP2PEndpoint {
	t.Helper()
	parsed := &gitP2PArgs{Tunnel: "work.dev"}
	ep, err := newTunnelGitP2PEndpoint(inProcessPeerRunner(t, env), parsed)
	if err != nil {
		t.Fatalf("connect to peer: %v", err)
	}
	if ep.binary == "" {
		t.Fatal("the peer's binary was not resolved")
	}
	return ep
}

// withPeerLimits lowers the inline/chunk limits so the chunked upload path runs
// on payloads a test can read.
func withPeerLimits(t *testing.T, inline, chunk int) {
	t.Helper()
	oldInline, oldChunk := gitp2pPeerInlineLimit, gitp2pPeerChunkSize
	gitp2pPeerInlineLimit, gitp2pPeerChunkSize = inline, chunk
	t.Cleanup(func() { gitp2pPeerInlineLimit, gitp2pPeerChunkSize = oldInline, oldChunk })
}

func peerChunkOp(t *testing.T, env gitp2pPeerEnv, id string, offset int, data []byte) (map[string]any, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	args := []string{"chunk", "--id", id, "--offset", strconv.Itoa(offset)}
	err := runGitP2PPeerWith(env, args, bytes.NewReader(data), &out, &errOut)
	if err != nil {
		return nil, err
	}
	var ack map[string]any
	if err := json.Unmarshal(out.Bytes(), &ack); err != nil {
		t.Fatalf("chunk reply %q: %v", out.String(), err)
	}
	return ack, nil
}

// TestGitP2PPeerHelloDescribesThePeer: the client has to learn who the peer is
// and where its own binary lives, before any other operation.
func TestGitP2PPeerHelloDescribesThePeer(t *testing.T) {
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
	if len(hello.AllowedRoots) != 1 || hello.AllowedRoots[0] != root {
		t.Fatalf("allowed roots = %q, want [%q]", hello.AllowedRoots, root)
	}
	if hello.Binary == "" {
		t.Fatal("hello carries no binary path")
	}
	if hello.Runner == "" && hello.Home == "" {
		t.Fatal("hello names neither the runner nor the home ~ expands to")
	}
}

// TestGitP2PPeerChunkAssembly: an uploaded body arrives in pieces, each at the
// offset it belongs to; a piece at the wrong offset is refused instead of
// being appended to a corrupt bundle.
func TestGitP2PPeerChunkAssembly(t *testing.T) {
	env, _ := peerTestEnv(t)
	const id = "abc123"
	path := env.tempPath(id)

	if ack, err := peerChunkOp(t, env, id, 0, []byte("hello ")); err != nil {
		t.Fatalf("first chunk: %v", err)
	} else if ack["offset"] != float64(6) || ack["size"] != float64(6) {
		t.Fatalf("first ack = %v", ack)
	}
	if ack, err := peerChunkOp(t, env, id, 6, []byte("world\n")); err != nil {
		t.Fatalf("second chunk: %v", err)
	} else if ack["offset"] != float64(12) || ack["size"] != float64(12) {
		t.Fatalf("second ack = %v", ack)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello world\n" {
		t.Fatalf("assembled body = %q", data)
	}

	// The offset must be where the peer stopped: appending at the wrong place
	// would silently interleave two bodies.
	_, err = peerChunkOp(t, env, id, 5, []byte("x"))
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("misplaced chunk err = %v, want an offset refusal", err)
	}

	// cleanup answers the request the body was meant for removing the rest,
	// and the id can be used again from offset 0.
	var out bytes.Buffer
	if err := runGitP2PPeerWith(env, []string{"cleanup", "--id", id}, nil, &out, io.Discard); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cleanup left %s behind (stat error %v)", path, err)
	}
	if ack, err := peerChunkOp(t, env, id, 0, []byte("again")); err != nil {
		t.Fatalf("chunk after cleanup: %v", err)
	} else if ack["size"] != float64(5) {
		t.Fatalf("ack after cleanup = %v", ack)
	}
}

// TestGitP2PPeerSweepsStaleTempBundles: a crashed client leaves uploaded bodies
// behind; the peer drops old ones and never touches anything else.
func TestGitP2PPeerSweepsStaleTempBundles(t *testing.T) {
	env, _ := peerTestEnv(t)
	write := func(name string, age time.Duration) string {
		p := filepath.Join(env.tempDir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := write(gitp2pPeerTempPrefix+"old.bundle", 48*time.Hour)
	fresh := write(gitp2pPeerTempPrefix+"fresh.bundle", time.Minute)
	unrelated := write("unrelated.bundle", 48*time.Hour)

	if err := rejectStaleTemp(env); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("the stale upload was not swept (stat error %v)", err)
	}
	for _, keep := range []string{fresh, unrelated} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("%s was removed: %v", keep, err)
		}
	}
}

// TestGitP2PPeerRequestRouting: the helper serves the gitp2p API in-process and
// nothing else, and validates what it is asked for.
func TestGitP2PPeerRequestRouting(t *testing.T) {
	env, _ := peerTestEnv(t)
	call := func(req gitp2pPeerRequest) (int, string, error) {
		payload, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		if err := runGitP2PPeerWith(env, []string{"request"}, bytes.NewReader(payload), &out, &errOut); err != nil {
			return 0, "", err
		}
		var resp gitp2pPeerResponse
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("decode response %q: %v", out.String(), err)
		}
		return resp.Status, string(resp.Body), nil
	}

	status, body, err := call(gitp2pPeerRequest{Method: http.MethodPost, Path: "/api/gitp2p/_repos/list"})
	if err != nil {
		t.Fatalf("repos list: %v", err)
	}
	if status != http.StatusOK || !strings.Contains(body, "cache_root") {
		t.Fatalf("repos list = %d %q", status, body)
	}

	// A route the handler does not know answers 404; the helper still reports
	// it as a response rather than an error, which is what the client renders.
	status, body, err = call(gitp2pPeerRequest{Method: http.MethodPost, Path: "/api/gitp2p/_cache/lookup", Body: []byte("{")})
	if err != nil {
		t.Fatalf("bad cache request: %v", err)
	}
	if status != http.StatusBadRequest {
		t.Fatalf("invalid cache request = %d %q, want 400", status, body)
	}

	if _, _, err := call(gitp2pPeerRequest{Path: "/api/files/home"}); err == nil || !strings.Contains(err.Error(), "only /api/gitp2p/ paths") {
		t.Fatalf("non-gitp2p path err = %v", err)
	}
	if _, _, err := call(gitp2pPeerRequest{Method: http.MethodDelete, Path: "/api/gitp2p/_repos/list"}); err == nil || !strings.Contains(err.Error(), "unsupported method") {
		t.Fatalf("delete method err = %v", err)
	}
	if _, _, err := call(gitp2pPeerRequest{Path: "/api/gitp2p/_repos/list", Body: []byte("{}"), ID: "abc"}); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("id and body err = %v", err)
	}
	if _, _, err := call(gitp2pPeerRequest{Path: "/api/gitp2p/_repos/list", ID: "../escape"}); err == nil || !strings.Contains(err.Error(), "invalid id") {
		t.Fatalf("invalid id err = %v", err)
	}
}

// TestTunnelEndpointUploadsBodiesInChunks: a request body above the inline
// limit is uploaded in pieces under an id, served from the assembled bytes and
// removed afterwards — the peer's temp dir must not keep it.
func TestTunnelEndpointUploadsBodiesInChunks(t *testing.T) {
	withPeerLimits(t, 32, 16)
	env, _ := peerTestEnv(t)
	ep := tunnelTestEndpoint(t, env)

	body := bytes.Repeat([]byte("x"), 100) // 32 < 100 → chunked, 16 bytes per piece
	resp, err := ep.Do(context.Background(), http.MethodPost, "/api/gitp2p/_repos/list", "application/json", bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("repos list through the peer: %v", err)
	}
	if resp.Status != http.StatusOK || !strings.Contains(string(resp.Body), "cache_root") {
		t.Fatalf("response = %d %q", resp.Status, resp.Body)
	}
	assertPeerTempEmpty(t, env)
}

// TestTunnelEndpointCarriesNoBodyInline: a small body travels inside the
// request, and a request without a body is not uploaded at all.
func TestTunnelEndpointCarriesNoBodyInline(t *testing.T) {
	env, _ := peerTestEnv(t)
	ep := tunnelTestEndpoint(t, env)
	payload, err := json.Marshal(gitp2p.CacheRequest{Origin: "https://example.com/x.git", Basename: "x"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ep.Do(context.Background(), http.MethodPost, "/api/gitp2p/_cache/lookup", "application/json", bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("cache lookup through the peer: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("cache lookup = %d %q", resp.Status, resp.Body)
	}
	if _, err := ep.Do(context.Background(), http.MethodPost, "/api/gitp2p/_repos/list", "application/json", nil, 0); err != nil {
		t.Fatalf("bodyless request: %v", err)
	}
	assertPeerTempEmpty(t, env)
}

// assertPeerTempEmpty fails when a body upload was left in the peer's temp dir.
func assertPeerTempEmpty(t *testing.T, env gitp2pPeerEnv) {
	t.Helper()
	entries, err := os.ReadDir(env.tempDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("peer temp dir still holds %s", e.Name())
	}
}

// fakeHelloRunner answers the connect handshake and fails every other
// operation, which is enough to test what the client makes of a peer identity.
func fakeHelloRunner(t *testing.T, calls *int, hello gitp2pPeerHello) gitp2pPeerRunner {
	t.Helper()
	return func(_ string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
		*calls++
		if len(argv) < 3 || argv[1] != gitp2pPeerCommand || argv[2] != "hello" {
			return 2, fmt.Errorf("unexpected operation %q", argv)
		}
		err := writePeerJSON(stdout, hello)
		if err != nil {
			return 1, err
		}
		return 0, nil
	}
}

// TestTunnelPeerUserRules: a peer that runs as root serves any account, so
// --user passes through; a peer that runs as an ordinary account can only serve
// itself, and names that one in the refusal.
func TestTunnelPeerUserRules(t *testing.T) {
	plainPeer := gitp2pPeerHello{Protocol: gitp2pPeerProtocol, Runner: "modern-go", Home: "/work/users/modern-go", Binary: "/usr/local/bin/remote-agent"}
	rootPeer := plainPeer
	rootPeer.Runner, rootPeer.Home, rootPeer.CanSwitch = "root", "/root", true

	t.Run("ordinary peer leaves the user unset", func(t *testing.T) {
		calls := 0
		parsed := &gitP2PArgs{Tunnel: "work.dev"}
		ep, err := newTunnelGitP2PEndpoint(fakeHelloRunner(t, &calls, plainPeer), parsed)
		if err != nil {
			t.Fatal(err)
		}
		if ep.runner != "modern-go" || ep.home != "/work/users/modern-go" || ep.canSwitchUsers {
			t.Fatalf("peer identity = runner %q home %q switch %v", ep.runner, ep.home, ep.canSwitchUsers)
		}
		if parsed.User != "" {
			t.Fatalf("--user was not given but the run adopted %q; the peer should only expand ~ for it", parsed.User)
		}
		if calls != 1 {
			t.Fatalf("hello called %d times", calls)
		}
	})

	t.Run("ordinary peer serves its own account", func(t *testing.T) {
		calls := 0
		parsed := &gitP2PArgs{Tunnel: "work.dev", User: "modern-go"}
		if _, err := newTunnelGitP2PEndpoint(fakeHelloRunner(t, &calls, plainPeer), parsed); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ordinary peer refuses another account", func(t *testing.T) {
		calls := 0
		parsed := &gitP2PArgs{Tunnel: "work.dev", User: "codelens-dev"}
		_, err := newTunnelGitP2PEndpoint(fakeHelloRunner(t, &calls, plainPeer), parsed)
		if err == nil {
			t.Fatal("--user codelens-dev was accepted by a modern-go peer")
		}
		for _, want := range []string{"--user codelens-dev", `tunnel peer "work.dev" runs as "modern-go"`, "cannot switch users", "register the peer as root"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
		}
	})

	t.Run("root peer accepts any account", func(t *testing.T) {
		for _, user := range []string{"", "modern-go", "codelens-dev", "root"} {
			calls := 0
			parsed := &gitP2PArgs{Tunnel: "work.dev", User: user}
			ep, err := newTunnelGitP2PEndpoint(fakeHelloRunner(t, &calls, rootPeer), parsed)
			if err != nil {
				t.Fatalf("--user %q refused by a root peer: %v", user, err)
			}
			if !ep.canSwitchUsers {
				t.Fatal("the root peer was not recorded as able to switch users")
			}
			if parsed.User != user {
				t.Fatalf("--user %q was rewritten to %q", user, parsed.User)
			}
			if ep.user != user {
				t.Fatalf("endpoint target user = %q, want %q (the peer expands ~ for it)", ep.user, user)
			}
		}
	})

	t.Run("protocol mismatch is refused", func(t *testing.T) {
		calls := 0
		newer := plainPeer
		newer.Protocol = gitp2pPeerProtocol + 1
		_, err := newTunnelGitP2PEndpoint(fakeHelloRunner(t, &calls, newer), &gitP2PArgs{Tunnel: "work.dev"})
		if err == nil || !strings.Contains(err.Error(), "protocol") {
			t.Fatalf("protocol mismatch err = %v", err)
		}
	})
}

// TestGitP2PPeerBinaryIsLookedUp: the peer resolves argv[0] with its own PATH,
// so a peer whose service PATH omits the install dir is retried by absolute
// path — and a peer that answers for real is never asked twice.
func TestGitP2PPeerBinaryIsLookedUp(t *testing.T) {
	hello := gitp2pPeerHello{Protocol: gitp2pPeerProtocol, Runner: "modern-go", Home: "/work/users/modern-go"}

	t.Run("falls back to the absolute path", func(t *testing.T) {
		var tried []string
		run := func(_ string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
			tried = append(tried, argv[0])
			if argv[0] == gitp2pPeerBinaries[0] {
				return 1, fmt.Errorf("server error: failed to resolve command: exec: %q: executable file not found in $PATH", argv[0])
			}
			if err := writePeerJSON(stdout, hello); err != nil {
				return 1, err
			}
			return 0, nil
		}
		ep, err := newTunnelGitP2PEndpoint(run, &gitP2PArgs{Tunnel: "work.dev"})
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		if ep.binary != gitp2pPeerBinaries[1] {
			t.Fatalf("binary = %q, want %q", ep.binary, gitp2pPeerBinaries[1])
		}
		if len(tried) != 2 {
			t.Fatalf("tried %q, want both candidates once", tried)
		}
	})

	t.Run("uses the peer's own path when hello names it", func(t *testing.T) {
		named := hello
		named.Binary = "/opt/remote-agent"
		calls := 0
		ep, err := newTunnelGitP2PEndpoint(fakeHelloRunner(t, &calls, named), &gitP2PArgs{Tunnel: "work.dev"})
		if err != nil {
			t.Fatal(err)
		}
		if ep.binary != "/opt/remote-agent" {
			t.Fatalf("binary = %q", ep.binary)
		}
	})

	t.Run("does not retry a peer that is not there", func(t *testing.T) {
		calls := 0
		run := func(_ string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
			calls++
			return 0, fmt.Errorf("dial tcp: connection refused")
		}
		if _, err := newTunnelGitP2PEndpoint(run, &gitP2PArgs{Tunnel: "work.dev"}); err == nil {
			t.Fatal("an unreachable peer was accepted")
		}
		if calls != 1 {
			t.Fatalf("hello called %d times, want 1", calls)
		}
	})
}

// TestTunnelEndpointMatchesHTTP: the two transports serve the same handler, so
// the facts a checkout reports must be identical however they were asked for.
func TestTunnelEndpointMatchesHTTP(t *testing.T) {
	env, root := peerTestEnv(t)
	repo := filepath.Join(root, "mirror", "demo")
	os.MkdirAll(repo, 0o755)
	cmdRunGit(t, repo, "init", "-q", ".")
	cmdRunGit(t, repo, "config", "user.email", "t@example.com")
	cmdRunGit(t, repo, "config", "user.name", "t")
	writeFile(t, repo, "a.txt", "a\n")
	cmdRunGit(t, repo, "add", "-A")
	cmdRunGit(t, repo, "commit", "-q", "-m", "init")

	server := httptest.NewServer(gitp2p.NewHTTPHandler(gitp2p.HTTPOptions{
		Repos:     []string{root},
		CacheRoot: env.cacheRoot,
	}))
	defer server.Close()
	httpEP := &httpGitP2PEndpoint{cli: client.New(server.URL, "")}
	tunnelEP := tunnelTestEndpoint(t, env)

	req := gitp2p.FactsRequest{Excludes: excludesWithDefaults(nil)}
	viaHTTP, err := (&httpFacts{ep: httpEP}).Facts(context.Background(), repo, req)
	if err != nil {
		t.Fatalf("facts over HTTP: %v", err)
	}
	viaTunnel, err := (&httpFacts{ep: tunnelEP, user: tunnelEP.user}).Facts(context.Background(), repo, req)
	if err != nil {
		t.Fatalf("facts through the peer: %v", err)
	}
	a, _ := json.Marshal(viaHTTP)
	b, _ := json.Marshal(viaTunnel)
	if string(a) != string(b) {
		t.Fatalf("the two transports disagree:\nhttp:   %s\ntunnel: %s", a, b)
	}
	if viaTunnel.Head == "" || viaTunnel.State != "repo" {
		t.Fatalf("tunnel facts = %s", b)
	}
}

// TestTunnelEndpointFetchCommit: the peer bundles the commit as base64, the
// client decodes it into a temp file and fetches it locally; the peer leaves
// neither a temp bundle nor a temporary ref behind.
func TestTunnelEndpointFetchCommit(t *testing.T) {
	env, root := peerTestEnv(t)
	repo := filepath.Join(root, "mirror", "demo")
	os.MkdirAll(repo, 0o755)
	cmdRunGit(t, repo, "init", "-q", ".")
	cmdRunGit(t, repo, "config", "user.email", "t@example.com")
	cmdRunGit(t, repo, "config", "user.name", "t")
	writeFile(t, repo, "a.txt", "a\n")
	cmdRunGit(t, repo, "add", "-A")
	cmdRunGit(t, repo, "commit", "-q", "-m", "init")
	out, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(string(out))

	dst := t.TempDir()
	cmdRunGit(t, dst, "init", "-q", ".")
	ep := tunnelTestEndpoint(t, env)
	if err := ep.FetchCommit(context.Background(), repo, sha, dst, true); err != nil {
		t.Fatalf("fetch through the peer: %v", err)
	}
	kind, err := exec.Command("git", "-C", dst, "cat-file", "-t", sha).Output()
	if err != nil {
		t.Fatalf("the commit did not arrive: %v", err)
	}
	if strings.TrimSpace(string(kind)) != "commit" {
		t.Fatalf("object %s is a %q", sha, kind)
	}
	refs, err := exec.Command("git", "-C", repo, "for-each-ref", "refs/gitp2p/").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(refs)) != "" {
		t.Fatalf("the peer left refs behind:\n%s", refs)
	}
	assertPeerTempEmpty(t, env)
}

// countingFetches records how the tunnel endpoint fetched, so a test can tell
// the fetch stage happened instead of guessing from the state alone.
type countingFetches struct {
	gitp2pEndpoint
	calls int
}

func (c *countingFetches) FetchCommit(ctx context.Context, remotePath, sha, dstDir string, quiet bool) error {
	c.calls++
	return c.gitp2pEndpoint.FetchCommit(ctx, remotePath, sha, dstDir, quiet)
}

// tunnelSyncOptions wires gitp2p onto one endpoint, exactly as syncOnce does
// with --tunnel: every seam is the tunnel transport.
func tunnelSyncOptions(ep gitp2pEndpoint, user, local, remote string) gitp2p.SyncOptions {
	return gitp2p.SyncOptions{
		Local:       local,
		Remote:      remote,
		User:        user,
		Source:      portableSource(local),
		OwnerID:     "test-owner",
		Host:        "test-host",
		Excludes:    excludesWithDefaults(nil),
		Force:       true,
		MaxBytes:    64 << 20,
		Facts:       &httpFacts{ep: ep, user: user},
		Fetcher:     &endpointFetcher{ep: ep, quiet: true},
		Uploader:    &httpUploader{ep: ep, quiet: true},
		Claimer:     &httpClaimer{ep: ep, user: user},
		Initializer: &httpInitializer{ep: ep, user: user, quiet: true},
	}
}

// TestGitP2PSyncThroughTunnelPeer drives a mirror the way --tunnel does: the
// worktree is created on the peer, a later commit is uploaded to it, and a
// commit only the peer has is fetched back for a comparison. Small chunk limits
// make every body travel the chunked path.
func TestGitP2PSyncThroughTunnelPeer(t *testing.T) {
	withPeerLimits(t, 64, 32)
	env, root := peerTestEnv(t)
	fetches := &countingFetches{gitp2pEndpoint: tunnelTestEndpoint(t, env)}
	local := initGitRepo(t)
	remote := filepath.Join(root, "mirror", "demo")
	opts := tunnelSyncOptions(fetches, fetches.user(), local, remote)

	// First run: the remote path does not exist, so it is created from a new
	// cache — lookup, cache upload, init stream, claim and sync all travel the
	// tunnel.
	res, err := gitp2p.Sync(context.Background(), opts)
	if err != nil {
		t.Fatalf("first mirror: %v", err)
	}
	if res.Init == nil {
		t.Fatalf("first mirror did not initialise the remote worktree (action %q)", res.Action)
	}
	if res.Init.Worktree.Path != remote {
		t.Fatalf("initialised %q, want %q", res.Init.Worktree.Path, remote)
	}
	got, err := os.ReadFile(filepath.Join(remote, "a.txt"))
	if err != nil {
		t.Fatalf("the worktree was not created on the peer: %v", err)
	}
	if string(got) != "a\n" {
		t.Fatalf("remote a.txt = %q", got)
	}

	// A local commit uploads to the worktree the first run created.
	writeFile(t, local, "a.txt", "b\n")
	cmdRunGit(t, local, "add", "-A")
	cmdRunGit(t, local, "commit", "-q", "-m", "second")
	if _, err := gitp2p.Sync(context.Background(), opts); err != nil {
		t.Fatalf("second mirror: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(remote, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "b\n" {
		t.Fatalf("remote a.txt after the second mirror = %q", got)
	}

	// A commit only the peer has: comparing needs its objects, which arrive as
	// a bundle through FetchCommit.
	cmdRunGit(t, remote, "config", "user.email", "t@example.com")
	cmdRunGit(t, remote, "config", "user.name", "t")
	writeFile(t, remote, "a.txt", "c\n")
	cmdRunGit(t, remote, "add", "-A")
	cmdRunGit(t, remote, "commit", "-q", "-m", "peer")
	status := opts
	status.DryRun = true
	res, err = gitp2p.Sync(context.Background(), status)
	if err != nil {
		t.Fatalf("status through the peer: %v", err)
	}
	if res.State != gitp2p.StateBehind {
		t.Fatalf("state = %q, want behind", res.State)
	}
	if fetches.calls == 0 {
		t.Fatal("the peer's commit was compared without being fetched")
	}
	assertPeerTempEmpty(t, env)
}

// user is the peer's account, adopted at connect.
func (c *countingFetches) user() string {
	return c.gitp2pEndpoint.(*tunnelGitP2PEndpoint).user
}

// TestHTTPGitP2PEndpointDoAndStream: the direct transport still answers the
// same way after the refactor that shares its SSE decoder with the tunnel.
func TestHTTPGitP2PEndpointDoAndStream(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/gitp2p/thing", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "wrong content type", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"got":%q}`, strings.TrimSpace(string(body)))
	})
	mux.HandleFunc("/api/gitp2p/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"step\",\"step\":\"applied\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"progress\",\"status\":\"keepalive\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"done\",\"response\":{\"paths\":1}}\n\n")
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	ep := &httpGitP2PEndpoint{cli: client.New(server.URL, "")}

	resp, err := ep.Do(context.Background(), http.MethodPost, "/api/gitp2p/thing", "application/json", strings.NewReader(`{"x":1}`), 7)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.Status != http.StatusOK || string(resp.Body) != `{"got":"{\"x\":1}"}` {
		t.Fatalf("Do response = %d %q", resp.Status, resp.Body)
	}

	var steps []string
	done, err := ep.ConsumeStream(context.Background(), http.MethodPost, "/api/gitp2p/stream", "application/json", strings.NewReader("{}"), 2, func(ev client.StreamEvent, raw map[string]any) error {
		steps = append(steps, ev.Type)
		if ev.Type == "error" {
			return fmt.Errorf("error frame: %s", ev.Message)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ConsumeStream: %v", err)
	}
	if strings.Join(steps, ",") != "step,done" {
		t.Fatalf("events = %v, want step then done (keepalive dropped)", steps)
	}
	if done["response"].(map[string]any)["paths"] != float64(1) {
		t.Fatalf("done = %v", done)
	}
}

// TestGitP2PCombineGlobalFlags: --tunnel and --user are accepted on either
// side of the command, a tunnel recorded on an --alias fills in when the
// subcommand names none, and two different names are always an error.
func TestGitP2PCombineGlobalFlags(t *testing.T) {
	parsed, err := parseGitP2PArgs([]string{"mirror", "--tunnel", "work.dev"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Tunnel != "work.dev" {
		t.Fatalf("tunnel = %q", parsed.Tunnel)
	}
	if err := combineGlobalGitP2PFlags(&parsed, ""); err != nil {
		t.Fatalf("global flags absent: %v", err)
	}
	if parsed.Tunnel != "work.dev" {
		t.Fatalf("the subcommand flag was dropped: %q", parsed.Tunnel)
	}
	if err := mergeGitP2PTunnel(&parsed, tunnelChoice{}); err != nil {
		t.Fatalf("no inherited tunnel: %v", err)
	}
	if err := mergeGitP2PTunnel(&parsed, tunnelChoice{name: "work.dev"}); err != nil {
		t.Fatalf("the same tunnel name twice: %v", err)
	}
	if err := mergeGitP2PTunnel(&parsed, tunnelChoice{name: "other"}); err == nil || !strings.Contains(err.Error(), "given twice") {
		t.Fatalf("conflicting tunnel names err = %v", err)
	}

	// An alias's recorded tunnel fills in when the subcommand names none.
	inherited := gitP2PArgs{Action: "status"}
	if err := mergeGitP2PTunnel(&inherited, tunnelChoice{name: "work.dev", alias: "xdev"}); err != nil {
		t.Fatalf("inherited alias tunnel: %v", err)
	}
	if inherited.Tunnel != "work.dev" {
		t.Fatalf("inherited tunnel = %q", inherited.Tunnel)
	}
	conflict, err := parseGitP2PArgs([]string{"status", "--tunnel", "prod"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := mergeGitP2PTunnel(&conflict, tunnelChoice{name: "work.dev", alias: "xdev"}); err == nil || !strings.Contains(err.Error(), `--tunnel "prod" does not match tunnel "work.dev" recorded on alias "xdev"`) {
		t.Fatalf("conflicting alias tunnel err = %v", err)
	}

	global := gitP2PArgs{Action: "status"}
	if err := combineGlobalGitP2PFlags(&global, "modern-go"); err != nil {
		t.Fatalf("global --user like remote-agent --user modern-go gitp2p status: %v", err)
	}
	if global.User != "modern-go" {
		t.Fatalf("user = %q", global.User)
	}
	withSub := gitP2PArgs{Action: "status", User: "root"}
	if err := combineGlobalGitP2PFlags(&withSub, "modern-go"); err == nil || !strings.Contains(err.Error(), "--user was given twice") {
		t.Fatalf("conflicting user names err = %v", err)
	}

	if _, err := parseGitP2PArgs([]string{"status", "--tunnel", "bad name"}); err == nil || !strings.Contains(err.Error(), "invalid tunnel name") {
		t.Fatalf("invalid name err = %v", err)
	}
}

// TestPrintTargetLinesWithTunnel: a tunneled run says which peer it goes
// through, next to the target and the user it runs as.
func TestPrintTargetLinesWithTunnel(t *testing.T) {
	parsed := gitP2PArgs{Action: "mirror", Remote: "~/Projects/demo", RemoteDerived: true, Tunnel: "work.dev", User: "modern-go"}
	out := captureStdout(t, func() { printTargetLines(parsed) })
	requireContains(t, out, "target   ~/Projects/demo   (derived)", "target line")
	requireContains(t, out, "tunnel   work.dev", "tunnel line")
	requireContains(t, out, "as       modern-go", "user line")

	// A direct run keeps its old lines and says nothing about a tunnel.
	direct := gitP2PArgs{Action: "status", Remote: "/work/repos/demo"}
	out = captureStdout(t, func() { printTargetLines(direct) })
	if strings.Contains(out, "tunnel") {
		t.Fatalf("a direct run mentions a tunnel:\n%s", out)
	}
	requireContains(t, out, "as       root (pass --user <name> to use that toolchain)", "root line")
}

// TestTargetJSONCarriesTunnel: machine readers can tell a tunneled run from a
// direct one.
func TestTargetJSONCarriesTunnel(t *testing.T) {
	parsed := gitP2PArgs{Action: "sync", Remote: "~/ws/x", RemoteDerived: true, Tunnel: "work.dev"}
	raw, err := json.Marshal(targetOf(parsed))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"tunnel":"work.dev"`) {
		t.Fatalf("target json = %s", raw)
	}
	direct, err := json.Marshal(targetOf(gitP2PArgs{Action: "sync", Remote: "/work/repos/x"}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(direct), "tunnel") {
		t.Fatalf("a direct target carries a tunnel: %s", direct)
	}
}

// TestGitP2PHelpDocumentsTunnel: the flag and the peer's user semantics are in
// the help, because a puzzle here is a support question.
func TestGitP2PHelpDocumentsTunnel(t *testing.T) {
	for _, want := range []string{
		"--tunnel NAME",
		"Tunnel Service peer",
		`registered as root it serves any --user`,
		`"tunnel <name>"`,
		"remote-agent gitp2p mirror --tunnel work.dev",
	} {
		if !strings.Contains(gitp2pHelp, want) {
			t.Errorf("gitp2p help does not mention %q", want)
		}
	}
}
