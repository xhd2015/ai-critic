package agentcli

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"github.com/xhd2015/ai-critic/client"
)

// startGitHTTPProxy serves the client's server API on a loopback port and
// returns the base URL git can dial. Every request goes out through the
// client's own transport, which is the tunnel's dial seam when the client is
// tunnelled — the only way a `git fetch` subprocess rides the tunnel.
func startGitHTTPProxy(cli *client.Client) (string, func(), error) {
	target, err := url.Parse(cli.RequestBase())
	if err != nil {
		return "", nil, err
	}
	transport := http.DefaultTransport
	if cli.HTTPClient != nil && cli.HTTPClient.Transport != nil {
		transport = cli.HTTPClient.Transport
	}
	token := cli.Token
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			if token != "" {
				pr.Out.Header.Set("Authorization", "Bearer "+token)
			}
		},
		Transport: transport,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: proxy}
	go func() { _ = srv.Serve(ln) }()
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	return "http://" + ln.Addr().String(), stop, nil
}
