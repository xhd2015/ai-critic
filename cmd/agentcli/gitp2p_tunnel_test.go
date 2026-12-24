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
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xhd2015/ai-critic/client"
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
		"ai-critic server of this Tunnel",
		"same API on its own machine",
		`"tunnel <name>"`,
		"remote-agent gitp2p mirror --tunnel work.dev",
	} {
		if !strings.Contains(gitp2pHelp, want) {
			t.Errorf("gitp2p help does not mention %q", want)
		}
	}
}
