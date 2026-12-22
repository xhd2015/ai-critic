package agentcli

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
	lessflags "github.com/xhd2015/less-flags"
)

// The tunnel peer helper is a hidden subcommand of remote-agent. It runs on
// the machine registered as a Tunnel Service peer (for example work.dev) and
// serves the operations gitp2p's tunnel transport needs. The operations are
// structured RPCs, not shell strings: the peer expands "~", validates paths
// against its roots and runs git itself, and it reuses the very HTTP handler
// the ai-critic server mounts at /api/gitp2p/, so the two transports cannot
// drift apart.
//
// Every response is JSON (or base64) on stdout: the tunnel streams stdout as
// text and replaces non-UTF-8 bytes, so binary data never leaves the peer raw.
const (
	gitp2pPeerCommand = "__gitp2p-peer"
	// gitp2pPeerProtocol is the helper's wire contract. 2 lets a peer that runs
	// as root serve any account: the client sends --user and the peer resolves
	// "~", paths and file ownership for that account, so one peer per host is
	// enough. A protocol-1 peer runs as one account and can only serve it.
	gitp2pPeerProtocol      = 2
	gitp2pPeerTempPrefix    = "gitp2p-tunnel-"
	gitp2pPeerStaleTempLife = 24 * time.Hour
)

var gitp2pPeerIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// gitp2pPeerEnv is the peer-side environment. Tests point Repos, CacheRoot and
// TempDir at temporary directories instead of the pod paths.
type gitp2pPeerEnv struct {
	repos     []string
	cacheRoot string
	tempDir   string
	stderr    io.Writer
}

// peerRootsEnv names extra served roots, comma separated. It exists for a host
// whose checkouts do not live under /work: the peer serves what the server's
// own gitp2p roots would, and nothing else.
const peerRootsEnv = "GITP2P_PEER_ROOTS"

// defaultGitP2PPeerEnv serves the same roots the ai-critic server serves: the
// pod's repos and user home directories, the platform's home root (so a peer
// registered as root can serve any account's home), and this peer's own home.
func defaultGitP2PPeerEnv() gitp2pPeerEnv {
	var roots []string
	for _, r := range strings.Split(os.Getenv(peerRootsEnv), ",") {
		if r = strings.TrimSpace(r); r != "" {
			roots = append(roots, r)
		}
	}
	if len(roots) == 0 {
		roots = append(roots, "/work/repos", "/work/users")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		roots = append(roots, home)
	}
	return gitp2pPeerEnv{repos: roots}
}

func (e gitp2pPeerEnv) handler() http.Handler {
	stderr := e.stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	return gitp2p.NewHTTPHandler(gitp2p.HTTPOptions{
		Repos:     e.repos,
		CacheRoot: e.cacheRoot,
		Warnf: func(format string, args ...any) {
			fmt.Fprintf(stderr, "warning: "+format+"\n", args...)
		},
	})
}

func (e gitp2pPeerEnv) tempDirPath() string {
	if e.tempDir != "" {
		return e.tempDir
	}
	return os.TempDir()
}

func (e gitp2pPeerEnv) tempPath(id string) string {
	return filepath.Join(e.tempDirPath(), gitp2pPeerTempPrefix+id+".bundle")
}

// pathAllowed reports whether path may be served at all.
func (e gitp2pPeerEnv) pathAllowed(path string) bool {
	return e.pathAllowedFor(path, "")
}

// pathAllowedFor reports whether path may be served for user. The account's own
// home is an implicit root: it is where "~" points and where a sync writes, so a
// root peer serving several accounts must accept paths the explicit roots do not
// cover. A peer that cannot act for the account answers no, and the caller
// reports that as the misconfiguration it is.
func (e gitp2pPeerEnv) pathAllowedFor(path, user string) bool {
	if e.underRoots(path) {
		return true
	}
	user = strings.TrimSpace(user)
	if user == "" {
		return false
	}
	if !peerCanServeOtherUsers() && user != peerUserName() {
		return false
	}
	home, err := gitp2p.ExpandUser("~", user)
	if err != nil || strings.TrimSpace(home) == "" {
		return false
	}
	return underPath(path, home)
}

