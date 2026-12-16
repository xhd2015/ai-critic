package toolinfo

import (
	"encoding/json"
	"net/http"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

// Options configures the info endpoints.
type Options struct {
	// CacheRoot is where gitp2p keeps repositories (default /work/repos), so the
	// repo parts of `info all` read the same place the gitp2p bridge serves.
	CacheRoot string
}

// RegisterAPI registers the info endpoints the remote-agent CLI streams from.
func RegisterAPI(mux *http.ServeMux) {
	RegisterAPIWith(mux, Options{})
}

// RegisterAPIWith registers the same endpoints with an explicit cache root.
func RegisterAPIWith(mux *http.ServeMux, opts Options) {
	if opts.CacheRoot == "" {
		opts.CacheRoot = "/work/repos"
	}
	mux.HandleFunc("/api/remote-agent/info/tools/stream", func(w http.ResponseWriter, r *http.Request) {
		handleStream(w, r, func(pw *progress.Writer, body streamBody) error {
			return CollectStream(pw, CollectOptions{AllUsers: body.AllUsers, Users: body.Users})
		})
	})
	mux.HandleFunc("/api/remote-agent/info/os/stream", func(w http.ResponseWriter, r *http.Request) {
		handleStream(w, r, func(pw *progress.Writer, body streamBody) error {
			return OSInfoStream(pw, OSInfoOptions{IntervalMS: body.IntervalMS, Samples: body.Samples})
		})
	})
	mux.HandleFunc("/api/remote-agent/info/all/stream", func(w http.ResponseWriter, r *http.Request) {
		handleStream(w, r, func(pw *progress.Writer, body streamBody) error {
			return InfoStream(pw, opts.CacheRoot, InfoOptions{
				OSInfoOptions:  OSInfoOptions{IntervalMS: body.IntervalMS, Samples: body.Samples},
				CollectOptions: CollectOptions{AllUsers: body.AllUsers, Users: body.Users},
			})
		})
	})
}

// streamBody is the request body both endpoints accept. It is decoded leniently:
// an empty body means the defaults, so an older client keeps working when a new
// option is added.
type streamBody struct {
	AllUsers   bool     `json:"all_users,omitempty"`
	Users      []string `json:"users,omitempty"`
	IntervalMS int      `json:"interval_ms,omitempty"`
	Samples    int      `json:"samples,omitempty"`
}

func handleStream(w http.ResponseWriter, r *http.Request, run func(*progress.Writer, streamBody) error) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body streamBody
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	pw := progress.NewWriter(w)
	if pw == nil {
		writeJSONError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	if err := run(pw, body); err != nil {
		// The stream is open by now, so the failure is a frame rather than an
		// HTTP status: the client prints it as an Error line either way.
		_ = pw.EmitError(err.Error())
		return
	}
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
