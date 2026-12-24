package agentcli

import (
	"context"
	"fmt"
	"io"

	"github.com/xhd2015/ai-critic/client"
)

// The gitp2p API lives on the ai-critic server (/api/gitp2p/). Everything above
// this seam (facts, claim, init, cache, sync, fetch) is written once against
// the endpoint and cannot drift between a direct run and a run through a
// tunnel: a tunnel is a transport, so the client carries the requests to the
// peer's own server (docs/arch/opaque-transport-layer.md).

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

// newGitP2PEndpoint returns the transport for this run: the ai-critic server's
// own gitp2p API as the client reaches it. A tunnel is a property of the
// client (docs/arch/opaque-transport-layer.md), so a run through a peer's
// server uses exactly the endpoint a run against a host uses.
func newGitP2PEndpoint(cli *client.Client) gitp2pEndpoint {
	return &httpGitP2PEndpoint{cli: cli}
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