// underRoots reports whether path is one of the configured roots or below one.
func (e gitp2pPeerEnv) underRoots(path string) bool {
	for _, root := range e.repos {
		if underPath(path, root) {
			return true
		}
	}
	return false
}

// underPath reports whether path is root itself or below it, after resolving
// both to absolute cleaned paths.
func underPath(path, root string) bool {
	if strings.TrimSpace(root) == "" {
		return false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	abs, rootAbs = filepath.Clean(abs), filepath.Clean(rootAbs)
	return abs == rootAbs || strings.HasPrefix(abs, rootAbs+string(filepath.Separator))
}

// gitp2pPeerHello describes the peer. Runner is the account the helper itself
// runs as; CanSwitch says whether it can serve another account (it can when it
// runs as root), which is what makes --user work over a tunnel.
type gitp2pPeerHello struct {
	Protocol  int    `json:"protocol"`
	Runner    string `json:"runner"`
	Home      string `json:"home"`
	CanSwitch bool   `json:"can_switch,omitempty"`
	// Binary is this helper's own path on the peer, so the client can call it
	// again by absolute path whatever the peer's service PATH is.
	Binary       string   `json:"binary,omitempty"`
	AllowedRoots []string `json:"allowed_roots,omitempty"`
	GitLevel     string   `json:"git_level,omitempty"`
	GitWarning   string   `json:"git_warning,omitempty"`
}

// gitp2pPeerRequest is one HTTP API request for the peer to serve in-process.
// A body larger than one tunnel stdin payload is uploaded first with chunk
// operations under ID; the request then reads ID and removes it.
type gitp2pPeerRequest struct {
	ID      string            `json:"id,omitempty"`
	Method  string            `json:"method,omitempty"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    []byte            `json:"body,omitempty"`
}

type gitp2pPeerResponse struct {
	Status int    `json:"status"`
	Body   []byte `json:"body,omitempty"`
}

type gitp2pPeerFetchRequest struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`
	SHA  string `json:"sha"`
	User string `json:"user,omitempty"`
}

func runGitP2PPeer(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	env := defaultGitP2PPeerEnv()
	return runGitP2PPeerWith(env, args, stdin, stdout, stderr)
}

// runGitP2PPeerWith is the testable entry: the environment names the roots and
// temp directory the helper serves.
func runGitP2PPeerWith(env gitp2pPeerEnv, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("gitp2p peer: operation is required")
	}
	if env.stderr == nil {
		env.stderr = stderr
	}
	op, rest := args[0], args[1:]
	switch op {
	case "hello":
		return peerHello(env, stdout)
	case "request":
		return peerRequest(env, stdin, stdout)
	case "chunk":
		return peerChunk(env, rest, stdin, stdout)
	case "fetch":
		return peerFetch(env, stdin, stdout)
	case "cleanup":
		var id string
		if _, err := lessflags.String("--id", &id).StopOnFirstArg().Parse(rest); err != nil {
			return err
		}
		if !gitp2pPeerIDPattern.MatchString(id) {
			return fmt.Errorf("gitp2p peer cleanup: invalid id %q", id)
		}
		return writePeerJSON(stdout, map[string]any{"removed": removePeerTemp(env.tempPath(id)) == nil})
	default:
		return fmt.Errorf("gitp2p peer: unknown operation %q", op)
	}
}

func removePeerTemp(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func readPeerAll(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("gitp2p peer: read stdin: %w", err)
	}
	return data, nil
}

func writePeerJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// peerCanServeOtherUsers reports whether this helper may act for another
// account. Only a privileged process can read another user's home and hand a
// checkout to them, so a peer registered as an ordinary account serves exactly
// that account and refuses --user for anyone else.
func peerCanServeOtherUsers() bool {
	return os.Geteuid() == 0
}

// peerUserName is the account this helper runs as: the passwd entry first, then
// $USER.
func peerUserName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return strings.TrimSpace(os.Getenv("USER"))
}

