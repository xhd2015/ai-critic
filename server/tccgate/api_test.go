package tccgate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestMux(t *testing.T) (*http.ServeMux, *Manager) {
	t.Helper()
	home := t.TempDir()
	for _, rel := range []string{"Library/Containers", "Library/Mail"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := New(home, NewStore(t.TempDir()))
	mux := http.NewServeMux()
	RegisterAPIWithManager(mux, m)
	return mux, m
}

func TestStatusEndpointShape(t *testing.T) {
	mux, _ := newTestMux(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, StatusPath, nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Status != StatusUnknown {
		t.Fatalf("status = %q, want unknown on a fresh store", resp.Status)
	}
	if len(resp.Targets) != 6 {
		t.Fatalf("targets = %d, want 6 watched directories", len(resp.Targets))
	}
	// The client needs this to pick the settings fallback without probing macOS.
	if !resp.NeedsFullDiskAccess {
		t.Fatal("needs_full_disk_access must be set: AppData has no System Settings pane")
	}
}

func TestStatusEndpointRejectsWrites(t *testing.T) {
	mux, _ := newTestMux(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, StatusPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

// authorizeAndSettle POSTs the authorize route, then waits for the async run to
// settle the way a polling client would.
func authorizeAndSettle(t *testing.T, mux *http.ServeMux, m *Manager) StatusResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, AuthorizePath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("authorize status = %d, want 200", rec.Code)
	}

	// The endpoint must return before the helper finishes: that is what keeps a
	// 2-minute prompt wait from hanging the request.
	var started StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if started.Status != StatusPending {
		t.Fatalf("authorize returned %q, want pending (it must not block)", started.Status)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m.Status().Status != StatusPending {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, StatusPath, nil))
	var settled StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &settled); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return settled
}

func TestAuthorizeEndpointReturnsGranted(t *testing.T) {
	mux, m := newTestMux(t)
	m.probe = func(string) error { return nil } // the user answered
	m.runHelp = func(context.Context, []Target) error { return nil }

	resp := authorizeAndSettle(t, mux, m)
	if resp.Status != StatusGranted {
		t.Fatalf("status = %q, want granted", resp.Status)
	}
	if len(resp.Blocked) != 0 {
		t.Fatalf("blocked = %v, want empty after a grant", resp.Blocked)
	}
}

func TestAuthorizeEndpointReportsStillDenied(t *testing.T) {
	mux, m := newTestMux(t)
	m.probe = func(path string) error {
		return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
	}
	m.runHelp = func(context.Context, []Target) error { return nil }

	// A refused prompt is not an HTTP error: the UI needs the state, not a 500.
	resp := authorizeAndSettle(t, mux, m)
	if resp.Status != StatusDeclined {
		t.Fatalf("status = %q, want declined", resp.Status)
	}
	if len(resp.Blocked) == 0 {
		t.Fatal("declined response must list the still-blocked folders")
	}
}

func TestAuthorizeTimeoutIsADecisionNotAFailure(t *testing.T) {
	mux, m := newTestMux(t)
	m.probe = func(path string) error {
		return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
	}
	m.runHelp = func(context.Context, []Target) error { return errHelperTimedOut }

	resp := authorizeAndSettle(t, mux, m)
	// "Nobody answered the prompt" must not be reported as a broken helper:
	// StatusFailed sends the user to Settings over a prompt they ignored.
	if resp.Status != StatusDeclined {
		t.Fatalf("status = %q, want declined after a timeout, not failed", resp.Status)
	}
}

func TestAuthorizeEndpointRejectsGet(t *testing.T) {
	mux, _ := newTestMux(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, AuthorizePath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestFullDiskAccessURLIsTheVerifiedAnchor(t *testing.T) {
	// Privacy_AppData is NOT a valid anchor on macOS 26: System Settings has no
	// "App Data" row. Pin the superset anchor so a later tidy-up cannot swap in
	// a URL that silently lands on the Privacy & Security root.
	if !strings.Contains(fullDiskAccessURL, "Privacy_AllFiles") {
		t.Fatalf("fullDiskAccessURL = %q, want the Privacy_AllFiles anchor", fullDiskAccessURL)
	}
	if strings.Contains(fullDiskAccessURL, "AppData") {
		t.Fatalf("fullDiskAccessURL = %q, but AppData has no settings pane", fullDiskAccessURL)
	}
}

func TestPromptPossibleTracksRecordedDecision(t *testing.T) {
	mux, m := newTestMux(t)

	status := func() StatusResponse {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, StatusPath, nil))
		var resp StatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return resp
	}

	// Fresh machine: macOS has recorded nothing, so a prompt can still appear.
	if !status().PromptPossible {
		t.Fatal("prompt_possible must be true before any decision")
	}

	// Recorded refusal: macOS now answers silently (authReason=5, no prompt), so
	// offering "Authorize once" again would only waste the hold timeout.
	m.probe = func(path string) error {
		return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
	}
	m.runHelp = func(context.Context, []Target) error { return nil }
	authorizeAndSettle(t, mux, m)

	if status().PromptPossible {
		t.Fatal("prompt_possible must be false after a recorded refusal")
	}
}
