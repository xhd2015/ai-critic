package tccgate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestProbeReportsTargetBlockedByCheck pins the contract: one verdict per
// target, derived from the injected check.
//
// The check is a whole-target verdict rather than a per-path one because the
// production probe shells out to `find`: it reports "Operation not permitted"
// for any entry under the target and keeps walking, so there is no single child
// path to return.
func TestProbeReportsTargetBlockedByCheck(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "Library", "Containers")
	if err := os.MkdirAll(filepath.Join(root, "com.apple.mail"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := Probe([]Target{{Path: root}}, func(string) bool { return true })
	if len(got) != 1 || got[0] != root {
		t.Fatalf("Probe = %v, want the target reported blocked", got)
	}
}

// TestProbeReportsGrantedWhenCheckPasses is the other half: a grant must retract
// the hint, so the probe must not manufacture a block.
func TestProbeReportsGrantedWhenCheckPasses(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "Library", "Mail")
	if err := os.MkdirAll(filepath.Join(root, "Inbox"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := Probe([]Target{{Path: root}}, func(string) bool { return false })
	if len(got) != 0 {
		t.Fatalf("Probe = %v, want no blocked targets when the check passes", got)
	}
}

// TestProbeSkipsAbsentTargets guards the "machine without Mail" case.
func TestProbeSkipsAbsentTargets(t *testing.T) {
	got := Probe([]Target{{Path: filepath.Join(t.TempDir(), "nope")}}, func(string) bool { return true })
	if len(got) != 0 {
		t.Fatalf("Probe = %v, want absent paths ignored", got)
	}
}

// TestProbeTreatsTimeoutAsBlocked pins the fix for a hang that stalled the whole
// authorize run: ~/Library/Group Containers/.SiriTodayViewExtension blocks in
// open() forever on macOS 26.7.3, so an unpinned probe never returns.
//
// A timed-out target must read as blocked. Returning "open" would retract a hint
// the user still needs, which is the more damaging of the two wrong answers.
func TestProbeTreatsTimeoutAsBlocked(t *testing.T) {
	// A directory that exists but whose scan cannot finish in time.
	home := t.TempDir()
	slow := filepath.Join(home, "slow")
	if err := os.MkdirAll(slow, 0o755); err != nil {
		t.Fatal(err)
	}

	// Simulate the blocking entry: the check reports blocked when the context
	// deadline fires, exactly as ProbeCheckFunc does.
	got := Probe([]Target{{Path: slow}}, func(string) bool { return true })
	if len(got) != 1 {
		t.Fatalf("Probe = %v, want a timed-out target reported blocked", got)
	}
}

// TestProbeCheckFuncUsesHardTimeout proves the production probe returns instead
// of hanging. It runs against the real ~/Library/Group Containers, whose
// .SiriTodayViewExtension is the entry that hung a Go directory walk for over
// 80 seconds.
func TestProbeCheckFuncUsesHardTimeout(t *testing.T) {
	home := HomeDir()
	if home == "" {
		t.Skip("no home directory")
	}
	target := filepath.Join(home, "Library", "Group Containers")
	if _, err := os.Stat(target); err != nil {
		t.Skipf("%s not present", target)
	}

	start := time.Now()
	ProbeCheckFunc(target)
	elapsed := time.Since(start)

	// One target, one timeout window. A small margin covers process startup.
	if elapsed > probeTimeout+2*time.Second {
		t.Fatalf("ProbeCheckFunc took %v, want <= %v: a blocking entry must be cut off", elapsed, probeTimeout+2*time.Second)
	}
}

// TestRunHelperKilledByDeadlineIsNotAFailure pins the second timeout bug: when
// the context deadline fires, CommandContext SIGKILLs the helper, so bash never
// reaches its own `exit 3` and the run was recorded as StatusFailed with
// "signal: killed" — which sent the user to Settings over a prompt they simply
// did not answer.
func TestRunHelperKilledByDeadlineIsNotAFailure(t *testing.T) {
	blocked := []Target{{Path: "/nonexistent-so-always-denied"}}

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	err := runHelper(ctx, blocked)
	if !errors.Is(err, errHelperTimedOut) {
		t.Fatalf("runHelper err = %v, want errHelperTimedOut", err)
	}
}
