package tccgate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestProbeSamplesChildrenBecauseRootsListFine pins the bug a live run exposed:
// ~/Library/Containers opens even while ~/Library/Containers/com.apple.mail is
// denied. A root-only probe reported "granted" and retracted the hint while the
// gate was still closed.
func TestProbeSamplesChildrenBecauseRootsListFine(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "Library", "Containers")
	gated := filepath.Join(root, "com.apple.mail")
	open := filepath.Join(root, "com.example.open")
	for _, d := range []string{gated, open} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	targets := []Target{{Path: root, Label: "~/Library/Containers"}}
	check := func(path string) error {
		if path == gated {
			return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
		}
		return nil
	}

	got := Probe(targets, check)
	if len(got) != 1 || got[0] != root {
		t.Fatalf("Probe = %v, want the container root reported blocked via its gated child", got)
	}
}

// TestProbeReportsGrantedWhenEveryChildOpens is the other half: a grant must
// retract the hint, so the sample must not manufacture a block.
func TestProbeReportsGrantedWhenEveryChildOpens(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "Library", "Mail")
	if err := os.MkdirAll(filepath.Join(root, "Inbox"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := Probe([]Target{{Path: root}}, func(string) error { return nil })
	if len(got) != 0 {
		t.Fatalf("Probe = %v, want no blocked targets when everything opens", got)
	}
}

// TestProbeSkipsAbsentTargets guards the "machine without Mail" case.
func TestProbeSkipsAbsentTargets(t *testing.T) {
	got := Probe([]Target{{Path: filepath.Join(t.TempDir(), "nope")}}, func(string) error { return nil })
	if len(got) != 0 {
		t.Fatalf("Probe = %v, want absent paths ignored", got)
	}
}

// TestProbeFindsGatedChildPastAnySampleCap pins the second bug a live run found.
// A capped sample is order-dependent: ~/Library/Containers has 723 entries and
// the gated com.apple.mail is at index 490, so a cap reported "granted" while the
// gate was closed. The gated child here sits deliberately far past any plausible
// cap.
func TestProbeFindsGatedChildPastAnySampleCap(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "containers")
	const farIndex = 60
	for i := 0; i < farIndex; i++ {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("open-%03d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gated := filepath.Join(root, "zzz-gated")
	if err := os.MkdirAll(gated, 0o755); err != nil {
		t.Fatal(err)
	}

	got := Probe([]Target{{Path: root}}, func(path string) error {
		if path == gated {
			return &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
		}
		return nil
	})
	if len(got) != 1 || got[0] != root {
		t.Fatalf("Probe = %v, want the root reported blocked via a child past the cap", got)
	}
}
