package agentcli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/client"
)

// The gitp2p API lives on the ai-critic server (/api/gitp2p/). The same
// requests are served by two transports: directly over HTTP, or by a Tunnel
// Service peer that runs the server's own gitp2p handler in-process. Everything
// above this seam (facts, claim, init, cache, sync, fetch) is written once and
// cannot drift between the two.
//
// --tunnel names the peer. It runs as its own account (there is no account
// switching in a tunnel exec), so the peer user is the user every operation
// runs as, and "~" in --remote expands to that user's home. --user may repeat
// the peer's account or be left out; naming someone else is an error, because
// nothing on the peer could honour it.

// gitp2pResponse is one answer from the gitp2p API, whichever wire carried it.
type gitp2pResponse struct {
	Status int
	Body   []byte
}

// gitp2pEndpoint carries gitp2p's API requests.
type gitp2pEndpoint interface {
	// Do sends one request and reads the whole response.
	Do(ctx context.Context, method, path, contentType string, body io.Reader, size int64) (*gitp2pResponse, error)
	// ConsumeStream sends one request to an SSE endpoint and invokes onEvent
	// for every frame, returning the fields of the "done" frame.
	ConsumeStream(ctx context.Context, method, path, contentType string, body io.Reader, size int64, onEvent func(client.StreamEvent, map[string]any) error) (map[string]any, error)
	// FetchCommit fetches sha of the checkout at remotePath into dstDir's
	// object store, printing git's progress unless quiet.
	FetchCommit(ctx context.Context, remotePath, sha, dstDir string, quiet bool) error
}

// newGitP2PEndpoint picks the transport for this run. With --tunnel it asks the
// peer who it is first, so a wrong --user or an unreachable peer fails before
// any work starts.
func newGitP2PEndpoint(cli *client.Client, parsed *gitP2PArgs) (gitp2pEndpoint, error) {
	if parsed.Tunnel == "" {
		return &httpGitP2PEndpoint{cli: cli}, nil
	}
	return newTunnelGitP2PEndpoint(clientTunnelPeerRunner(cli), parsed)
}

// httpGitP2PEndpoint talks to the ai-critic server directly.
type httpGitP2PEndpoint struct {
	cli *client.Client
}

func (e *httpGitP2PEndpoint) Do(ctx context.Context, method, path, contentType string, body io.Reader, size int64) (*gitp2pResponse, error) {
	req, err := e.cli.NewRequest(method, path, body)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if size > 0 && req.ContentLength < 0 {
		// A progress reader hides the length from net/http; the caller knows it
		// and a declared length is what the server's multipart reader expects.
		req.ContentLength = size
	}
	resp, err := e.cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	return &gitp2pResponse{Status: resp.StatusCode, Body: data}, nil
}

func (e *httpGitP2PEndpoint) ConsumeStream(ctx context.Context, method, path, contentType string, body io.Reader, _ int64, onEvent func(client.StreamEvent, map[string]any) error) (map[string]any, error) {
	return e.cli.ConsumeRawStream(ctx, method, path, contentType, body, onEvent)
}

func (e *httpGitP2PEndpoint) FetchCommit(ctx context.Context, remotePath, sha, dstDir string, quiet bool) error {
	return (&httpFetcher{cli: e.cli, quiet: quiet}).Fetch(ctx, remotePath, sha, dstDir)
}

// endpointFetcher adapts gitp2p's Fetcher onto the endpoint: the same calls,
// whichever wire is behind it.
type endpointFetcher struct {
	ep    gitp2pEndpoint
	quiet bool
}

func (f *endpointFetcher) Fetch(ctx context.Context, remotePath, sha, dstDir string) error {
	return f.ep.FetchCommit(ctx, remotePath, sha, dstDir, f.quiet)
}

// Both limits are variables so a test can lower them and exercise the chunked
// path with payloads it can spell out.
var (
	// gitp2pPeerInlineLimit is the largest body sent inside one request. The
	// request is JSON and the body is base64 inside it, so the tunnel's 4 MiB
	// stdin cap leaves about 3 MiB of raw bytes; 1 MiB keeps the headroom clear.
	gitp2pPeerInlineLimit = 1 << 20
	// gitp2pPeerChunkSize is one chunk of an uploaded body: under the tunnel's
	// stdin cap (client.MaxExecStdin), which the peer enforces as well.
	gitp2pPeerChunkSize = 3 << 20
)

