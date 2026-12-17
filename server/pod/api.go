package pod

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

// RegisterAPI registers the pod endpoints: the profile probe/patch and the user
// accounts a spec asks for. Both are SSE, both take structured input only.
func RegisterAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote-agent/pod/profile/stream", handleProfile)
	mux.HandleFunc("/api/remote-agent/pod/users/stream", handleUsers)
	// Per-user toolchains and per-user packages (go 1.19 / node 24 / xgo / bun).
	RegisterToolchainAPI(mux)
}

// handleProfile probes each user's login environment, optionally writing the
// differences into their shell profiles, and reports the result.
func handleProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ProfileRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid profile request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := ValidateProfileRequest(req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pw := progress.NewWriter(w)
	if pw == nil {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	emit := func(message string) { _ = pw.EmitLog(message, true) }

	users, err := RunProfile(req, emit)
	if err != nil {
		_ = pw.EmitError(err.Error())
		return
	}
	for _, u := range users {
		if !u.Effective {
			_ = pw.EmitProgress(progress.Item{
				ID: u.Name, Layer: "profile", Name: u.Name, Status: "failed",
				Detail: fmt.Sprintf("still missing: %v", u.StillMissing),
			})
		}
	}
	_ = pw.EmitDone(map[string]any{"document": map[string]any{
		"users":   users,
		"applied": req.Apply && !req.DryRun,
		"dry_run": req.DryRun,
	}})
}

// handleUsers creates the accounts a spec names and adds them to their groups.
func handleUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		DryRun bool          `json:"dry_run"`
		Users  []UserRequest `json:"users"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid users request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Users) == 0 {
		http.Error(w, "no users given", http.StatusBadRequest)
		return
	}
	for _, u := range req.Users {
		if err := ValidateUserRequest(u); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	pw := progress.NewWriter(w)
	if pw == nil {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	emit := func(message string) { _ = pw.EmitLog(message, true) }

	results := make([]UserResult, 0, len(req.Users))
	failed := 0
	for _, req1 := range req.Users {
		res, err := EnsureUser(req1, req.DryRun, emit)
		results = append(results, res)
		if err != nil {
			failed++
			status := "failed"
			_ = pw.EmitProgress(progress.Item{ID: req1.Name, Layer: "user", Name: req1.Name, Status: status, Detail: res.Error})
		}
	}
	if failed > 0 {
		_ = pw.EmitError(fmt.Sprintf("%d of %d users could not be prepared", failed, len(req.Users)))
		return
	}
	_ = pw.EmitDone(map[string]any{"document": map[string]any{
		"users":   results,
		"dry_run": req.DryRun,
	}})
}
