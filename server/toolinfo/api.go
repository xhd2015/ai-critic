package toolinfo

import (
	"encoding/json"
	"net/http"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

// RegisterAPI registers the tool-inventory and machine-image endpoints the
// remote-agent CLI streams from.
func RegisterAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote-agent/tools/collect/stream", func(w http.ResponseWriter, r *http.Request) {
		handleStream(w, r, func(pw *progress.Writer, body streamBody) error {
			return CollectStream(pw, CollectOptions{AllUsers: body.AllUsers, Users: body.Users})
		})
	})
	mux.HandleFunc("/api/remote-agent/tools/os-info/stream", func(w http.ResponseWriter, r *http.Request) {
		handleStream(w, r, func(pw *progress.Writer, body streamBody) error {
			return OSInfoStream(pw, OSInfoOptions{IntervalMS: body.IntervalMS, Samples: body.Samples})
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
