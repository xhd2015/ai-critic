package tunnel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/ai-critic/server/domains"
	"github.com/xhd2015/ai-critic/server/exposedurls"
	"github.com/xhd2015/ai-critic/server/ndjsonstream"
	"github.com/xhd2015/ai-critic/server/tunnelauth"
)

// SignRequest is the body of POST /api/tunnel/sign.
type SignRequest struct {
	Name       string `json:"name,omitempty"`
	TTLSeconds int64  `json:"ttl_seconds,omitempty"`
	BaseURL    string `json:"base_url,omitempty"`
	Keep       bool   `json:"keep,omitempty"`
}

// SignResponse is the signed URL handed to the operator/client.
type SignResponse struct {
	ID        string `json:"id"`
	Token     string `json:"token"`
	URL       string `json:"url"`
	Name      string `json:"name,omitempty"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

// TokenStatus is one token as listed by GET /api/tunnel/status.
type TokenStatus struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	URL       string `json:"url,omitempty"`
}

// StatusResponse is the body of GET /api/tunnel/status.
type StatusResponse struct {
	Running   bool          `json:"running"`
	AutoStart bool          `json:"autoStart"`
	Endpoint  string        `json:"endpoint"`
	Tokens    []TokenStatus `json:"tokens"`
	Peers     []PeerStatus  `json:"peers"`
}

// RegisterAPI mounts every Tunnel Service route on mux. The request
// middleware must exempt tunnelauth.RegisterPath from session auth; every
// other route stays behind it.
func RegisterAPI(mux *http.ServeMux) {
	RegisterAPIWithManager(mux, DefaultManager())
}

// RegisterAPIWithManager mounts routes bound to m (tests inject a manager).
func RegisterAPIWithManager(mux *http.ServeMux, m *Manager) {
	if m == nil {
		m = DefaultManager()
	}
	mux.HandleFunc(tunnelauth.RegisterPath, m.HandleRegister)
	mux.HandleFunc("POST /api/tunnel/sign", m.handleSign)
	mux.HandleFunc("POST /api/tunnel/revoke", m.handleRevoke)
	mux.HandleFunc("GET /api/tunnel/status", m.handleStatus)
	mux.HandleFunc("POST /api/tunnel/exec", m.handleExec)
	mux.HandleFunc("GET /api/tunnel/dial", m.handleDial)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (m *Manager) handleSign(w http.ResponseWriter, r *http.Request) {
	var req SignRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	if req.Name != "" && !tunnelauth.ValidName(req.Name) {
		writeJSONError(w, http.StatusBadRequest, "invalid peer name")
		return
	}
	base := ResolveBaseURL(req.BaseURL, r)
	if base == "" {
		writeJSONError(w, http.StatusBadRequest,
			"no public base URL is known for this server; pass --base-url https://<host>")
		return
	}
	var ttl time.Duration
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}
	tok, err := m.store.Sign(req.Name, ttl, req.Keep)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	u, err := BuildSignedURL(base, tok.Token, tok.Name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, SignResponse{
		ID:        tok.ID,
		Token:     tok.Token,
		URL:       u,
		Name:      tok.Name,
		CreatedAt: tok.CreatedAt,
		ExpiresAt: tok.ExpiresAt,
	})
}

func (m *Manager) handleRevoke(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if err := m.store.Revoke(req.ID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	base := ResolveBaseURL(r.URL.Query().Get("base_url"), r)
	tokens, err := m.store.List()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]TokenStatus, 0, len(tokens))
	for _, t := range tokens {
		ts := TokenStatus{ID: t.ID, Name: t.Name, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt}
		if base != "" {
			if u, err := BuildSignedURL(base, t.Token, t.Name); err == nil {
				ts.URL = u
			}
		}
		items = append(items, ts)
	}
	endpoint := tunnelauth.RegisterPath
	if base != "" {
		endpoint = strings.TrimRight(base, "/") + tunnelauth.RegisterPath
	}
	writeJSON(w, http.StatusOK, StatusResponse{
		Running:   m.Enabled(),
		AutoStart: m.store.AutoStart(),
		Endpoint:  endpoint,
		Tokens:    items,
		Peers:     m.Peers(),
	})
}

func (m *Manager) handleExec(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid request body: %v", err))
		return
	}
	if req.Tunnel == "" {
		writeJSONError(w, http.StatusBadRequest, "tunnel name is required")
		return
	}
	if len(req.Argv) == 0 {
		writeJSONError(w, http.StatusBadRequest, "argv must contain at least the binary name")
		return
	}

	stream := ndjsonstream.NewWriter(w)
	stopHeartbeat := make(chan struct{})
	var hbWG sync.WaitGroup
	hbWG.Add(1)
	go func() {
		defer hbWG.Done()
		ndjsonstream.RunHeartbeat(stream, ndjsonstream.HeartbeatInterval, stopHeartbeat)
	}()

	writeErr := error(nil)
	emittedError := false
	emit := func(ev Event) error {
		if ev.Type == "error" {
			emittedError = true
		}
		return stream.SendEvent(ev)
	}

	code, err := m.Exec(r.Context(), req.Tunnel, req, emit)
	if err != nil && !emittedError {
		if r.Context().Err() == nil {
			stream.SendError(err.Error())
		}
	} else if err == nil {
		_ = code
	}
	_ = writeErr

	close(stopHeartbeat)
	hbWG.Wait()
}

// ResolveBaseURL derives the public base URL a client should dial.
// Precedence: explicit value, request Origin, exposed URLs, configured
// domains, then a non-loopback Host header.
func ResolveBaseURL(explicit string, r *http.Request) string {
	if v := normalizeBase(explicit, true); v != "" {
		return v
	}
	if r != nil {
		if v := normalizeBase(r.Header.Get("Origin"), false); v != "" {
			return v
		}
		proto := r.Header.Get("X-Forwarded-Proto")
		if proto == "" {
			if r.TLS != nil {
				proto = "https"
			} else {
				proto = "http"
			}
		}
		for _, host := range []string{r.Header.Get("X-Forwarded-Host"), r.Host} {
			if candidate := normalizeBase(proto+"://"+host, false); candidate != "" {
				return candidate
			}
		}
	}
	if u := exposedurls.GetManager().List(); len(u) > 0 {
		for _, item := range u {
			if item.Disabled || item.ExternalDomain == "" {
				continue
			}
			if v := normalizeBase("https://"+item.ExternalDomain, false); v != "" {
				return v
			}
		}
	}
	if cfg, err := domains.LoadDomains(); err == nil && cfg != nil {
		for _, d := range cfg.Domains {
			if d.Domain == "" {
				continue
			}
			if v := normalizeBase("https://"+d.Domain, false); v != "" {
				return v
			}
		}
	}
	return ""
}

func normalizeBase(raw string, allowLoopback bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	if !allowLoopback && (host == "localhost" || host == "127.0.0.1" || host == "::1") {
		return ""
	}
	u.Path = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/")
}
