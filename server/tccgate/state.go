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

// declineCooldown is how long a refusal suppresses re-asking. Without it, every
// grep in a cron loop would nag once per run.
const declineCooldown = 7 * 24 * time.Hour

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

// NoteBlocked records newly observed denials. A granted or in-flight gate is
// left alone: the evidence may be a stale log line, and downgrading a working
// grant would reintroduce a prompt the user already answered.
func (s *Store) NoteBlocked(paths []string) State {
	return s.set(func(st *State) {
		if len(paths) == 0 {
			return
		}
		if st.Status == StatusGranted || st.Status == StatusPending {
			return
		}
		if st.Status == StatusDeclined && withinCooldown(st.DeclinedAt, time.Now()) {
			st.Blocked = mergePaths(st.Blocked, paths)
			return
		}
		st.Status = StatusNeedsAuth
		st.Blocked = mergePaths(st.Blocked, paths)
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
func (s *Store) Finish(blocked []string, err error) State {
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
		default:
			// The helper ran and the gate is still closed: the user refused, or
			// the prompt never rendered. Both mean "do not ask again now".
			st.Status = StatusDeclined
			st.Blocked = blocked
			st.DeclinedAt = time.Now().Format(time.RFC3339)
		}
	})
}

// withinCooldown reports whether a decline still suppresses prompting.
func withinCooldown(declinedAt string, now time.Time) bool {
	if declinedAt == "" {
		return false
	}
	at, err := time.Parse(time.RFC3339, declinedAt)
	if err != nil {
		return false
	}
	return now.Sub(at) < declineCooldown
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
