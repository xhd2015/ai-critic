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
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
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
	// StatusDeclined means the user refused ("don't allow"); we never touch the
	// gated directories and never ask again.
	StatusDeclined Status = "declined"
	// StatusLater means the user chose "later" in the one-time dialog: do not
	// show the dialog again at launch, but a real access may still make macOS
	// ask (that is today's behaviour, chosen deliberately).
	StatusLater Status = "later"
	// StatusFailed means the prompt never appeared (signature mismatch).
	StatusFailed Status = "failed"
)

// Decision is the user-facing, persisted decision shown in the menubar and in
// the startup dialog. It is derived from Status so the API can expose one small
// vocabulary (none|granted|denied|later) instead of the internal states.
type Decision string

const (
	// DecisionNone means nothing has been decided yet: show the one-time
	// startup dialog.
	DecisionNone Decision = "none"
	// DecisionGranted means the user allowed and the read confirmed it.
	DecisionGranted Decision = "granted"
	// DecisionDenied means the user said "don't allow": we skip the directories.
	DecisionDenied Decision = "denied"
	// DecisionLater means the user deferred: no dialog at launch.
	DecisionLater Decision = "later"
)

// Decision maps the internal Status to the vocabulary the UI reads.
func (st State) Decision() Decision {
	switch st.Status {
	case StatusGranted:
		return DecisionGranted
	case StatusDeclined:
		return DecisionDenied
	case StatusLater:
		return DecisionLater
	default:
		// unknown, needs_auth, pending, failed: the user has not decided.
		return DecisionNone
	}
}

// Pending reports an authorize run in flight.
func (st State) Pending() bool { return st.Status == StatusPending }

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

// ProbeCheck reports whether one path is denied by the gate.
type ProbeCheck func(path string) bool

// probeTimeout bounds one target's scan. A hard cap is not belt-and-braces: some
// paths under these directories block in open() and never return. Measured on
// macOS 26.7.3: ~/Library/Group Containers/.SiriTodayViewExtension hangs a plain
// `ls` past 25s with no error and no result. A Go probe using os.Open hung the
// authorize run forever, leaving the gate stuck at "pending".
const probeTimeout = 4 * time.Second

// probeMaxDepth reaches the gated app bundles, which live one level below the
// container roots. Depth 1 misses them: ~/Library/Containers opens fine while
// every *bundle inside it* is denied.
const probeMaxDepth = 2

// ProbeCheckFunc is the production probe: it shells out to `find` and looks for
// the gate's errno text.
//
// `find` is used instead of os.ReadDir because it degrades the way we need: it
// reports "Operation not permitted" per entry and keeps walking, and when one
// entry blocks forever it can be killed by the caller's timeout. A Go directory
// walk cannot be interrupted once it is inside a blocking open().
func ProbeCheckFunc(path string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	// stderr carries the denials; stdout is discarded because only the errno
	// text matters. A non-zero exit is expected whenever an entry is denied.
	cmd := exec.CommandContext(ctx, "/usr/bin/find", path,
		"-mindepth", "1", "-maxdepth", strconv.Itoa(probeMaxDepth), "-print")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()

	// A timeout leaves stderr empty, which would read as "gate open". Treat it
	// as denied so a blocking entry cannot retract a real hint.
	if ctx.Err() == context.DeadlineExceeded {
		return true
	}
	return strings.Contains(strings.ToLower(stderr.String()), errnoText)
}

// Probe returns the targets the current process is denied on.
//
// Every target is scanned with a hard timeout, because one blocking entry must
// not stall the whole check. A timed-out target counts as blocked: the honest
// answer is "we could not confirm this is readable", and treating it as open
// would silently retract a hint the user still needs.
//
// Absent paths are never reported: a machine without Mail must not look like a
// denied gate.
func Probe(targets []Target, check ProbeCheck) []string {
	if check == nil {
		check = ProbeCheckFunc
	}
	var blocked []string
	for _, t := range targets {
		if !exists(t.Path) {
			continue
		}
		if check(t.Path) {
			blocked = append(blocked, t.Path)
		}
	}
	return blocked
}

// exists reports whether path is present, without opening it further.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil || !os.IsNotExist(err)
}