// gitp2pPeerBinaries is where the peer's remote-agent is looked up, in order.
// The peer resolves argv[0] with its own PATH; the absolute path covers a
// service whose PATH omits the install directory.
var gitp2pPeerBinaries = []string{"remote-agent", "/usr/local/bin/remote-agent"}

// gitp2pPeerRunner runs one helper operation on the peer: argv is the peer
// process's argv, stdin its input, stdout/stderr its output; the exit code is
// the peer process's.
type gitp2pPeerRunner func(tunnel string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error)

// clientTunnelPeerRunner is the production runner: the helper runs on the peer
// through the server's Tunnel Service.
func clientTunnelPeerRunner(cli *client.Client) gitp2pPeerRunner {
	return func(tunnel string, argv []string, stdin []byte, stdout, stderr io.Writer) (int, error) {
		return cli.TunnelExecArgv(tunnel, argv, stdin, stdout, stderr)
	}
}

// tunnelGitP2PEndpoint serves the gitp2p API through a Tunnel Service peer.
type tunnelGitP2PEndpoint struct {
	tunnel string
	// binary is the peer-side path of remote-agent, resolved by the first
	// successful call.
	binary string
	// runner is the account the helper runs as, and home its home directory.
	// They describe the peer, not the account a run targets: that is --user.
	runner string
	home   string
	// canSwitchUsers reports whether the peer can act for another account (it
	// runs as root), which is what makes --user usable through a tunnel.
	canSwitchUsers bool
	// user is the account this run serves: --user, or "" for the peer's own
	// account (the peer then expands "~" with its process home).
	user string
	run  gitp2pPeerRunner
}

// newTunnelGitP2PEndpoint connects to the peer and learns what it can serve. A
// peer registered as root serves any account, so --user is passed through
// unchanged: the peer resolves "~", paths and file ownership for that account.
// A peer registered as an ordinary account can only serve itself, and a --user
// naming anyone else is refused here rather than failing later on a chown.
func newTunnelGitP2PEndpoint(run gitp2pPeerRunner, parsed *gitP2PArgs) (*tunnelGitP2PEndpoint, error) {
	tunnel := parsed.Tunnel
	ep := &tunnelGitP2PEndpoint{tunnel: tunnel, run: run}
	hello, err := ep.connect()
	if err != nil {
		return nil, err
	}
	ep.runner, ep.home, ep.canSwitchUsers = hello.Runner, hello.Home, hello.CanSwitch
	ep.user = parsed.User
	if hello.GitWarning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", hello.GitWarning)
	}
	if parsed.User != "" && !ep.canSwitchUsers && parsed.User != ep.runner {
		if ep.runner == "" {
			return nil, fmt.Errorf("--user %s: tunnel peer %q runs as its own account, which it cannot name; omit --user", parsed.User, tunnel)
		}
		return nil, fmt.Errorf("--user %s: tunnel peer %q runs as %q and cannot switch users; omit --user, name %q, or register the peer as root", parsed.User, tunnel, ep.runner, ep.runner)
	}
	return ep, nil
}

// connect resolves the helper binary and asks the peer who it is. A peer whose
// PATH cannot find remote-agent is retried with the absolute path, and the
// binary that answered is remembered for every later call.
func (e *tunnelGitP2PEndpoint) connect() (*gitp2pPeerHello, error) {
	var lastErr error
	for _, binary := range gitp2pPeerBinaries {
		hello, err := e.helloWith(binary)
		if err == nil {
			e.binary = hello.Binary
			if e.binary == "" {
				e.binary = binary
			}
			return hello, nil
		}
		lastErr = err
		if !peerBinaryMissing(err) {
			break
		}
	}
	return nil, fmt.Errorf("tunnel peer %q: %w", e.tunnel, lastErr)
}

// peerBinaryMissing reports whether the peer said argv[0] is not resolvable on
// its side, which makes the next candidate worth trying.
func peerBinaryMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), "failed to resolve command")
}

func (e *tunnelGitP2PEndpoint) helloWith(binary string) (*gitp2pPeerHello, error) {
	out, err := e.op(binary, []string{"hello"}, nil)
	if err != nil {
		return nil, err
	}
	var hello gitp2pPeerHello
	if err := json.Unmarshal(out, &hello); err != nil {
		return nil, fmt.Errorf("hello: %w", err)
	}
	if hello.Protocol != gitp2pPeerProtocol {
		return nil, fmt.Errorf("the peer speaks gitp2p peer protocol %d, this remote-agent speaks %d; upgrade remote-agent on the peer", hello.Protocol, gitp2pPeerProtocol)
	}
	return &hello, nil
}

