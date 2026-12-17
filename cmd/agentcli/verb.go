package agentcli

import (
	"fmt"
	"strings"

	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// g2pVerb is the wording of one gitp2p action. `sync` and `mirror` do the same
// work under the hood; what differs is what the output says about it. The point
// of mirror is that there is no flag to get wrong, so its output must not read
// like there were one: no "sync", no "force".
type g2pVerb struct {
	// progress is the label of the line that reports the payload: "syncing".
	progress string
	// done is the verdict word after a change: "synced".
	done string
	// noop is the verdict when there is nothing to do: "already in sync".
	noop string
	// stateDone and stateNoop are what a child checkout reports.
	stateDone string
	stateNoop string
	// mapping says where else to go when a worktree belongs to another checkout.
	mapping string
	// stripForce drops the "force+" prefix of an action: it is a statement about
	// a flag, and mirror does not have one.
	stripForce bool
}

var syncVerb = g2pVerb{
	progress: "syncing", done: "synced", noop: "already in sync",
	stateDone: "synced", stateNoop: "in sync",
	mapping: "sync somewhere else with --remote <path>",
}

var mirrorVerb = g2pVerb{
	progress: "mirror", done: "mirrored", noop: "already identical",
	stateDone: "mirrored", stateNoop: "identical",
	mapping:    "mirror somewhere else with --remote <path>",
	stripForce: true,
}

// verbFor picks the wording of an action (status reads like sync).
func verbFor(action string) g2pVerb {
	if action == "mirror" {
		return mirrorVerb
	}
	return syncVerb
}

// actionText is what an action label reads: "force+files" for a forced sync,
// "files" for a mirror.
func (v g2pVerb) actionText(action string) string {
	if v.stripForce {
		return strings.TrimPrefix(action, "force+")
	}
	return action
}

// stateWord is the verdict of one run.
func (v g2pVerb) stateWord(res gitp2p.SyncResult, dryRun bool) string {
	if res.Action == "init" {
		// The first sync only plans here: the worktree does not exist yet.
		return "would create"
	}
	if res.Noop {
		return v.noop
	}
	if dryRun {
		return fmt.Sprintf("would send %s (%s)", v.actionText(res.Action), humanBytes(res.Bytes))
	}
	return v.done
}

// childNoop reports whether a child's state means "nothing to do", whichever
// wording the run used.
func childNoop(state string) bool {
	return state == "in sync" || state == "identical"
}

// childChanged reports whether a child's state means "it moved".
func childChanged(state string) bool {
	return state == "synced" || state == "mirrored"
}
