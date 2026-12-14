package tccgate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testHome builds a fake home with the watched Library subdirectories.
func testHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, rel := range []string{"Library/Containers", "Library/Mail"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestDetectMatchesErrnoPlusPath(t *testing.T) {
	home := "/Users/me"
	targets := Targets(home)

	cases := []struct {
		name   string
		output string
		want   int
	}{
		{
			name:   "find denial",
			output: "find: /Users/me/Library/Mail: Operation not permitted\n",
			want:   1,
		},
		{
			name:   "grep denial keeps case-insensitive match",
			output: "grep: /Users/me/Library/Containers: operation not permitted\n",
			want:   1,
		},
		{
			name:   "denial on a child directory counts for its root",
			output: "find: /Users/me/Library/Containers/com.apple.mail: Operation not permitted\n",
			want:   1,
		},
		{
			name:   "missing file is not a gate denial",
			output: "find: /Users/me/Library/Mail: No such file or directory\n",
			want:   0,
		},
		{
			name:   "errno without a watched path is ignored",
			output: "cat: /etc/shadow: Operation not permitted\n",
			want:   0,
		},
		{
			name:   "empty output",
			output: "",
			want:   0,
		},
		{
			name:   "both targets in one chunk",
			output: "find: /Users/me/Library/Mail: Operation not permitted\nfind: /Users/me/Library/Containers: Operation not permitted\n",
			want:   2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Detect(tc.output, targets)
			if len(got) != tc.want {
				t.Fatalf("Detect(%q) = %v, want %d hits", tc.output, got, tc.want)
			}
		})
	}
}

func TestStateTransitions(t *testing.T) {
	store := NewStore(t.TempDir())
	if store.Get().Status != StatusUnknown {
		t.Fatalf("initial status = %q, want unknown", store.Get().Status)
	}

	store.NoteBlocked([]string{"/a", "/b"})
	st := store.Get()
	if st.Status != StatusNeedsAuth {
		t.Fatalf("after denial = %q, want needs_auth", st.Status)
	}
	if len(st.Blocked) != 2 {
		t.Fatalf("blocked = %v, want 2 entries", st.Blocked)
	}

	// Duplicates accumulate once.
	store.NoteBlocked([]string{"/b", "/c"})
	if got := store.Get().Blocked; len(got) != 3 {
		t.Fatalf("blocked = %v, want 3 unique entries", got)
	}

	store.Begin()
	if store.Get().Status != StatusPending {
		t.Fatalf("after Begin = %q, want pending", store.Get().Status)
	}

	// A grant clears the evidence.
	store.Finish(nil, nil)
	st = store.Get()
	if st.Status != StatusGranted || len(st.Blocked) != 0 {
		t.Fatalf("after grant = %+v, want granted with no blocked paths", st)
	}

	// Stale evidence must not downgrade a grant: logs may hold old errno text.
	store.NoteBlocked([]string{"/a"})
	if store.Get().Status != StatusGranted {
		t.Fatalf("grant was downgraded by stale evidence: %+v", store.Get())
	}
}

func TestDeclineSuppressesUntilCooldown(t *testing.T) {
	store := NewStore(t.TempDir())
	store.NoteBlocked([]string{"/a"})
	store.Begin()
	store.Finish([]string{"/a"}, nil) // helper ran, gate still closed → declined

	if store.Get().Status != StatusDeclined {
		t.Fatalf("status = %q, want declined", store.Get().Status)
	}

	// New denials during cooldown must not re-open the prompt.
	store.NoteBlocked([]string{"/b"})
	st := store.Get()
	if st.Status != StatusDeclined {
		t.Fatalf("cooldown was bypassed: %+v", st)
	}
	if len(st.Blocked) != 2 {
		t.Fatalf("blocked = %v, want the new path recorded", st.Blocked)
	}

	// An expired cooldown asks again.
	store.set(func(st *State) { st.DeclinedAt = "2000-01-01T00:00:00Z" })
	store.NoteBlocked([]string{"/c"})
	if store.Get().Status != StatusNeedsAuth {
		t.Fatalf("expired cooldown did not re-arm: %+v", store.Get())
	}
}

func TestAuthorizeReportsGrantedWhenProbePasses(t *testing.T) {
	home := testHome(t)
	store := NewStore(t.TempDir())
	m := New(home, store)
	m.probe = func(string) error { return nil }
	m.runHelp = func(context.Context, []Target) error { return nil }

	st, err := m.Authorize(context.Background())
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if st.Status != StatusGranted {
		t.Fatalf("status = %q, want granted", st.Status)
	}
}

func TestAuthorizeReportsDeclinedWhenProbeStillDenied(t *testing.T) {
	home := testHome(t)
	store := NewStore(t.TempDir())
	m := New(home, store)
	m.probe = func(path string) error {
		return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
	}
	m.runHelp = func(context.Context, []Target) error { return nil }

	st, err := m.Authorize(context.Background())
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if st.Status != StatusDeclined {
		t.Fatalf("status = %q, want declined", st.Status)
	}
	if len(st.Blocked) == 0 {
		t.Fatal("declined state must keep the blocked list for the UI")
	}
}

func TestAuthorizeReportsFailedWhenHelperErrors(t *testing.T) {
	home := testHome(t)
	store := NewStore(t.TempDir())
	m := New(home, store)
	m.probe = func(string) error { return nil }
	m.runHelp = func(context.Context, []Target) error { return errors.New("helper exploded") }

	st, err := m.Authorize(context.Background())
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if st.Status != StatusFailed {
		t.Fatalf("status = %q, want failed", st.Status)
	}
	if !strings.Contains(st.Error, "helper exploded") {
		t.Fatalf("error = %q, want the helper failure", st.Error)
	}
}

func TestAuthorizeRejectsConcurrentRun(t *testing.T) {
	home := testHome(t)
	m := New(home, NewStore(t.TempDir()))
	started := make(chan struct{})
	release := make(chan struct{})
	m.probe = func(string) error { return nil }
	m.runHelp = func(context.Context, []Target) error {
		close(started)
		<-release
		return nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := m.Authorize(context.Background()); err != nil {
			t.Errorf("first Authorize: %v", err)
		}
	}()
	<-started

	if _, err := m.Authorize(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("second Authorize err = %v, want ErrBusy", err)
	}

	close(release)
	<-done
}

func TestObserveIgnoresUnwatchedOutput(t *testing.T) {
	m := New(testHome(t), NewStore(t.TempDir()))
	if hits := m.Observe("build finished in 3s\n"); len(hits) != 0 {
		t.Fatalf("Observe = %v, want no hits", hits)
	}
	if m.Status().Status != StatusUnknown {
		t.Fatalf("unrelated output changed state: %+v", m.Status())
	}
}
