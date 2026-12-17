// Package gitp2p wires the shared git peer-to-peer bridge into this server.
//
// The handler itself lives in dot-pkgs (git/gitp2p) so other hosts can reuse
// it; this package only chooses which path prefixes may be served and mounts it
// behind the server's existing bearer-token middleware.
package gitp2p

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	dpgitp2p "github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// AllowedRoots are the only places the bridge will serve from: the shared
// checkout root and per-user workspaces.
var AllowedRoots = []string{
	"/work/repos",
	"/work/users",
}

// CleanStaleBundles removes the bundle files a previous run left in the temp
// dir: a request cut off by a restart never runs its cleanup, and a first cache
// fill can leave hundreds of megabytes behind.
func CleanStaleBundles() int { return dpgitp2p.CleanStaleBundles() }

// gitVersionLevel is the version classification of the git installed on this
// host. It is a variable so tests can pin a version.
var gitVersionLevel = dpgitp2p.GitVersionLevel

// gitWarningHeader carries the warning to a JSON response.
const gitWarningHeader = "X-Gitp2p-Git-Warning"

// RegisterAPI mounts the bridge at /api/gitp2p/.
//
// Requests carry the repository in the "repo" query parameter, so a client uses
// `git fetch HOST/api/gitp2p/r?repo=PATH SHA`. Reads are unauthenticated by git
// itself; ai-critic's middleware requires the bearer token for every /api/ call.
func RegisterAPI(mux *http.ServeMux) {
	h := dpgitp2p.NewHTTPHandler(dpgitp2p.HTTPOptions{Repos: AllowedRoots})
	mux.Handle("/api/gitp2p/", gitVersionGuard(h))
}

// gitVersionGuard checks the git installed on this host before a gitp2p request
// runs. Every gitp2p workflow needs git 2.17 (nested worktrees) and was only
// exercised against RecommendedGitVersion: an older git is refused outright,
// and one below the recommended version gets a warning — a response header on
// the JSON endpoints, the first frame of a streaming response.
func gitVersionGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		level, message, _ := gitVersionLevel()
		if level == "ok" {
			next.ServeHTTP(w, r)
			return
		}
		stream := strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "/stream")
		if level == "fail" {
			if stream {
				writeStreamError(w, message)
				return
			}
			http.Error(w, message, http.StatusPreconditionFailed)
			return
		}
		// level == "warn": one warning, then the request runs normally.
		if stream {
			next.ServeHTTP(&streamWarningWriter{ResponseWriter: w, message: message}, r)
			return
		}
		w.Header().Set(gitWarningHeader, message)
		next.ServeHTTP(w, r)
	})
}

// writeStreamError answers a streaming request with a single SSE error frame:
// the client has already asked for a stream, and an error status on an SSE
// response is not something an SSE reader reports as a message.
func writeStreamError(w http.ResponseWriter, message string) {
	frame, _ := json.Marshal(map[string]any{"type": "error", "message": message})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	fmt.Fprintf(w, "data: %s\n\n", frame)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// streamWarningWriter writes the warning frame just before the handler's first
// frame, so the status line and headers the handler chooses are not disturbed.
type streamWarningWriter struct {
	http.ResponseWriter
	message string
	wrote   bool
}

func (w *streamWarningWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.wrote = true
		frame, _ := json.Marshal(map[string]any{"type": "warning", "message": w.message})
		fmt.Fprintf(w.ResponseWriter, "data: %s\n\n", frame)
		if f, ok := w.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *streamWarningWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