// peerHello answers who the peer is. User is "" when no name resolves to a
// home: requests then carry no user and the peer's handler expands "~" with
// its process home, which is the same directory the helper itself sees.
func peerHello(env gitp2pPeerEnv, stdout io.Writer) error {
	name := peerUserName()
	home, err := gitp2p.ExpandUser("~", name)
	if err != nil || name == "" {
		name = ""
		home, _ = os.UserHomeDir()
	}
	level, msg, _ := gitp2p.GitVersionLevel()
	if level == "fail" {
		return fmt.Errorf("git on the tunnel peer is too old: %s", msg)
	}
	hello := gitp2pPeerHello{
		Protocol:     gitp2pPeerProtocol,
		Runner:       name,
		Home:         home,
		CanSwitch:    peerCanServeOtherUsers(),
		Binary:       peerBinary(),
		AllowedRoots: env.repos,
		GitLevel:     level,
	}
	if level == "warn" {
		hello.GitWarning = msg
	}
	return writePeerJSON(stdout, hello)
}

// peerRequest serves one gitp2p HTTP API request in-process against the peer's
// handler, answering with the exact status and body that handler wrote.
func peerRequest(env gitp2pPeerEnv, stdin io.Reader, stdout io.Writer) error {
	payload, err := readPeerAll(stdin)
	if err != nil {
		return err
	}
	var req gitp2pPeerRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return fmt.Errorf("gitp2p peer request: decode request: %w", err)
	}
	if !strings.HasPrefix(req.Path, "/api/gitp2p/") {
		return fmt.Errorf("gitp2p peer request: only /api/gitp2p/ paths are served (got %q)", req.Path)
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodPost
	}
	if method != http.MethodGet && method != http.MethodPost {
		return fmt.Errorf("gitp2p peer request: unsupported method %q", method)
	}

	var body []byte
	if req.ID != "" {
		if len(req.Body) > 0 {
			return fmt.Errorf("gitp2p peer request: give either a chunk id or an inline body, not both")
		}
		if !gitp2pPeerIDPattern.MatchString(req.ID) {
			return fmt.Errorf("gitp2p peer request: invalid id %q", req.ID)
		}
		path := env.tempPath(req.ID)
		body, err = os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("gitp2p peer request: read uploaded body: %w", err)
		}
		if rmErr := removePeerTemp(path); rmErr != nil {
			return rmErr
		}
	} else {
		body = req.Body
	}

	if err := rejectStaleTemp(env); err != nil {
		return err
	}

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	httpReq, err := http.NewRequest(method, "http://gitp2p-peer"+req.Path, bodyReader)
	if err != nil {
		return fmt.Errorf("gitp2p peer request: build request: %w", err)
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	rec := &peerResponseWriter{header: make(http.Header)}
	env.handler().ServeHTTP(rec, httpReq)
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	return writePeerJSON(stdout, gitp2pPeerResponse{Status: status, Body: rec.body.Bytes()})
}

// peerBinary is this helper's own path on the peer, so later calls need no
// PATH lookup.
func peerBinary() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

type peerResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *peerResponseWriter) Header() http.Header { return w.header }
func (w *peerResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *peerResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}
func (w *peerResponseWriter) Flush() {}

// peerChunk appends one piece of a request body at the offset it claims, so a
// bundle bigger than one tunnel stdin payload (4 MiB) still arrives intact.
func peerChunk(env gitp2pPeerEnv, args []string, stdin io.Reader, stdout io.Writer) error {
	var id string
	var offset int
	if _, err := lessflags.
		String("--id", &id).
		Int("--offset", &offset).
		StopOnFirstArg().
		Parse(args); err != nil {
		return err
	}
	if !gitp2pPeerIDPattern.MatchString(id) {
		return fmt.Errorf("gitp2p peer chunk: invalid id %q", id)
	}
	if offset < 0 {
		return fmt.Errorf("gitp2p peer chunk: negative offset %d", offset)
	}
	path := env.tempPath(id)
	cur := 0
	if fi, err := os.Stat(path); err == nil {
		cur = int(fi.Size())
	} else if !os.IsNotExist(err) {
		return err
	}
	if offset != cur {
		return fmt.Errorf("gitp2p peer chunk: offset %d does not match %d bytes already received", offset, cur)
	}
	data, err := readPeerAll(stdin)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("gitp2p peer chunk: open temp bundle: %w", err)
	}
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		return werr
	}
	if cerr := f.Close(); cerr != nil {
		return cerr
	}
	if offset == 0 {
		if err := rejectStaleTemp(env); err != nil {
			return err
		}
	}
	return writePeerJSON(stdout, map[string]any{"id": id, "offset": offset + len(data), "size": cur + len(data)})
}