// op runs one helper operation and returns its stdout; args[0] is the
// operation. stderr is kept for the error message only: warnings from the
// peer's handler are the peer's business.
func (e *tunnelGitP2PEndpoint) op(binary string, args []string, stdin []byte) ([]byte, error) {
	var out, errBuf bytes.Buffer
	argv := append([]string{binary, gitp2pPeerCommand}, args...)
	code, err := e.run(e.tunnel, argv, stdin, &out, &errBuf)
	if err != nil {
		return nil, fmt.Errorf("gitp2p peer %q %s: %w", e.tunnel, args[0], err)
	}
	if code != 0 {
		return nil, fmt.Errorf("gitp2p peer %q %s: %s", e.tunnel, args[0], peerFailureMessage(code, &out, &errBuf))
	}
	return out.Bytes(), nil
}

// peerFailureMessage is what a failed helper operation said: its stderr, else
// its stdout, else its exit code. An exit code alone would say nothing about
// which path or user was refused.
func peerFailureMessage(code int, out, errOut *bytes.Buffer) string {
	msg := strings.TrimSpace(errOut.String())
	if msg == "" {
		msg = strings.TrimSpace(out.String())
	}
	if msg == "" {
		return fmt.Sprintf("exit code %d", code)
	}
	return msg
}

// Do serves one JSON API call through the peer's in-process handler. A body
// above the inline limit is uploaded first in chunks under an id, which the
// peer reads and removes; the body never travels raw, so nothing depends on
// the tunnel's UTF-8 text encoding.
//
// ctx is not carried: a Tunnel Service exec is one request whose lifetime the
// server owns, so there is nothing on this side to cancel.
func (e *tunnelGitP2PEndpoint) Do(ctx context.Context, method, path, contentType string, body io.Reader, size int64) (*gitp2pResponse, error) {
	if e.binary == "" {
		return nil, fmt.Errorf("tunnel peer %q: the helper binary was never resolved", e.tunnel)
	}
	data, err := readEndpointBody(body, size)
	if err != nil {
		return nil, err
	}
	req := gitp2pPeerRequest{Method: method, Path: path}
	if contentType != "" {
		req.Headers = map[string]string{"Content-Type": contentType}
	}
	if len(data) > gitp2pPeerInlineLimit {
		id := gitp2pPeerTempID()
		if err := e.upload(id, data); err != nil {
			e.cleanup(id)
			return nil, err
		}
		req.ID = id
	}
	if req.ID == "" {
		req.Body = data
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	out, err := e.op(e.binary, []string{"request"}, payload)
	if err != nil {
		if req.ID != "" {
			e.cleanup(req.ID)
		}
		return nil, err
	}
	var resp gitp2pPeerResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("gitp2p peer %q: decode response: %w", e.tunnel, err)
	}
	if resp.Status == 0 {
		resp.Status = http.StatusOK
	}
	return &gitp2pResponse{Status: resp.Status, Body: resp.Body}, nil
}

func (e *tunnelGitP2PEndpoint) ConsumeStream(ctx context.Context, method, path, contentType string, body io.Reader, size int64, onEvent func(client.StreamEvent, map[string]any) error) (map[string]any, error) {
	resp, err := e.Do(ctx, method, path, contentType, body, size)
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, client.ErrorFromResponse(resp.Status, "", resp.Body)
	}
	return client.ConsumeEventStream(bytes.NewReader(resp.Body), onEvent)
}

// readEndpointBody reads a request body, honouring its declared size for the
// allocation. Reading it here is also what drives the upload progress counter.
func readEndpointBody(body io.Reader, size int64) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	if size > 0 && size < 1<<30 {
		data := make([]byte, 0, size)
		buf := bytes.NewBuffer(data)
		if _, err := buf.ReadFrom(body); err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
		return buf.Bytes(), nil
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	return data, nil
}

