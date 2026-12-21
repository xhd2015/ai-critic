package tccgate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// holdTimeout bounds one authorize run. A user who never answers must not leave
// a helper holding directory handles forever.
//
// 30s is a compromise: long enough that someone reading the prompt can click,
// short enough that a case where macOS will *not* prompt fails in half a minute
// instead of two. Measured on macOS 26.7.3: once a decision is recorded for the
// bundle, tccd answers AUTHREQ_RESULT authValue=0 authReason=5 with no
// AUTHREQ_PROMPTING at all, so no helper of any length can revive the prompt.
const holdTimeout = 30 * time.Second

// errHelperTimedOut means the helper ran its full budget without the gate
// opening: the user ignored the prompt or refused it. That is a decision, not a
// failure, so it must not be recorded as StatusFailed — the UI would then send
// the user to Settings over a prompt they simply did not answer.
var errHelperTimedOut = errors.New("timed out waiting for the macOS prompt")

// Manager owns the gate: the state store, the detection tap, and the one
// in-flight authorize run.
type Manager struct {
	store   *Store
	home    string
	targets []Target

	mu      sync.Mutex
	running bool

	// probe and runHelp are injected by tests.
	probe   ProbeCheck
	runHelp func(ctx context.Context, targets []Target) error
}

// New builds a manager for home. An empty home disables detection.
func New(home string, store *Store) *Manager {
	if store == nil {
		store = DefaultStore()
	}
	return &Manager{
		store:   store,
		home:    home,
		targets: Targets(home),
		probe:   ProbeCheckFunc,
	}
}

// Targets returns the gated directories this manager watches.
func (m *Manager) Targets() []Target { return m.targets }

// Status returns the current record.
func (m *Manager) Status() State { return m.store.Get() }

// Observe scans one chunk of child output and records any denial it proves.
// Callers pass PTY output, cron log text, or service log text; the detection
// deliberately does not care which spawn site produced it.
func (m *Manager) Observe(output string) []string {
	hits := Detect(output, m.targets)
	if len(hits) > 0 {
		m.store.NoteBlocked(hits)
	}
	return hits
}

// ErrBusy reports a second concurrent authorize attempt.
var ErrBusy = errors.New("an authorization is already in progress")

// StartAuthorize begins an authorize run and returns immediately with the
// pending state.
//
// It must not block: the helper waits up to holdTimeout for a human answer, and
// an HTTP request that hangs for two minutes reads as a hung app. The UI polls
// status, which is also what lets "Waiting for macOS…" be a real state rather
// than a spinner on a socket.
func (m *Manager) StartAuthorize(ctx context.Context) (State, error) {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return m.store.Get(), ErrBusy
	}
	if len(m.targets) == 0 {
		m.mu.Unlock()
		return m.store.Get(), fmt.Errorf("no home directory to authorize")
	}
	m.running = true
	pending := m.store.Begin()
	m.mu.Unlock()

	// The helper outlives the request that started it: the user answers the
	// system prompt after the HTTP response is long gone.
	go func() {
		defer func() {
			m.mu.Lock()
			m.running = false
			m.mu.Unlock()
		}()
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), holdTimeout)
		defer cancel()

		run := m.runHelp
		if run == nil {
			run = runHelper
		}
		helperErr := run(runCtx, m.targets)
		// A timeout is the user's answer ("no answer" → later), not a fault.
		timedOut := errors.Is(helperErr, errHelperTimedOut)
		if timedOut {
			helperErr = nil
		}

		// Re-probe as the app itself. The helper and this process share one
		// responsible process, so a probe here answers "is the gate open now"
		// for every spawn site.
		blocked := Probe(m.targets, m.probe)
		m.store.Finish(blocked, timedOut, helperErr)
	}()

	return pending, nil
}

// DeniedGatedPath reports whether logical lies inside a gated directory the
// user explicitly declined ("don't allow")
//
// The scanner calls this so a refused folder is never touched again: touching it
// makes macOS ask the same question a second time, which is exactly the promise
// "never ask again" rules out.
func (m *Manager) DeniedGatedPath(logical string) bool {
	if m.store.Get().Decision() != DecisionDenied {
		return false
	}
	for _, t := range m.targets {
		if logical == t.Path || strings.HasPrefix(logical, t.Path+"/") {
			return true
		}
	}
	return false
}

// DeniedGatedPath is the package-level form the disk scanner calls.
func DeniedGatedPath(logical string) bool { return Get().DeniedGatedPath(logical) }

