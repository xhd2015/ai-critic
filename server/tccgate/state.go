package tccgate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// stateVersion guards the on-disk record against shape changes.
const stateVersion = 1

// stateFileName is the record's base name, placed inside the store's dir.
const stateFileName = "tcc-gate.json"

// State is the persisted gate record. It is deliberately machine-global: the
// grant itself is per-bundle, so a per-project record would only create
// contradictory copies.
type State struct {
	Version int    `json:"version"`
	Status  Status `json:"status"`

	// Blocked lists the targets last seen denied, for the UI list.
	Blocked []string `json:"blocked,omitempty"`

	// UpdatedAt is RFC3339 with offset.
	UpdatedAt string `json:"updated_at,omitempty"`
	// DeclinedAt is set when the user refused, to enforce the cooldown.
	DeclinedAt string `json:"declined_at,omitempty"`
	// Error carries the failure reason for StatusFailed.
	Error string `json:"error,omitempty"`
}

// Store owns the single state record.
type Store struct {
	path string

	mu sync.Mutex
	st State
}

// NewStore loads (or initialises) the record inside dir.
func NewStore(dir string) *Store {
	s := &Store{path: filepath.Join(dir, stateFileName)}
	s.load()
	return s
}

// DefaultDir is the ai-critic state directory the other stores use.
func DefaultDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".ai-critic")
	}
	return ".ai-critic"
}

// DefaultStore builds the production store next to the other ai-critic state.
func DefaultStore() *Store {
	return NewStore(DefaultDir())
}

func (s *Store) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st = State{Version: stateVersion, Status: StatusUnknown}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil || st.Version != stateVersion {
		return
	}
	// Pending is an in-flight marker, never a resting state: the helper that set
	// it lives in this process. A record left pending by a killed or restarted
	// server would otherwise persist forever, because the poller deliberately
	// skips pending states — and the gate would look stuck at "Waiting for
	// macOS…" with no helper running.
	if st.Status == StatusPending {
		st.Status = StatusNeedsAuth
	}
	s.st = st
}

// Get returns a copy of the current state.
func (s *Store) Get() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// set mutates and persists the state under one lock.
func (s *Store) set(mutate func(*State)) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	mutate(&s.st)
	s.st.Version = stateVersion
	s.st.UpdatedAt = time.Now().Format(time.RFC3339)
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err == nil {
		if raw, err := json.MarshalIndent(s.st, "", "  "); err == nil {
			_ = os.WriteFile(s.path, append(raw, '\n'), 0o644)
		}
	}
	return s.st
}

// NoteBlocked records newly observed denials. Only an undecided gate changes
// status: a granted, denied, deferred or in-flight outcome is a decision the
// user made, and stale log evidence must not reopen a question already
// answered (that is how the old 30s probe turned into endless prompts).
func (s *Store) NoteBlocked(paths []string) State {
	return s.set(func(st *State) {
		if len(paths) == 0 {
			return
		}
		st.Blocked = mergePaths(st.Blocked, paths)
		switch st.Status {
		case StatusGranted, StatusPending, StatusDeclined, StatusLater:
			return
		}
		st.Status = StatusNeedsAuth
	})
}

// Begin marks a helper run as in flight.
func (s *Store) Begin() State {
	return s.set(func(st *State) {
		st.Status = StatusPending
		st.Error = ""
	})
}

// Finish records the outcome of a helper run.
//
// timedOut distinguishes the two "still closed" endings: the user never
// answered (→ later: do not ask at launch) vs the user answered "don't allow"
// in the macOS dialog (→ denied: never ask again).
func (s *Store) Finish(blocked []string, timedOut bool, err error) State {
	return s.set(func(st *State) {
		switch {
		case err != nil:
			st.Status = StatusFailed
			st.Error = err.Error()
		case len(blocked) == 0:
			st.Status = StatusGranted
			st.Blocked = nil
			st.Error = ""
			st.DeclinedAt = ""
		case timedOut:
			st.Status = StatusLater
			st.Blocked = blocked
			st.Error = ""
		default:
			// The helper ran, the prompt appeared and the user said Don't Allow.
			st.Status = StatusDeclined
			st.Blocked = blocked
			st.DeclinedAt = time.Now().Format(time.RFC3339)
		}
	})
}

// Decide applies an explicit answer from the one-time startup dialog.
//
// DecisionNone resets to undecided so the dialog appears again on the next
// launch — that is the "re-check" path after a reset or a re-signing.
func (s *Store) Decide(decision Decision) State {
	return s.set(func(st *State) {
		switch decision {
		case DecisionDenied:
			if st.DeclinedAt == "" {
				st.DeclinedAt = time.Now().Format(time.RFC3339)
			}
			st.Status = StatusDeclined
			st.Error = ""
		case DecisionLater:
			st.Status = StatusLater
			st.Error = ""
		case DecisionGranted:
			st.Status = StatusGranted
			st.Error = ""
		case DecisionNone:
			st.Status = StatusUnknown
			st.Error = ""
		}
	})
}

// mergePaths appends unseen paths, preserving order.
func mergePaths(existing, added []string) []string {
	seen := make(map[string]bool, len(existing)+len(added))
	out := make([]string, 0, len(existing)+len(added))
	for _, p := range append(append([]string{}, existing...), added...) {
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}