// upload streams a body larger than one inline request as chunks, each at the
// offset it belongs to. The peer refuses a chunk whose offset does not match
// what it already holds, so a lost or reordered call fails loudly instead of
// producing a corrupt bundle.
func (e *tunnelGitP2PEndpoint) upload(id string, data []byte) error {
	for off := 0; off < len(data); off += gitp2pPeerChunkSize {
		end := off + gitp2pPeerChunkSize
		if end > len(data) {
			end = len(data)
		}
		out, err := e.op(e.binary, []string{"chunk", "--id", id, "--offset", strconv.Itoa(off)}, data[off:end])
		if err != nil {
			return err
		}
		var ack struct {
			ID     string `json:"id"`
			Offset int    `json:"offset"`
			Size   int    `json:"size"`
		}
		if err := json.Unmarshal(out, &ack); err != nil {
			return fmt.Errorf("gitp2p peer %q chunk: decode reply: %w", e.tunnel, err)
		}
		if ack.Offset != end || ack.Size != end {
			return fmt.Errorf("gitp2p peer %q chunk at offset %d: the peer holds %d bytes", e.tunnel, off, ack.Size)
		}
	}
	return nil
}

// cleanup best-effort removes an uploaded body the request never read. A failed
// cleanup is harmless: the peer sweeps old temp files on its own.
func (e *tunnelGitP2PEndpoint) cleanup(id string) {
	_, _ = e.op(e.binary, []string{"cleanup", "--id", id}, nil)
}

// FetchCommit asks the peer for a bundle of sha as base64 on stdout, decodes it
// into a temp file and fetches from that file, so the object store ends up with
// the commit and its history. The bundle is decoded as it arrives: a large
// repository never has to sit in memory, and the download shows its bytes.
func (e *tunnelGitP2PEndpoint) FetchCommit(ctx context.Context, remotePath, sha, dstDir string, quiet bool) error {
	if e.binary == "" {
		return fmt.Errorf("tunnel peer %q: the helper binary was never resolved", e.tunnel)
	}
	payload, err := json.Marshal(gitp2pPeerFetchRequest{
		ID:   gitp2pPeerTempID(),
		Repo: remotePath,
		SHA:  sha,
		User: e.user,
	})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "gitp2p-fetch-*.bundle")
	if err != nil {
		return fmt.Errorf("gitp2p peer %q: create bundle file: %w", e.tunnel, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	defer tmp.Close()

	// The peer writes base64 to stdout as events arrive, so decoding can run
	// while it streams: the pipe carries those writes straight into the decoder.
	pr, pw := io.Pipe()
	var src io.Reader = pr
	if !quiet {
		src = &downloadProgressReader{r: pr, w: os.Stdout, prefix: "fetch    "}
	}
	decode := make(chan error, 1)
	go func() {
		_, err := io.Copy(tmp, base64.NewDecoder(base64.StdEncoding, src))
		if err != nil {
			_ = pr.CloseWithError(err)
		}
		decode <- err
	}()

	var errBuf bytes.Buffer
	code, runErr := e.run(e.tunnel, []string{e.binary, gitp2pPeerCommand, "fetch"}, payload, pw, &errBuf)
	// Closing the writer ends the decoder: whether the peer finished or failed,
	// the copy must be allowed to return.
	_ = pw.Close()
	decodeErr := <-decode

	if runErr != nil {
		return fmt.Errorf("gitp2p peer %q fetch: %w", e.tunnel, runErr)
	}
	if code != 0 {
		return fmt.Errorf("gitp2p peer %q fetch: %s", e.tunnel, peerFailureMessage(code, nil, &errBuf))
	}
	if decodeErr != nil {
		return fmt.Errorf("gitp2p peer %q fetch: decode bundle: %w", e.tunnel, decodeErr)
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	args := []string{"-C", dstDir, "fetch"}
	if quiet {
		args = append(args, "--quiet")
	} else {
		args = append(args, "--progress")
	}
	args = append(args, name, sha)
	return runGitFetch(ctx, args, quiet)
}

// downloadProgressReader prints how much of a bundle has arrived from the peer,
// at most once a second, so a slow link reads as progress instead of a hang. It
// counts the bytes on the wire (base64), which is what the user waits for.
type downloadProgressReader struct {
	r      io.Reader
	w      io.Writer
	prefix string
	done   int64
	last   time.Time
	start  time.Time
}

func (p *downloadProgressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if n > 0 {
		now := time.Now()
		if p.start.IsZero() {
			p.start = now
		}
		if p.last.IsZero() || now.Sub(p.last) >= time.Second {
			p.last = now
			rate := ""
			if elapsed := now.Sub(p.start).Seconds(); elapsed > 0.5 {
				rate = fmt.Sprintf(", %s/s", humanBytes(int64(float64(p.done)/elapsed)))
			}
			fmt.Fprintf(p.w, "%sdownloaded %s%s\n", p.prefix, humanBytes(p.done), rate)
		}
	}
	return n, err
}