// rejectStaleTemp drops temp bodies a crashed client left behind. Only files
// with the helper's own prefix are ever considered.
func rejectStaleTemp(env gitp2pPeerEnv) error {
	dir := env.tempDirPath()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	cutoff := time.Now().Add(-gitp2pPeerStaleTempLife)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), gitp2pPeerTempPrefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
	return nil
}

// peerFetch writes a temporary bundle of one commit as base64 on stdout. It
// publishes a short-lived refs/gitp2p/ ref because git bundle refuses a bare
// SHA that no ref advertises, and deletes it before returning.
func peerFetch(env gitp2pPeerEnv, stdin io.Reader, stdout io.Writer) error {
	payload, err := readPeerAll(stdin)
	if err != nil {
		return err
	}
	var req gitp2pPeerFetchRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return fmt.Errorf("gitp2p peer fetch: decode request: %w", err)
	}
	if !gitp2pPeerIDPattern.MatchString(req.ID) {
		return fmt.Errorf("gitp2p peer fetch: invalid id %q", req.ID)
	}
	if strings.TrimSpace(req.Repo) == "" || strings.TrimSpace(req.SHA) == "" {
		return fmt.Errorf("gitp2p peer fetch: repo and sha are required")
	}
	repo, err := gitp2p.ExpandUser(req.Repo, req.User)
	if err != nil {
		return fmt.Errorf("gitp2p peer fetch: expand repo: %w", err)
	}
	if !env.pathAllowedFor(repo, req.User) {
		return fmt.Errorf("gitp2p peer fetch: repo %q is outside this peer's allowed roots", repo)
	}
	ref := "refs/gitp2p/tunnel-fetch-" + req.ID
	runGit := func(args ...string) error {
		cmd := exec.Command("git", append(safeDirArgs(repo), append([]string{"-C", repo}, args...)...)...)
		var stderrBuf bytes.Buffer
		cmd.Stderr = &stderrBuf
		cmd.Stdout = io.Discard
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderrBuf.String())
			if msg == "" {
				msg = err.Error()
			}
			return fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
		}
		return nil
	}
	if err := runGit("update-ref", ref, req.SHA); err != nil {
		return fmt.Errorf("gitp2p peer fetch: publish temporary ref: %w", err)
	}
	defer func() { _ = runGit("update-ref", "-d", ref) }()

	f, err := os.CreateTemp(env.tempDirPath(), gitp2pPeerTempPrefix+req.ID+"-*.bundle")
	if err != nil {
		return fmt.Errorf("gitp2p peer fetch: create bundle: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if err := runGit("bundle", "create", name, ref); err != nil {
		return fmt.Errorf("gitp2p peer fetch: %w", err)
	}
	bf, err := os.Open(name)
	if err != nil {
		return err
	}
	defer bf.Close()
	enc := base64.NewEncoder(base64.StdEncoding, stdout)
	if _, err := io.Copy(enc, bf); err != nil {
		_ = enc.Close()
		return err
	}
	return enc.Close()
}

// safeDirArgs tells git that one directory is trusted. A peer registered as root
// works inside accounts' homes, and git refuses a repository owned by someone
// else ("dubious ownership") unless the path is declared safe; naming it per
// invocation keeps the trust with the request instead of in a machine-wide
// setting.
func safeDirArgs(dir string) []string {
	if dir == "" {
		return nil
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return []string{"-c", "safe.directory=" + dir}
}

func gitp2pPeerTempID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("id%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
