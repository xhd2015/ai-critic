package tccgate

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"sync"
)

// Route paths. The status route is polled by the menubar and by the terminal
// page, so one shape serves every surface.
const (
	StatusPath    = "/api/tcc-gate/status"
	AuthorizePath = "/api/tcc-gate/authorize"
	SettingsPath  = "/api/tcc-gate/settings"
	// DecisionPath records the explicit answer from the one-time startup dialog.
	DecisionPath = "/api/tcc-gate/decision"
)

var (
	defaultMgr   *Manager
	defaultMgrMu sync.Mutex
)

// Get returns the process-wide manager, creating it on first use.
func Get() *Manager {
	defaultMgrMu.Lock()
	defer defaultMgrMu.Unlock()
	if defaultMgr == nil {
		defaultMgr = New(HomeDir(), DefaultStore())
	}
	return defaultMgr
}

// SetForTest replaces the process-wide manager and returns a restore func.
func SetForTest(m *Manager) func() {
	defaultMgrMu.Lock()
	old := defaultMgr
	defaultMgr = m
	defaultMgrMu.Unlock()
	return func() {
		defaultMgrMu.Lock()
		defaultMgr = old
		defaultMgrMu.Unlock()
	}
}

// StatusResponse is the shape every surface reads.
type StatusResponse struct {
	Status Status `json:"status"`
	// Decision is the small vocabulary the UI reads: none|granted|denied|later.
	// "none" is what makes the startup dialog appear.
	Decision Decision `json:"decision"`
	// Pending reports an authorize run in flight.
	Pending bool     `json:"pending"`
	Blocked []string `json:"blocked"`
	// Targets lists every watched path with its display label, so a client can
	// render the "would cover these" list without knowing the convention.
	Targets []Target `json:"targets"`
	// NeedsFullDiskAccess is true when AppData has no pane in System Settings on
	// this macOS build, which makes Full Disk Access the only settings fallback.
	NeedsFullDiskAccess bool `json:"needs_full_disk_access"`
	// PromptPossible is false once macOS has recorded a decision for this bundle:
	// further helpers get a silent denial (authReason=5, no prompt), so the UI
	// must offer Settings instead of a button that cannot work.
	PromptPossible bool   `json:"prompt_possible"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	DeclinedAt     string `json:"declined_at,omitempty"`
	Error          string `json:"error,omitempty"`
}

func buildStatus(m *Manager) StatusResponse {
	st := m.Status()
	return StatusResponse{
		Status:              st.Status,
		Decision:            st.Decision(),
		Pending:             st.Pending(),
		Blocked:             st.Blocked,
		Targets:             m.Targets(),
		NeedsFullDiskAccess: true,
		PromptPossible:      m.PromptPossible(),
		UpdatedAt:           st.UpdatedAt,
		DeclinedAt:          st.DeclinedAt,
		Error:               st.Error,
	}
}

// RegisterAPI mounts the gate routes.
func RegisterAPI(mux *http.ServeMux) {
	RegisterAPIWithManager(mux, Get())
}

// RegisterAPIWithManager mounts the gate routes with an explicit manager.
func RegisterAPIWithManager(mux *http.ServeMux, m *Manager) {
	mux.HandleFunc(StatusPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeJSON(w, http.StatusOK, buildStatus(m))
	})

	mux.HandleFunc(AuthorizePath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		// Starts the helper and returns at once: the run waits up to two minutes
		// for a human to answer the system prompt, and holding the request open
		// that long reads as a hung app. Clients poll StatusPath meanwhile.
		_, err := m.StartAuthorize(r.Context())
		resp := buildStatus(m)
		switch {
		case err == ErrBusy:
			// A second click is not user-visible: report the in-flight state so
			// the button stays disabled instead of flashing an error.
			resp.Error = ""
		case err != nil:
			resp.Error = err.Error()
		}
		writeJSON(w, http.StatusOK, resp)
	})

	// DecisionPath records the answer from the one-time startup dialog:
	// {"decision":"denied"|"later"|"none"}.
	mux.HandleFunc(DecisionPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var body struct {
			Decision Decision `json:"decision"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json")
			return
		}
		if _, err := m.Decide(body.Decision); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, buildStatus(m))
	})

	// SettingsPath opens the exact System Settings pane. A URL cannot grant the
	// permission, so this only spares the user from hunting for the pane.
	mux.HandleFunc(SettingsPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if err := OpenFullDiskAccessSettings(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
}

// fullDiskAccessURL is the deep link verified on macOS 26.7.3. Privacy_AppData
// is not a valid anchor on this build: System Settings has no "App Data" row,
// which is why Full Disk Access (a superset) is the only fallback.
const fullDiskAccessURL = "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles"

// OpenFullDiskAccessSettings opens System Settings on the Full Disk Access pane.
func OpenFullDiskAccessSettings() error {
	return exec.Command("open", fullDiskAccessURL).Run()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
