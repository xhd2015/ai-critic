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
	store.Finish(nil, false, nil)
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

func TestDeclineStopsReAsk(t *testing.T) {
	store := NewStore(t.TempDir())
	store.NoteBlocked([]string{"/a"})
	store.Begin()
	// helper ran, the prompt appeared and the user answered "don't allow"
	store.Finish([]string{"/a"}, false, nil)

	if store.Get().Status != StatusDeclined {
		t.Fatalf("status = %q, want declined", store.Get().Status)
	}
	if store.Get().Decision() != DecisionDenied {
		t.Fatalf("decision = %q, want denied", store.Get().Decision())
	}

	// Stale evidence must not reopen the question the user already answered:
	// this is how the old 30s probe turned into endless prompts.
	store.NoteBlocked([]string{"/b"})
	st := store.Get()
	if st.Status != StatusDeclined {
		t.Fatalf("denied was reopened by stale evidence: %+v", st)
	}
	if len(st.Blocked) != 2 {
		t.Fatalf("blocked = %v, want the new path recorded", st.Blocked)
	}
}

func TestTimeoutRecordsLaterNotDeclined(t *testing.T) {
	store := NewStore(t.TempDir())
	store.NoteBlocked([]string{"/a"})
	store.Begin()
	// helper ran its whole budget and nobody answered
	store.Finish([]string{"/a"}, true, nil)

	st := store.Get()
	if st.Status != StatusLater {
		t.Fatalf("status = %q, want later", st.Status)
	}
	if st.Decision() != DecisionLater {
		t.Fatalf("decision = %q, want later", st.Decision())
	}
	// 'later' means: don't show the startup dialog again; a real access may still
	// make macOS ask (today's behaviour, chosen deliberately).
	store.NoteBlocked([]string{"/b"})
	if store.Get().Status != StatusLater {
		t.Fatalf("later was reopened by evidence: %+v", store.Get())
	}
}

func TestDecideRecordsExplicitAnswers(t *testing.T) {
	store := NewStore(t.TempDir())
	if store.Get().Decision() != DecisionNone {
		t.Fatalf("fresh decision = %q, want none", store.Get().Decision())
	}

	if got := store.Decide(DecisionDenied); got.Status != StatusDeclined || got.Decision() != DecisionDenied {
		t.Fatalf("Decide(denied) = %+v", got)
	}
	if got := store.Decide(DecisionLater); got.Status != StatusLater || got.Decision() != DecisionLater {
		t.Fatalf("Decide(later) = %+v", got)
	}
	// DecisionNone is the "re-check" path: the dialog appears again.
	if got := store.Decide(DecisionNone); got.Decision() != DecisionNone {
		t.Fatalf("Decide(none) = %+v, want decision none", got)
	}
}

func TestDecisionVocabulary(t *testing.T) {
	cases := []struct {
		status Status
		want   Decision
	}{
		{StatusUnknown, DecisionNone},
		{StatusNeedsAuth, DecisionNone},
		{StatusPending, DecisionNone},
		{StatusFailed, DecisionNone},
		{StatusGranted, DecisionGranted},
		{StatusDeclined, DecisionDenied},
		{StatusLater, DecisionLater},
	}
	for _, tc := range cases {
		if got := (State{Status: tc.status}).Decision(); got != tc.want {
			t.Fatalf("%q → %q, want %q", tc.status, got, tc.want)
		}
	}
}

func TestDecideRejectsUnknownValue(t *testing.T) {
	m := New(testHome(t), NewStore(t.TempDir()))
	if _, err := m.Decide(Decision("nope")); err == nil {
		t.Fatal("Decide accepted an unknown decision")
	}
}

func TestAuthorizeReportsGrantedWhenProbePasses(t *testing.T) {
	home := testHome(t)
	store := NewStore(t.TempDir())
	m := New(home, store)
	m.probe = func(string) bool { return false }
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
	m.probe = func(string) bool { return true }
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

func TestAuthorizeTimeoutRecordsLater(t *testing.T) {
	home := testHome(t)
	m := New(home, NewStore(t.TempDir()))
	m.probe = func(string) bool { return true }
	m.runHelp = func(context.Context, []Target) error { return errHelperTimedOut }

	st, err := m.Authorize(context.Background())
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if st.Status != StatusLater {
		t.Fatalf("status = %q, want later after a timeout", st.Status)
	}
}

func TestAuthorizeReportsFailedWhenHelperErrors(t *testing.T) {
	home := testHome(t)
	store := NewStore(t.TempDir())
	m := New(home, store)
	m.probe = func(string) bool { return false }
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
	m.probe = func(string) bool { return false }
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

// TestDeniedGatedPathOnlyWhenDenied proves the disk walk only skips the gated
// folders after an explicit "don't allow": before a decision (or after a grant)
// the scan must still run normally.
func TestDeniedGatedPathOnlyWhenDenied(t *testing.T) {
	home := testHome(t)
	m := New(home, NewStore(t.TempDir()))
	mail := filepath.Join(home, "Library", "Mail")
	gated := filepath.Join(home, "Library", "Containers")

	// Undecided: the scanner is allowed to look.
	if m.DeniedGatedPath(mail) {
		t.Fatal("undecided gate must not skip the folder")
	}

	m.Decide(DecisionDenied)
	if !m.DeniedGatedPath(mail) {
		t.Fatal("denied gate must skip a gated folder")
	}
	if !m.DeniedGatedPath(filepath.Join(gated, "com.apple.mail")) {
		t.Fatal("denied gate must skip a child of a gated folder")
	}
	if m.DeniedGatedPath(filepath.Join(home, "Documents")) {
		t.Fatal("non-gated path must not be skipped")
	}

	// A grant re-enables the walk.
	m.Decide(DecisionGranted)
	if m.DeniedGatedPath(mail) {
		t.Fatal("granted gate must not skip the folder")
	}
}

// TestNotePermissionDeniedReopensStaleGrant pins the reset/re-signing path: our
// stored decision said granted but a live read is refused, so the macOS record
// is gone (tccutil reset) or the app was re-signed. The dialog must appear again
// instead of the app assuming it still has access.
func TestNotePermissionDeniedReopensStaleGrant(t *testing.T) {
	home := testHome(t)
	m := New(home, NewStore(t.TempDir()))
	m.Decide(DecisionGranted)

	mail := filepath.Join(home, "Library", "Mail")
	m.NotePermissionDenied(mail)
	if m.Status().Decision() != DecisionNone {
		t.Fatalf("decision = %q after a live refusal, want none (ask again)", m.Status().Decision())
	}

	// A refusal on an unrelated path must not re-open the question.
	m.Decide(DecisionGranted)
	m.NotePermissionDenied(filepath.Join(home, "Documents"))
	if m.Status().Decision() != DecisionGranted {
		t.Fatalf("decision = %q, non-gated refusal must leave the grant", m.Status().Decision())
	}
}
