package downloads

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/ai-critic/server/auth"
	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/quicktest"
)

// Prefix is the URL prefix the files are served under.
const Prefix = "/download/"

// Handler serves the files under Dir. The access list is read on every request,
// so editing config.json takes effect without restarting the server.
type Handler struct {
	Dir string
}

// Dir is where the downloads live: <DataDir>/downloads.
func Dir() string {
	return filepath.Join(config.DataDir, "downloads")
}

// Register mounts the download routes. It is deliberately outside /api: the auth
// middleware only guards /api, so a browser can follow a download link, and
// this handler applies the server's own rule itself where an entry asks for it.
func Register(mux *http.ServeMux) {
	h := &Handler{Dir: Dir()}
	mux.Handle("/download", h)
	mux.Handle(Prefix, h)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	name := strings.TrimPrefix(r.URL.Path, "/download")
	name = strings.TrimPrefix(name, "/")
	if !ValidName(name) {
		http.NotFound(w, r)
		return
	}

	cfg, err := LoadConfig(h.Dir)
	if err != nil {
		log.Printf("downloads: %v", err)
		http.NotFound(w, r)
		return
	}
	entry, ok := cfg.index(func(format string, args ...any) { log.Printf(format, args...) })[name]
	if !ok {
		http.NotFound(w, r)
		return
	}

	if allowed, reason := authorize(entry, r); !allowed {
		unauthorized(w, reason)
		return
	}

	path := filepath.Join(h.Dir, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		// A directory or a link is not a file this route hands out: a link
		// could point anywhere on the machine.
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	// A signed URL is a credential, so nothing here is cached by a proxy.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if disp := mime.FormatMediaType("attachment", map[string]string{"filename": name}); disp != "" {
		w.Header().Set("Content-Disposition", disp)
	}
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// authorize applies one entry's rule: an explicit auth:false is open, its own
// token is one more way in, and otherwise the server's authentication decides.
func authorize(f File, r *http.Request) (bool, string) {
	if quicktest.Enabled() {
		return true, ""
	}
	if f.Auth != nil && !*f.Auth {
		return true, ""
	}
	if f.Token != "" && carriesToken(r, f.Token) {
		return true, ""
	}
	verdict := auth.AuthorizeRequest(r)
	if !verdict.Initialized {
		return false, "not_initialized"
	}
	if !verdict.Authorized {
		return false, "unauthorized"
	}
	return true, ""
}

// carriesToken reports whether the request carries exactly want, either as a
// Bearer token or as ?token=. The comparison is constant time.
func carriesToken(r *http.Request, want string) bool {
	var got []string
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		got = append(got, strings.TrimPrefix(h, "Bearer "))
	}
	if q := r.URL.Query().Get("token"); q != "" {
		got = append(got, q)
	}
	for _, token := range got {
		if subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1 {
			return true
		}
	}
	return false
}

// unauthorized answers the way the auth middleware does, so a client sees one
// shape whether it asked /api or /download.
func unauthorized(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("WWW-Authenticate", `Bearer realm="ai-critic"`)
	w.WriteHeader(http.StatusUnauthorized)
	json.NewEncoder(w).Encode(map[string]string{"error": reason})
}
