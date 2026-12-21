package jump

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

type zonesRequest struct {
	Zones []string `json:"zones"`
}

// RegisterAPI mounts the ZeroTier Jump endpoints. All routes stay behind the
// server's session-auth middleware.
func RegisterAPI(mux *http.ServeMux) {
	RegisterAPIWithManager(mux, DefaultManager())
}

func RegisterAPIWithManager(mux *http.ServeMux, m *Manager) {
	if m == nil {
		m = DefaultManager()
	}
	mux.HandleFunc("GET /api/zerotier/jump/status", m.handleStatus)
	mux.HandleFunc("GET /api/zerotier/jump/config", m.handleGetConfig)
	mux.HandleFunc("PUT /api/zerotier/jump/config", m.handlePutConfig)
	mux.HandleFunc("POST /api/zerotier/jump/zones", m.handleZones)
	mux.HandleFunc("GET /api/zerotier/jump/profile.mobileconfig", m.handleProfile)
	mux.HandleFunc("GET /api/zerotier/jump/ca.crt", m.handleCA)
	mux.HandleFunc("POST /api/zerotier/jump/check", m.handleCheck)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, m.Status(r.Context()))
}

func (m *Manager) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := m.Config()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (m *Manager) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var cfg Config
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	wasRunning := m.Status(r.Context()).Running
	updated, err := m.UpdateConfig(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if wasRunning {
		if err := m.Restart(); err != nil {
			writeError(w, http.StatusInternalServerError, "config saved but restart failed: "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, updated)
}

func (m *Manager) handleZones(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req zonesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	cfg, err := m.Config()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	wasRunning := m.Status(r.Context()).Running
	cfg.Zones = req.Zones
	updated, err := m.UpdateConfig(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if wasRunning {
		if err := m.Restart(); err != nil {
			writeError(w, http.StatusInternalServerError, "zones saved but restart failed: "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, updated)
}

func (m *Manager) handleProfile(w http.ResponseWriter, r *http.Request) {
	mode := ProfileMode(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = ProfileAllInOne
	}
	if !validProfileMode(mode) {
		writeError(w, http.StatusBadRequest, "mode must be all-in-one, ca or dot")
		return
	}
	data, filename, err := m.Profile(mode)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/x-apple-aspen-config")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (m *Manager) handleCA(w http.ResponseWriter, r *http.Request) {
	data, filename, err := m.RootCertificate()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (m *Manager) handleCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, m.Check(r.Context()))
}
