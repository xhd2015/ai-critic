// Package gitp2p wires the shared git peer-to-peer bridge into this server.
//
// The handler itself lives in dot-pkgs (git/gitp2p) so other hosts can reuse
// it; this package only chooses which path prefixes may be served and mounts it
// behind the server's existing bearer-token middleware.
package gitp2p

import (
	"net/http"

	dpgitp2p "github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// AllowedRoots are the only places the bridge will serve from: the shared
// checkout root and per-user workspaces.
var AllowedRoots = []string{
	"/work/repos",
	"/work/users",
}

// RegisterAPI mounts the bridge at /api/gitp2p/.
//
// Requests carry the repository in the "repo" query parameter, so a client uses
// `git fetch HOST/api/gitp2p/r?repo=PATH SHA`. Reads are unauthenticated by git
// itself; ai-critic's middleware requires the bearer token for every /api/ call.
func RegisterAPI(mux *http.ServeMux) {
	h := dpgitp2p.NewHTTPHandler(dpgitp2p.HTTPOptions{Repos: AllowedRoots})
	mux.Handle("/api/gitp2p/", h)
}
