// Package tccgate detects and resolves macOS "app data" gate denials
// (kTCCServiceSystemPolicyAppData / SystemPolicyAllFiles) for every child
// process ai-critic spawns.
//
// The authorization unit is (service, responsible process), not "which command
// ran". Every spawn site — terminal PTY, cron task, managed service, action
// script — inherits ai-critic as its responsible process, so one grant covers
// all of them. That is why this package keeps a single global state instead of
// tracking per-spawn-point permissions.
package tccgate

import (
	"os"
	"path/filepath"
	"strings"
)

// Status is the single global gate state.
type Status string

const (
	// StatusUnknown means no probe has confirmed whether the gate is open.
	StatusUnknown Status = "unknown"
	// StatusNeedsAuth means a probe was denied and the user has not decided.
	StatusNeedsAuth Status = "needs_auth"
	// StatusPending means a helper is holding the process open across a prompt.
	StatusPending Status = "pending"
	// StatusGranted means the gate is open; children no longer hit EPERM.
	StatusGranted Status = "granted"
	// StatusDeclined means the user refused; we stop asking until cooldown.
	StatusDeclined Status = "declined"
	// StatusFailed means the prompt never appeared (signature mismatch).
	StatusFailed Status = "failed"
)

// Target is one directory macOS gates as another app's data.
type Target struct {
	// Path is absolute.
	Path string `json:"path"`
	// Label is the short form shown in the UI.
	Label string `json:"label"`
}

// Targets returns the gated directories we probe and display. The list is the
// set of containers that produce AppData denials in practice; it is not
// exhaustive because new apps add new containers, which is why the probe also
// treats any "Operation not permitted" under ~/Library as evidence.
func Targets(home string) []Target {
	if home == "" {
		return nil
	}
	lib := filepath.Join(home, "Library")
	return []Target{
		{Path: filepath.Join(lib, "Containers"), Label: "~/Library/Containers"},
		{Path: filepath.Join(lib, "Group Containers"), Label: "~/Library/Group Containers"},
		{Path: filepath.Join(lib, "Application Support"), Label: "~/Library/Application Support"},
		{Path: filepath.Join(lib, "Mail"), Label: "~/Library/Mail"},
		{Path: filepath.Join(lib, "Safari"), Label: "~/Library/Safari"},
		{Path: filepath.Join(lib, "Messages"), Label: "~/Library/Messages"},
	}
}

// errnoText is the suffix the shell tools print when the gate refuses a read.
const errnoText = "operation not permitted"

// Detect reports which targets appear as gate denials in one chunk of child
// output. It matches the errno text plus a target path rather than a specific
// command, so a new spawn site needs no extra wiring: its output only has to
// reach one of the tapped streams.
//
// Detection is evidence collection, not authorization: a hit means "some child
// wanted this", which is what lets the UI explain *why* it is asking instead of
// nagging on a timer.
func Detect(output string, targets []Target) []string {
	if output == "" || len(targets) == 0 {
		return nil
	}
	lower := strings.ToLower(output)
	if !strings.Contains(lower, errnoText) {
		return nil
	}
	var hits []string
	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		if seen[t.Path] {
			continue
		}
		// Match the path as a prefix so a denial on a child directory
		// (~/Library/Containers/com.apple.mail) still counts for its root.
		if strings.Contains(lower, strings.ToLower(t.Path)) {
			seen[t.Path] = true
			hits = append(hits, t.Path)
		}
	}
	return hits
}

// ProbeCheck opens one path. Injected so tests never touch the real gate.
type ProbeCheck func(path string) error

// ReadDirCheck is the production probe: it opens the directory, which is the
// operation macOS gates. A nil error means the gate is open for this path.
func ReadDirCheck(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// Probe returns the targets the current process is denied on.
//
// A target root often opens even when the gate is closed: macOS gates the app
// bundles inside ~/Library/Containers, not the container directory itself, so a
// readable root is not evidence of a grant.
//
// Every child is inspected rather than a sample. A sample looked right and was
// wrong in practice: ~/Library/Containers holds 723 entries and the gated one
// (com.apple.mail) sits at index 490, so any cap reported "granted" while the
// gate was closed. Walking 723 directories costs ~90ms, which is affordable at
// the watcher's 30s cadence and is the only way the answer stops depending on
// directory order.
//
// Absent paths are never reported: a machine without Mail must not look like a
// denied gate.
func Probe(targets []Target, check ProbeCheck) []string {
	if check == nil {
		check = ReadDirCheck
	}
	var blocked []string
	for _, t := range targets {
		if targetBlocked(t.Path, check) {
			blocked = append(blocked, t.Path)
		}
	}
	return blocked
}

// targetBlocked reports whether path, or any child, is denied. It stops at the
// first denial: the answer is a yes/no per target, and a closed gate refuses
// many entries, so scanning the rest only wastes syscalls.
func targetBlocked(path string, check ProbeCheck) bool {
	err := check(path)
	if err != nil {
		return isPermission(err)
	}
	// Root opened. Look for a gated child before declaring the gate open.
	entries, readErr := os.ReadDir(path)
	if readErr != nil {
		// The directory listing itself is denied.
		return isPermission(readErr)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if childErr := check(filepath.Join(path, entry.Name())); childErr != nil && isPermission(childErr) {
			return true
		}
	}
	return false
}

// isPermission reports whether err is the gate refusing a read.
func isPermission(err error) bool {
	return os.IsPermission(err)
}