// SkipReasonDenied is the report reason shown next to a skipped folder.
const SkipReasonDenied = "not allowed by macOS (app data gate)"

// NotePermissionDenied re-opens the one-time question when a live read refused
// a gated folder while the stored decision said granted.
//
// That is a reset (tccutil) or a re-signing: macOS dropped its record but ours
// still says granted. Stale log lines must NOT do this (NoteBlocked leaves a
// decided state alone) — this comes from an actual refusal, so it is news.
func (m *Manager) NotePermissionDenied(logical string) {
	if m.store.Get().Decision() != DecisionGranted {
		return
	}
	for _, t := range m.targets {
		if logical == t.Path || strings.HasPrefix(logical, t.Path+"/") {
			m.store.Decide(DecisionNone)
			return
		}
	}
}

// NoteScanPermissionDenied is the package-level form the disk scanner calls.
func NoteScanPermissionDenied(logical string) { Get().NotePermissionDenied(logical) }

// Decide applies an explicit answer from the one-time startup dialog:
// DecisionDenied, DecisionLater or DecisionNone (reset to "ask again").
func (m *Manager) Decide(decision Decision) (State, error) {
	switch decision {
	case DecisionDenied, DecisionLater, DecisionGranted, DecisionNone:
	default:
		return m.store.Get(), fmt.Errorf("unknown decision %q", decision)
	}
	// A decision replaces an in-flight run: the helper would otherwise overwrite
	// it when it settles. The run itself keeps running (it cannot be cancelled
	// from here), but its result is discarded by the store's last-writer-wins.
	return m.store.Decide(decision), nil
}

// PromptPossible reports whether a helper run can plausibly produce a system
// prompt, given what the store already knows.
//
// A recorded refusal means macOS will answer future requests silently
// (authReason=5, no prompt), so asking the user to click "Authorize once" again
// would only waste 30s and then report the same refusal. In that state the UI
// must offer the settings fallback instead.
func (m *Manager) PromptPossible() bool {
	switch m.store.Get().Status {
	case StatusDeclined, StatusFailed:
		return false
	default:
		return true
	}
}

// Authorize runs the helper synchronously and returns the settled state. Tests
// use it; HTTP handlers use StartAuthorize so the request does not hang.
func (m *Manager) Authorize(ctx context.Context) (State, error) {
	if _, err := m.StartAuthorize(ctx); err != nil {
		return m.store.Get(), err
	}
	// Wait for the async run to settle.
	for {
		st := m.store.Get()
		if st.Status != StatusPending {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// runHelper keeps one process alive across the system prompt, because a
// short-lived child is exactly the bug this package exists to fix: the prompt
// outlives its accessor, the answer is discarded, and the next access asks
// again.
//
// The loop re-runs `ls` on each target instead of opening a descriptor once.
// Each iteration is a fresh access, so the prompt covers the directory as a
// path — not as a handle the helper happened to hold. It exits as soon as a
// denied target becomes readable, which is the signal that the user answered.
func runHelper(ctx context.Context, targets []Target) error {
	var b strings.Builder
	b.WriteString("end=$(( $(date +%s) + ")
	b.WriteString(fmt.Sprint(int(holdTimeout / time.Second)))
	b.WriteString(" ))\n")
	b.WriteString("while [ \"$(date +%s)\" -lt \"$end\" ]; do\n")
	b.WriteString("  denied=0\n")
	for _, t := range targets {
		q := shellQuote(t.Path)
		b.WriteString("  /bin/ls " + q + " >/dev/null 2>&1 || denied=1\n")
	}
	b.WriteString("  [ \"$denied\" = 0 ] && exit 0\n")
	b.WriteString("  sleep 1\n")
	b.WriteString("done\n")
	b.WriteString("exit 3\n")

	cmd := exec.CommandContext(ctx, "/bin/bash", "-c", b.String())
	err := cmd.Run()
	// The context deadline is the authoritative timeout signal, not the shell's
	// exit code. CommandContext kills the child when the deadline fires (SIGKILL,
	// reported as "signal: killed"), so bash never reaches its own `exit 3`;
	// keying off the exit code recorded a routine no-answer as a hard failure.
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errHelperTimedOut
	}
	// exit 3 still covers the shell finishing its own budget first.
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 3 {
		return errHelperTimedOut
	}
	return err
}

// shellQuote single-quotes a path for /bin/bash.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// HomeDir returns the current user's home, or "" when it cannot be resolved.
func HomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}
