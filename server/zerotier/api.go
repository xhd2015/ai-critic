package zerotier

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

type accessRequest struct {
	Password string `json:"password"`
}

type accessResponse struct {
	Access      string `json:"access"`
	TokenMasked string `json:"tokenMasked,omitempty"`
}

type joinRequest struct {
	NetworkID   string `json:"networkId"`
	WaitSeconds int    `json:"waitSeconds,omitempty"`
}

type leaveRequest struct {
	NetworkID string `json:"networkId"`
}

type daemonRequest struct {
	Action   string `json:"action"`
	Password string `json:"password"`
}

var daemonStreamActions = map[string]bool{
	"start":             true,
	"stop":              true,
	"restart":           true,
	"enable-autostart":  true,
	"disable-autostart": true,
}

// RegisterAPI mounts the ZeroTier routes. All routes stay behind session auth;
// the password-bearing routes additionally require HTTPS or loopback.
func RegisterAPI(mux *http.ServeMux) {
	RegisterAPIWithManager(mux, DefaultManager())
}

func RegisterAPIWithManager(mux *http.ServeMux, m *Manager) {
	if m == nil {
		m = DefaultManager()
	}
	mux.HandleFunc("GET /api/zerotier/status", m.handleStatus)
	mux.HandleFunc("POST /api/zerotier/access", m.handleAccess)
	mux.HandleFunc("POST /api/zerotier/join/stream", m.handleJoinStream)
	mux.HandleFunc("POST /api/zerotier/leave", m.handleLeave)
	mux.HandleFunc("POST /api/zerotier/daemon/stream", m.handleDaemonStream)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type apiErrorBody struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, ErrTokenLocked):
		return "token_locked"
	case errors.Is(err, ErrSudoPasswordRequired):
		return "sudo_password_required"
	case errors.Is(err, ErrSudoPasswordRejected):
		return "sudo_password_rejected"
	case errors.Is(err, ErrTokenUnreadable):
		return "token_unreadable"
	case errors.Is(err, ErrDaemonNotRunning):
		return "daemon_unreachable"
	default:
		return "zerotier_error"
	}
}

func errorHTTPStatus(err error) int {
	switch {
	case errors.Is(err, ErrSudoPasswordRejected):
		return http.StatusUnauthorized
	case errors.Is(err, ErrTokenLocked):
		return http.StatusConflict
	case errors.Is(err, ErrDaemonNotRunning):
		return http.StatusServiceUnavailable
	case errors.Is(err, ErrSudoPasswordRequired), errors.Is(err, ErrTokenUnreadable):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func writeAPIError(w http.ResponseWriter, err error) {
	writeJSON(w, errorHTTPStatus(err), apiErrorBody{
		Error: err.Error(),
		Code:  errorCode(err),
	})
}

func isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := m.Status(r.Context())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (m *Manager) handleAccess(w http.ResponseWriter, r *http.Request) {
	if !isSecureRequest(r) {
		writeJSON(w, http.StatusForbidden, apiErrorBody{
			Error: "sudo password is only accepted over HTTPS or loopback",
			Code:  "insecure_transport",
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req accessRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErrorBody{Error: "invalid request body"})
		return
	}
	masked, err := m.Unlock(r.Context(), req.Password)
	if err != nil {
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, accessResponse{Access: AccessReady, TokenMasked: masked})
}

func (m *Manager) handleJoinStream(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req joinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErrorBody{Error: "invalid request body"})
		return
	}
	id, err := normalizeNetworkID(req.NetworkID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiErrorBody{Error: err.Error()})
		return
	}
	c, err := m.client(r.Context())
	if err != nil {
		writeAPIError(w, err)
		return
	}
	sw := progress.NewWriter(w)
	if sw == nil {
		writeJSON(w, http.StatusInternalServerError, apiErrorBody{Error: "streaming unsupported"})
		return
	}

	fail := func(err error) {
		_ = sw.EmitError(err.Error())
	}
	if err := sw.EmitSection("Join network"); err != nil {
		return
	}
	if err := sw.EmitProgress(progress.Item{ID: "validate", Layer: "validate", Name: id, Status: "ok"}); err != nil {
		return
	}
	if err := c.join(r.Context(), id); err != nil {
		fail(fmt.Errorf("join %s: %w", id, err))
		return
	}
	if err := sw.EmitProgress(progress.Item{ID: "request", Layer: "request", Name: id, Status: "ok", Detail: "join accepted"}); err != nil {
		return
	}

	deadline := time.Now().Add(m.joinWaitTimeout(req.WaitSeconds))
	lastStatus := ""
	lastDetail := ""
	poll := m.pollInterval
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}
	var final Network
	emitConfig := func(net Network) {
		detail := firstAssignment(net)
		if detail == "" {
			detail = net.Status
		}
		if net.Status == lastStatus && detail == lastDetail {
			return
		}
		lastStatus, lastDetail = net.Status, detail
		_ = sw.EmitProgress(progress.Item{ID: "config", Layer: "config", Name: id, Status: net.Status, Detail: detail})
	}
	for {
		net, err := c.network(r.Context(), id)
		if err == nil {
			final = net
			emitConfig(net)
			if (net.Status == "OK" && len(net.Assignments) > 0) || net.Status == "ACCESS_DENIED" {
				break
			}
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(poll):
		}
	}

	assignments := final.Assignments
	if assignments == nil {
		assignments = []string{}
	}
	ip := firstAssignment(final)
	if final.Status != "" {
		emitConfig(final)
	}
	_ = sw.EmitDone(map[string]any{
		"networkId":   id,
		"status":      final.Status,
		"assignments": assignments,
		"ip":          ip,
		"allowDNS":    false,
	})
}

func (m *Manager) handleLeave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req leaveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErrorBody{Error: "invalid request body"})
		return
	}
	id, err := m.Leave(r.Context(), req.NetworkID)
	if err != nil {
		if strings.HasPrefix(err.Error(), "network id must be") {
			writeJSON(w, http.StatusBadRequest, apiErrorBody{Error: err.Error()})
			return
		}
		writeAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "networkId": id})
}

func (m *Manager) handleDaemonStream(w http.ResponseWriter, r *http.Request) {
	if !isSecureRequest(r) {
		writeJSON(w, http.StatusForbidden, apiErrorBody{
			Error: "sudo password is only accepted over HTTPS or loopback",
			Code:  "insecure_transport",
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req daemonRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErrorBody{Error: "invalid request body"})
		return
	}
	if !daemonStreamActions[req.Action] {
		writeJSON(w, http.StatusBadRequest, apiErrorBody{Error: "unknown ZeroTier daemon action"})
		return
	}
	if req.Password == "" {
		writeAPIError(w, ErrSudoPasswordRequired)
		return
	}
	sw := progress.NewWriter(w)
	if sw == nil {
		writeJSON(w, http.StatusInternalServerError, apiErrorBody{Error: "streaming unsupported"})
		return
	}
	if err := sw.EmitSection("ZeroTier daemon"); err != nil {
		return
	}
	if err := sw.EmitProgress(progress.Item{ID: req.Action, Layer: "daemon", Name: req.Action, Status: "running"}); err != nil {
		return
	}
	if err := m.DaemonAction(r.Context(), req.Action, req.Password); err != nil {
		_ = sw.EmitError(err.Error())
		return
	}
	_ = sw.EmitProgress(progress.Item{ID: req.Action, Layer: "daemon", Name: req.Action, Status: "ok"})
	_ = sw.EmitDone(map[string]any{"action": req.Action, "status": "ok"})
}
