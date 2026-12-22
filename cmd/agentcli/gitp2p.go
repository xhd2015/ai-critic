package agentcli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/cmd/agentcli/testhooks"
	"github.com/xhd2015/ai-critic/server/tunnelauth"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
	"github.com/xhd2015/dot-pkgs/go-pkgs/pathfmt"
	lessflags "github.com/xhd2015/less-flags"
)

const gitp2pHelp = `Usage: remote-agent gitp2p [OPTIONS] <action>

Compare (and align) two checkouts of the same repository that live on different
machines, without any git credential.

Actions:
  status        compare history and working tree; reports what differs
  sync          make the server's checkout match this machine's; it refuses
                when that would discard work only the server had
  mirror        make the server's checkout identical to this machine's, always:
                work that only the server had is backed up first (a
                gitp2p-backup-<ts> branch plus a worktree in the server's temp
                dir, with the commands to inspect and restore it). A missing
                server path is created on the first run. This is the one write
                action for day-to-day use: nothing to remember, no flag to add

Options:
  --local DIR   checkout to sync (default: the git toplevel of the current
                directory; running from a subdirectory prints a notice)
  --remote PATH checkout on the server. Applies to this run only; without it the
                path is always derived from this checkout's own path with $HOME
                folded to "~", i.e. mirrored under --user's home — so two
                checkouts never share a remote directory, and nested checkouts
                mirror nested (a parent worktree holds its children)
  --user NAME   pod user to run as (default: root, which has no toolchain)
  --tunnel NAME run the remote side through this Tunnel Service peer instead of
                the server. The peer serves the same API, running on its own
                machine: registered as root it serves any --user ("~" is that
                user's home and the files it writes are theirs), registered as
                an ordinary account it serves only that account. The peer needs
                no inbound connection: it is already registered on the server
                this command targets. An --alias that records a tunnel uses it
                when --tunnel is not given; both may be given only when they
                name the same peer
  --no-children (sync/status) do not touch the nested checkouts this one contains
  --exclude PAT skip this path prefix (repeatable); defaults: .build/ artifacts/
                node_modules/ dist/
  --timings     print how long each stage of the run took
  --parallel N  (sync) how many nested checkouts sync at once (default 4)
  --verbose     expand each nested checkout's full report
  --force-match-local
                (sync) overwrite the server checkout even when that discards
                work only it had; the server backs it up first. On a missing (or
                empty) server path it is what creates it — nothing is overwritten
                there: the repository is cached under the server's repos dir
                (matched by remote.origin.url), a git worktree is added from that
                cache on the same branch, and this machine's uncommitted changes
                are copied in
  --dry-run     (sync) print the plan, change nothing
  --max-mb N    (sync) refuse payloads larger than N MiB (default 64)
  --json        machine-readable output (no ANSI)
  -h, --help

Every run prints where it goes and as whom: "target <path> (derived|explicit)",
"tunnel <name>" when the run goes through a peer, and "as <user>".

How it works: the local side is read with plain git; the server reports its
state as JSON over its own endpoint (/api/gitp2p), and the commits a comparison
or a sync needs travel the same way, so no port is opened and nothing dials back
to this machine. The server path is always a worktree: the first sync makes it
one from a cached clone, later syncs are incremental. Symlinks travel as
symlinks, with a relative target (an absolute one names a path that does not
exist on the other machine); git-ignored files never travel.

This machine keeps its own identity and cache in ~/.ai-critic: owner_id and
where the cache lives are recorded in <profile>-gitp2p.json, the cache itself
in gitp2p-scratch beside it. A host that embeds this CLI (devnet) passes its own
paths instead, so each host owns its state; an old devnet home is read once to
keep an existing owner_id and cache.

A sync never discards work that exists only on the server: it refuses unless the
server's working tree is untouched, or holds exactly what a previous sync put
there (refs/gitp2p/last-sync). --force-match-local overrides that refusal; the
server then first creates a backup branch gitp2p-backup-<ts> plus a worktree in
its temp directory holding the exact pre-sync content, and prints how to
inspect, diff and restore it.

Exit codes: status 0 identical, 2 different, 1 error.
             sync   0 synced or already in sync, 2 conflict, 1 error.
             mirror 0 mirrored or already identical, 2 conflict, 1 error.

Examples:
  remote-agent gitp2p mirror --user modern-go     # this checkout's pod copy = local
  remote-agent gitp2p mirror --tunnel work.dev    # the same, through a peer
  remote-agent gitp2p --local ~/src/ai --remote /work/repos/ai status
  remote-agent gitp2p --local ~/src/ai --remote /work/repos/ai sync
  remote-agent gitp2p --local ~/src/ai --remote /work/repos/ai sync --dry-run
`

// gitP2PArgs is the parsed command line of `remote-agent gitp2p`.
type gitP2PArgs struct {
	Action   string
	Local    string
	Remote   string
	User     string
	Excludes []string
	JSON     bool
	DryRun   bool
	Force    bool
	MaxMB    int
	// LocalWas is the directory the user was in, when it differed from the git
	// toplevel --local resolved to.
	LocalWas string
	// RemoteDerived records that --remote came from the local path rather than
	// the command line.
	RemoteDerived bool
	// RemoteExplicit records that the target is the user's choice (--remote here
	// or a recorded one), not a derivation, so it is never second-guessed.
	RemoteExplicit bool
	// NoChildren keeps a sync to this checkout alone.
	NoChildren bool
	// Parallel is how many nested checkouts sync at once (default 4).
	Parallel int
	// Verbose prints every nested checkout's full report instead of one line.
	Verbose bool
	// Timings prints how long each stage of the run took.
	Timings bool
	// Tunnel names the Tunnel Service peer that serves the remote side; empty
	// means the server itself.
	Tunnel string
}

// parseGitP2PArgs parses the flags and the single positional action. The action
// may appear before or after the flags.
func parseGitP2PArgs(args []string) (gitP2PArgs, error) {
	var out gitP2PArgs
	rest, err := lessflags.
		String("--local", &out.Local).
		String("--remote", &out.Remote).
		String("--user", &out.User).
		StringSlice("--exclude", &out.Excludes).
		Bool("--json", &out.JSON).
		Bool("--dry-run", &out.DryRun).
		Bool("--force-match-local", &out.Force).
		Bool("--no-children", &out.NoChildren).
		Int("--parallel", &out.Parallel).
		Bool("--verbose", &out.Verbose).
		Bool("--timings", &out.Timings).
		Int("--max-mb", &out.MaxMB).
		String("--tunnel", &out.Tunnel).
		HelpFunc("-h,--help", func() { fmt.Print(gitp2pHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		return out, err
	}
	if len(rest) != 1 {
		return out, fmt.Errorf("gitp2p needs exactly one action (status or sync); see 'remote-agent gitp2p --help'")
	}
	switch rest[0] {
	case "status", "sync", "mirror":
		out.Action = rest[0]
	default:
		return out, fmt.Errorf("unknown gitp2p action %q (want status or sync)", rest[0])
	}
	if out.Action == "mirror" {
		// The whole point of mirror: the destructive half is not a flag.
		out.Force = true
	}
	if out.Tunnel != "" && !tunnelauth.ValidName(out.Tunnel) {
		return out, fmt.Errorf("invalid tunnel name %q", out.Tunnel)
	}
	return out, nil
}

// combineGlobalGitP2PFlags merges the two spellings of --user: the global flag
// before the command (remote-agent --user modern-go gitp2p mirror) and gitp2p's
// own flag after it (remote-agent gitp2p mirror --user modern-go). Naming two
// different values is an error rather than a silent pick.
func combineGlobalGitP2PFlags(parsed *gitP2PArgs, user string) error {
	if user != "" {
		if parsed.User != "" && parsed.User != user {
			return fmt.Errorf("--user was given twice with different names (%q and %q)", user, parsed.User)
		}
		parsed.User = user
	}
	return nil
}

// mergeGitP2PTunnel folds the tunnel of the invocation — --tunnel before the
// command, or the tunnel an --alias recorded — together with gitp2p's own
// --tunnel flag. A second name that differs is an error, never a silent pick.
func mergeGitP2PTunnel(parsed *gitP2PArgs, inherited tunnelChoice) error {
	if inherited.name == "" {
		return nil
	}
	if parsed.Tunnel == "" {
		parsed.Tunnel = inherited.name
		return nil
	}
	if parsed.Tunnel == inherited.name {
		return nil
	}
	return tunnelMismatchError(parsed.Tunnel, inherited)
}

// exitCodeForState maps a comparison outcome onto the documented exit code.
func exitCodeForState(state gitp2p.State) (int, bool) {
	switch state {
	case gitp2p.StateIdentical:
		return 0, true
	case gitp2p.StateAhead, gitp2p.StateBehind:
		return 2, true
	case gitp2p.StateDiverged:
		return 3, true
	default:
		return 1, false
	}
}

// runGitP2P implements `remote-agent gitp2p`. inherited is the invocation's
// tunnel (--tunnel before the command, or the tunnel an --alias recorded) and
// user is the global --user flag; the gitp2p parser accepts its own spellings
// of both.
func runGitP2P(resolve func() (*client.Client, error), inherited tunnelChoice, user string, args []string) error {
	if wantsHelp(args) {
		fmt.Print(gitp2pHelp)
		return nil
	}
	parsed, err := parseGitP2PArgs(args)
	if err != nil {
		return err
	}
	if err := combineGlobalGitP2PFlags(&parsed, user); err != nil {
		return err
	}
	if err := mergeGitP2PTunnel(&parsed, inherited); err != nil {
		return err
	}
	if err := resolveLocalPath(&parsed); err != nil {
		return err
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	if err := resolveRemotePath(&parsed); err != nil {
		return err
	}
	// The transport comes before the first line of output: a tunnel peer that
	// is unreachable, or a --user the peer cannot serve, fails before anything
	// is printed as if the run were going ahead.
	ep, err := newGitP2PEndpoint(cli, &parsed)
	if err != nil {
		return err
	}
	if !parsed.JSON {
		printTargetLines(parsed)
	}
	if parsed.Action == "sync" || parsed.Action == "mirror" {
		return runGitP2PSync(ep, parsed)
	}
	return runGitP2PStatus(ep, parsed)
}

// printTargetLines says where this run goes and as whom: a derived path is not
// obvious from the local directory alone, and an agent needs to know which pod
// checkout it just synced.
func printTargetLines(parsed gitP2PArgs) {
	source := "explicit --remote"
	if parsed.RemoteDerived {
		source = "derived"
	}
	fmt.Printf("target   %s   (%s)\n", parsed.Remote, source)
	if parsed.Tunnel != "" {
		fmt.Printf("tunnel   %s\n", parsed.Tunnel)
	}
	if parsed.User != "" {
		fmt.Printf("as       %s\n", parsed.User)
		return
	}
	if parsed.Tunnel != "" {
		// A peer serves its own account only; it is unnamed here because its
		// passwd entry did not resolve, so requests carry no user.
		fmt.Printf("as       the tunnel peer's own account\n")
		return
	}
	fmt.Printf("as       root (pass --user <name> to use that toolchain)\n")
}

func runGitP2PStatus(ep gitp2pEndpoint, parsed gitP2PArgs) error {
	// status needs the same comparison sync performs, so run it as a dry run:
	// one implementation, so the two verbs can never drift apart.
	res, err := gitp2p.Sync(context.Background(), gitp2p.SyncOptions{
		Local:       parsed.Local,
		Remote:      parsed.Remote,
		User:        parsed.User,
		Source:      portableSource(parsed.Local),
		OwnerID:     ownerID(),
		Host:        hostname(),
		Excludes:    excludesWithDefaults(parsed.Excludes),
		DryRun:      true,
		Facts:       &httpFacts{ep: ep, user: parsed.User},
		Fetcher:     &endpointFetcher{ep: ep, quiet: parsed.JSON},
		Uploader:    &httpUploader{ep: ep},
		Initializer: &httpInitializer{ep: ep, user: parsed.User},
	})
	if me, isMapping := err.(*gitp2p.MappingError); isMapping {
		printMappingError(me, verbFor(parsed.Action))
		return &ExitError{Code: 2}
	}
	conflict, isConflict := err.(*gitp2p.ConflictError)
	if err != nil && !isConflict {
		return err
	}

	filesEqual := res.Local.Tree != "" && res.Local.Tree == res.Remote.Tree
	if parsed.JSON {
		out, mErr := json.MarshalIndent(statusJSON{
			Local:            res.Local,
			Remote:           res.Remote,
			IgnoredMode:      res.Mode,
			EffectiveIgnored: res.EffectiveIgnored,
			State:            res.State,
			Ahead:            res.Ahead,
			Behind:           res.Behind,
			FilesEqual:       filesEqual,
			Bytes:            res.Bytes,
			Paths:            res.Paths,
			Conflict:         conflictReason(conflict),
			Timings:          timingsOrNil(res, parsed),
			LocalPath:        parsed.Local,
			LocalWas:         parsed.LocalWas,
			Target:           targetOf(parsed),
			User:             parsed.User,
			Conflicts:        conflictsJSON(res.Conflicts),
			RemoteDerived:    parsed.RemoteDerived,
			Mapping:          res.Remote.Mapping,
		}, "", "  ")
		if mErr != nil {
			return mErr
		}
		fmt.Println(string(out))
	} else {
		fmt.Printf("local    %s  %s  dirty %d\n", shortSHA(res.Local.Head), localBranch(parsed.Local), res.Local.Dirty)
		fmt.Printf("remote   %s  %s  dirty %d\n", shortHead(res.Remote), res.Remote.Branch, res.Remote.Dirty)
		fmt.Printf("history  %s\n", historyLine(res))
		fmt.Printf("files    %s\n", filesLine(res, filesEqual))
		fmt.Printf("ignored  %s\n", ignoredLine(res.Mode, res.EffectiveIgnored, res.LocalIgnored, res.Remote.Ignored))
		if line := skippedLine(res); line != "" {
			fmt.Println(line)
		}
		fmt.Printf("mapped   %s\n", mappedLine(res))
		printTimings(res, parsed)
		if kids := statusChildren(ep, parsed); len(kids) > 0 {
			fmt.Printf("children %s\n", childrenSummary(kids))
			if parsed.Verbose {
				for _, c := range kids {
					fmt.Printf("  %-28s %-11s %s\n", c.Rel, c.State, c.Detail)
				}
			}
		}
		if isConflict {
			fmt.Fprintf(os.Stderr, "Error: %s\n", conflict.Reason)
			for _, detail := range conflict.Detail {
				fmt.Fprintf(os.Stderr, "  %s\n", detail)
			}
			printConflicts(res.Conflicts)
			return &ExitError{Code: 2}
		}
		if res.Noop {
			fmt.Printf("state    in sync\n")
			return nil
		}
		fmt.Printf("state    differs (%s, %s)\n", res.Action, humanBytes(res.Bytes))
	}

	if isConflict {
		return &ExitError{Code: 2}
	}
	if res.Noop {
		return nil
	}
	return &ExitError{Code: 2}
}

// statusJSON is the machine-readable status report.
type statusJSON struct {
	Local            gitp2p.Snapshot   `json:"local"`
	Remote           gitp2p.Facts      `json:"remote"`
	IgnoredMode      gitp2p.IgnoreMode `json:"ignored_mode"`
	EffectiveIgnored []string          `json:"effective_ignored"`
	LocalPath        string            `json:"local_path"`
	LocalWas         string            `json:"local_was,omitempty"`
	Target           infoTarget        `json:"target"`
	User             string            `json:"user,omitempty"`
	RemoteDerived    bool              `json:"remote_derived"`
	Mapping          *gitp2p.Owner     `json:"mapping,omitempty"`
	Conflicts        []conflictJSON    `json:"conflicts,omitempty"`
	Children         []childSync       `json:"children,omitempty"`
	State            gitp2p.State      `json:"state"`
	Ahead            int               `json:"ahead"`
	Behind           int               `json:"behind"`
	FilesEqual       bool              `json:"files_equal"`
	Bytes            int64             `json:"bytes"`
	Paths            int               `json:"paths"`
	Conflict         string            `json:"conflict,omitempty"`
	Timings          []gitp2p.Timing   `json:"timings,omitempty"`
}

func conflictReason(c *gitp2p.ConflictError) string {
	if c == nil {
		return ""
	}
	return c.Error()
}

// localLine is this machine's checkout in one line.
func localLine(parsed gitP2PArgs, res gitp2p.SyncResult) string {
	return fmt.Sprintf("local    %s  %s  dirty %d", shortSHA(res.Local.Head), localBranch(parsed.Local), res.Local.Dirty)
}

// remoteLine is the pod's checkout in one line. A path that is not a checkout
// yet has no commit to show: "dirty 0" would read like a real comparison
// against an empty repository.
func remoteLine(res gitp2p.SyncResult) string {
	if st := res.Remote.State; st != "" && st != gitp2p.StatePathRepo {
		return fmt.Sprintf("remote   (%s)", st)
	}
	return fmt.Sprintf("remote   %s  %s  dirty %d", shortHead(res.Remote), res.Remote.Branch, res.Remote.Dirty)
}

// initPlanLine says what the first sync into a missing path would do, in the
// terms the run itself uses: a worktree from the cached repository, then the
// changes this machine holds.
func initPlanLine(parsed gitP2PArgs, res gitp2p.SyncResult) string {
	what := "would create it as a worktree of the cached repository"
	if branch := localBranch(parsed.Local); branch != "" {
		what += " (branch " + branch + ")"
	}
	if res.Paths == 0 {
		return what + "; this checkout is clean, so nothing would follow"
	}
	return fmt.Sprintf("%s, then send %d file(s) (%s)", what, res.Paths, humanBytes(res.Bytes))
}

func historyLine(res gitp2p.SyncResult) string {
	switch res.State {
	case gitp2p.StateIdentical:
		return "identical"
	case gitp2p.StateAhead:
		return fmt.Sprintf("local ahead %d", res.Ahead)
	case gitp2p.StateBehind:
		return fmt.Sprintf("remote ahead %d", res.Behind)
	case gitp2p.StateDiverged:
		return fmt.Sprintf("diverged (local ahead %d, remote ahead %d)", res.Ahead, res.Behind)
	default:
		return string(res.State)
	}
}

func filesLine(res gitp2p.SyncResult, equal bool) string {
	if equal {
		if res.Local.Dirty > 0 {
			return fmt.Sprintf("identical (both dirty %d)", res.Local.Dirty)
		}
		return "identical"
	}
	if res.Paths > 0 {
		return fmt.Sprintf("differ: %d local change(s), %s", res.Paths, humanBytes(res.Bytes))
	}
	return fmt.Sprintf("differ: %s", humanBytes(res.Bytes))
}

// syncOnceOptions tunes one sync: quiet suppresses the progressive lines (a
// child checkout reports a single summary line instead), stage receives the
// sync's milestones so the caller can print as they happen.
type syncOnceOptions struct {
	quiet bool
	stage func(stage string, res gitp2p.SyncResult)
}

// syncOnce runs one checkout's sync (or dry run), so the caller can decide how
// to report it -- a child worth a summary line, the parent worth a full block.
func syncOnce(ep gitp2pEndpoint, parsed gitP2PArgs, o syncOnceOptions) (gitp2p.SyncResult, error) {
	maxBytes := int64(parsed.MaxMB) << 20
	if parsed.MaxMB <= 0 {
		maxBytes = 64 << 20
	}
	return gitp2p.Sync(context.Background(), gitp2p.SyncOptions{
		Local:       parsed.Local,
		Remote:      parsed.Remote,
		User:        parsed.User,
		Source:      portableSource(parsed.Local),
		OwnerID:     ownerID(),
		Host:        hostname(),
		Excludes:    excludesWithDefaults(parsed.Excludes),
		DryRun:      parsed.DryRun,
		Force:       parsed.Force,
		MaxBytes:    maxBytes,
		ScratchDir:  scratchCacheDir(parsed.Local, parsed.Remote),
		OnStage:     o.stage,
		Facts:       &httpFacts{ep: ep, user: parsed.User},
		Fetcher:     &endpointFetcher{ep: ep, quiet: o.quiet},
		Uploader:    &httpUploader{ep: ep, quiet: o.quiet},
		Claimer:     &httpClaimer{ep: ep, user: parsed.User},
		Initializer: &httpInitializer{ep: ep, user: parsed.User, quiet: o.quiet},
	})
}

// syncStagePrinter prints what is known about the two checkouts while the sync
// is still running, in the lines the command has always used.
type syncStagePrinter struct {
	parsed gitP2PArgs
	quiet  bool
}

func (p *syncStagePrinter) onStage(stage string, res gitp2p.SyncResult) {
	if p.quiet {
		return
	}
	switch stage {
	case "local":
		// The remote facts arrive before the local snapshot: say both, in the
		// order the summary has always used.
		fmt.Println(localLine(p.parsed, res))
		fmt.Println(remoteLine(res))
	case "init-plan":
		// A dry run against a path that is not a checkout yet: nothing to compare
		// with, so say what the first sync would set up.
		fmt.Println(localLine(p.parsed, res))
		fmt.Println(remoteLine(res))
		fmt.Printf("init     %s\n", initPlanLine(p.parsed, res))
	case "classified":
		filesEqual := res.Local.Tree != "" && res.Local.Tree == res.Remote.Tree
		fmt.Printf("history  %s\n", historyLine(res))
		fmt.Printf("files    %s\n", filesLine(res, filesEqual))
		fmt.Printf("ignored  %s\n", ignoredLine(res.Mode, res.EffectiveIgnored, res.LocalIgnored, res.Remote.Ignored))
		if line := skippedLine(res); line != "" {
			fmt.Println(line)
		}
		fmt.Printf("mapped   %s\n", mappedLine(res))
	case "fetching":
		// The remote has commits this machine lacks; the objects are on their way.
		fmt.Printf("fetch    %s\n", shortSHA(res.Remote.Head))
	case "sending":
		warnBranchMismatch(p.parsed.Local, res.Remote)
		verb := verbFor(p.parsed.Action)
		fmt.Printf("%-9s%s (%s)\n", verb.progress, verb.actionText(res.Action), humanBytes(res.Bytes))
	}
}

func runGitP2PSync(ep gitp2pEndpoint, parsed gitP2PArgs) error {
	pr := &syncStagePrinter{parsed: parsed, quiet: parsed.JSON}
	res, err := syncOnce(ep, parsed, syncOnceOptions{quiet: parsed.JSON, stage: pr.onStage})
	if err != nil {
		if me, ok := err.(*gitp2p.MappingError); ok {
			printMappingError(me, verbFor(parsed.Action))
			return &ExitError{Code: 2}
		}
		if conflict, ok := err.(*gitp2p.ConflictError); ok {
			// The server keeps its own work; the fix is a human decision, so
			// report it on stderr and use the documented exit code.
			fmt.Fprintf(os.Stderr, "Error: %s\n", conflict.Reason)
			for _, detail := range conflict.Detail {
				fmt.Fprintf(os.Stderr, "  %s\n", detail)
			}
			if parsed.Force {
				printConflicts(res.Conflicts)
				fmt.Fprintf(os.Stderr, "hint: nothing on the server was changed\n")
			} else {
				printConflictHint(conflict)
			}
			return &ExitError{Code: 2}
		}
		return err
	}

	children := syncChildren(ep, parsed)

	if parsed.JSON {
		out, mErr := json.MarshalIndent(syncJSON{
			Local:            res.Local,
			Remote:           res.Remote,
			IgnoredMode:      res.Mode,
			EffectiveIgnored: res.EffectiveIgnored,
			State:            res.State,
			Ahead:            res.Ahead,
			Behind:           res.Behind,
			Action:           verbFor(parsed.Action).actionText(res.Action),
			Bytes:            res.Bytes,
			Paths:            res.Paths,
			Noop:             res.Noop,
			DryRun:           parsed.DryRun,
			Timings:          timingsOrNil(res, parsed),
			LocalPath:        parsed.Local,
			LocalWas:         parsed.LocalWas,
			Target:           targetOf(parsed),
			User:             parsed.User,
			Conflicts:        conflictsJSON(res.Conflicts),
			RemoteDerived:    parsed.RemoteDerived,
			Mapping:          mappingOf(res),
			Children:         children,
		}, "", "  ")
		if mErr != nil {
			return mErr
		}
		fmt.Println(string(out))
		return childrenExit(children)
	}

	// The stage printer and the streaming upload above have already printed
	// everything that was known while the sync ran; what is left is the verdict.
	if res.Noop {
		printStateLine(verbFor(parsed.Action), verbFor(parsed.Action).noop, children)
		printTimings(res, parsed)
		printChildren(children, parsed)
		return childrenExit(children)
	}
	if parsed.DryRun {
		if res.Action == "init" {
			// The plan was printed while the run was in progress; nothing was
			// created, so there is no payload to report.
			printStateLine(verbFor(parsed.Action), "would create", children)
			printTimings(res, parsed)
			printChildren(children, parsed)
			return childrenExit(children)
		}
		if len(res.Discards) > 0 {
			fmt.Printf("discard  %d server path(s): %s\n", len(res.Discards), summarise(conflictPaths(res.Discards), 5))
		}
		fmt.Printf("dry-run  would send %s (%s)\n", verbFor(parsed.Action).actionText(res.Action), humanBytes(res.Bytes))
		printTimings(res, parsed)
		printChildren(children, parsed)
		return childrenExit(children)
	}
	printStateLine(verbFor(parsed.Action), verbFor(parsed.Action).done, children)
	printTimings(res, parsed)
	printChildren(children, parsed)
	return childrenExit(children)
}

// statusChildren reports the state of each nested checkout (read-only: the same
// dry run status itself uses), so a parent that is in sync does not hide a child
// that is behind.
func statusChildren(ep gitp2pEndpoint, parsed gitP2PArgs) []childSync {
	kids := syncChildren(ep, parsed)
	for i := range kids {
		// A dry run has no verdict word: say what it would do instead.
		if childChanged(kids[i].State) {
			kids[i].State = "differs"
		}
	}
	return kids
}

// printStateLine reports the main checkout's verdict. When a child failed, the
// line says both things at once: the checkout itself came out clean and the
// command still exits non-zero.
func printStateLine(verb g2pVerb, main string, children []childSync) {
	failed := 0
	for _, c := range children {
		if !childChanged(c.State) && !childNoop(c.State) && c.State != "differs" && c.State != "would create" {
			failed++
		}
	}
	if failed == 0 {
		fmt.Printf("state    %s\n", main)
		return
	}
	fmt.Printf("state    main repo %s · %d of %d children failed (exit 1)\n", main, failed, len(children))
}

// childrenSummary is the one-line roll-up of the nested checkouts.
func childrenSummary(kids []childSync) string {
	var inSync, differs, failed int
	for _, k := range kids {
		switch {
		case childNoop(k.State):
			inSync++
		case k.State == "differs", k.State == "would create":
			differs++
		default:
			failed++
		}
	}
	return fmt.Sprintf("%d checkout(s): %d in sync, %d differ, %d failed", len(kids), inSync, differs, failed)
}

// printChildren reports the nested checkouts: one line each, or the full report
// with --verbose, plus a total.
func printChildren(children []childSync, parsed gitP2PArgs) {
	if len(children) == 0 {
		return
	}
	fmt.Printf("children %d checkout(s) (parallel %d)\n", len(children), effectiveParallel(parsed, len(children)))
	for _, c := range children {
		if parsed.Timings && c.Ms > 0 {
			fmt.Printf("  %-28s %-11s %s  (%s)\n", c.Rel, c.State, c.Detail, timingSpan(c.Ms))
			continue
		}
		fmt.Printf("  %-28s %-11s %s\n", c.Rel, c.State, c.Detail)
		for _, blocked := range c.Conflicts {
			fmt.Printf("  %-28s             ← %s (%s)\n", "", blocked.Path, blocked.Kind)
		}
		if parsed.Verbose && c.Out != "" {
			for _, line := range strings.Split(strings.TrimRight(c.Out, "\n"), "\n") {
				fmt.Printf("    %s\n", line)
			}
		}
		if c.State == "conflict" || c.State == "error" {
			fmt.Fprintf(os.Stderr, "Error: %s: %s\n", c.Rel, c.Detail)
		}
	}
	verb := verbFor(parsed.Action)
	synced, inSync, wouldCreate, failed := 0, 0, 0, 0
	for _, c := range children {
		switch {
		case childChanged(c.State):
			synced++
		case childNoop(c.State):
			inSync++
		case c.State == "would create":
			wouldCreate++
		default:
			failed++
		}
	}
	summary := fmt.Sprintf("%d %s, %d %s", synced, verb.stateDone, inSync, verb.noop)
	if wouldCreate > 0 {
		summary += fmt.Sprintf(", %d would create", wouldCreate)
	}
	summary += fmt.Sprintf(", %d failed (of %d)", failed, len(children))
	fmt.Printf("state    %s\n", summary)
}

func effectiveParallel(parsed gitP2PArgs, n int) int {
	if parsed.Parallel > 0 {
		return parsed.Parallel
	}
	if n < defaultChildParallel {
		return n
	}
	return defaultChildParallel
}

// childrenExit aggregates the children's exit codes: an error outranks a
// conflict, and a conflict outranks success.
func childrenExit(children []childSync) error {
	code := 0
	for _, c := range children {
		if c.Code == 1 {
			code = 1
			break
		}
		if c.Code > code {
			code = c.Code
		}
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

// childSync is one nested checkout's outcome.
type childSync struct {
	Rel    string `json:"local_rel"`
	Local  string `json:"local"`
	Remote string `json:"remote,omitempty"`
	State  string `json:"state"`            // synced | in sync | conflict | error
	Detail string `json:"detail,omitempty"` // action and size, or why it failed
	Code   int    `json:"code"`
	Ms     int64  `json:"ms,omitempty"`
	// Conflicts names the paths that blocked this child, with the child in front
	// of each, so a reader does not have to guess which checkout a path is in.
	Conflicts []conflictJSON `json:"conflicts,omitempty"`
	Out       string         `json:"-"` // the full report, for --verbose
	ErrOut    string         `json:"-"`
}

// syncChildren syncs every nested checkout this one contains (up to the scan
// depth), in parallel. A failure stays with its own checkout: the parent and the
// other children are unaffected, and the caller sees which one failed.
func syncChildren(ep gitp2pEndpoint, parsed gitP2PArgs) []childSync {
	if parsed.NoChildren {
		return nil
	}
	rels := gitp2p.UntrackedNestedCheckouts(parsed.Local, gitp2p.NestScanDepth)
	if len(rels) == 0 {
		return nil
	}
	parallel := parsed.Parallel
	if parallel <= 0 {
		parallel = defaultChildParallel
	}
	if parallel > len(rels) {
		parallel = len(rels)
	}

	out := make([]childSync, len(rels))
	probe := &httpFacts{ep: ep, user: parsed.User}
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, rel := range rels {
		rel = strings.TrimSuffix(rel, "/")
		child := parsed
		child.NoChildren = true // one scan from the parent covers the whole tree
		child.DryRun = parsed.DryRun || parsed.Action == "status"
		child.Local = filepath.Join(parsed.Local, filepath.FromSlash(rel))
		child.Remote = ""
		child.RemoteDerived = false
		child.RemoteExplicit = false
		if parsed.RemoteExplicit {
			// An explicit target for the parent keeps the nesting: children land
			// under it at their own relative place.
			child.Remote = path.Join(parsed.Remote, rel)
			child.RemoteExplicit = true
		} else if err := resolveRemotePathWith(context.Background(), probe, &child); err != nil {
			out[i] = childSync{Rel: rel, Local: child.Local, State: "error", Detail: err.Error(), Code: 1}
			continue
		}

		wg.Add(1)
		go func(i int, rel string, child gitP2PArgs) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			var outBuf, errBuf bytes.Buffer
			res, err := syncOnce(ep, child, syncOnceOptions{quiet: true})
			item := childSync{Rel: rel, Local: child.Local, Remote: child.Remote}
			verb := verbFor(child.Action)
			switch {
			case err == nil && res.Noop:
				item.State, item.Detail = verb.stateNoop, verb.noop
			case err == nil && res.Action == "init":
				item.State, item.Detail = "would create", initPlanDetail(res)
				printChildReport(&outBuf, res, child)
			case err == nil:
				item.State = verb.stateDone
				item.Detail = fmt.Sprintf("%s (%s)", verb.actionText(res.Action), humanBytes(res.Bytes))
				printChildReport(&outBuf, res, child)
			case isConflictErr(err):
				item.State, item.Code = "conflict", 2
				item.Detail, item.ErrOut = firstLineOf(err.Error()), err.Error()
				for _, c := range conflictsJSON(res.Conflicts) {
					c.Child = rel
					item.Conflicts = append(item.Conflicts, c)
				}
			case isMappingErr(err):
				item.State, item.Code = "conflict", 2
				item.Detail, item.ErrOut = "remote worktree belongs to another checkout", err.Error()
			default:
				item.State, item.Code, item.Code = "error", 1, 1
				item.Detail, item.ErrOut = firstLineOf(err.Error()), err.Error()
			}
			if len(res.Timings) > 0 {
				item.Ms = res.Timings[len(res.Timings)-1].Ms
			}
			item.Out, item.ErrOut = outBuf.String(), strings.TrimSpace(errBuf.String()+"\n"+item.ErrOut)
			out[i] = item
		}(i, rel, child)
	}
	wg.Wait()
	return out
}

const defaultChildParallel = 4

func isConflictErr(err error) bool {
	_, ok := err.(*gitp2p.ConflictError)
	return ok
}

func isMappingErr(err error) bool {
	_, ok := err.(*gitp2p.MappingError)
	return ok
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// printChildReport renders one child's full report into w (used by --verbose).
func printChildReport(w io.Writer, res gitp2p.SyncResult, parsed gitP2PArgs) {
	filesEqual := res.Local.Tree != "" && res.Local.Tree == res.Remote.Tree
	fmt.Fprintf(w, "local    %s  %s  dirty %d\n", shortSHA(res.Local.Head), localBranch(parsed.Local), res.Local.Dirty)
	fmt.Fprintf(w, "remote   %s  %s  dirty %d\n", shortHead(res.Remote), res.Remote.Branch, res.Remote.Dirty)
	fmt.Fprintf(w, "history  %s\n", historyLine(res))
	fmt.Fprintf(w, "files    %s\n", filesLine(res, filesEqual))
	if res.Init != nil {
		printInit(w, res.Init)
	}
	fmt.Fprintf(w, "state    %s\n", syncStateWord(res, parsed))
}

// initPlanDetail is the child-sized version of initPlanLine: one line.
func initPlanDetail(res gitp2p.SyncResult) string {
	if res.Paths == 0 {
		return "worktree only"
	}
	return fmt.Sprintf("worktree + %d file(s) (%s)", res.Paths, humanBytes(res.Bytes))
}

// syncStateWord is the one word a child reports, in the run's own wording.
func syncStateWord(res gitp2p.SyncResult, parsed gitP2PArgs) string {
	return verbFor(parsed.Action).stateWord(res, parsed.DryRun)
}

// mappedLine describes who owns the remote worktree.
// skippedLine names the executable binaries left out of the snapshot. They are
// built on each machine, so nothing about them travels — saying so keeps the
// missing `dirty` count from looking like a bug.
func skippedLine(res gitp2p.SyncResult) string {
	seen := map[string]struct{}{}
	var skipped []string
	for _, list := range [][]string{res.Local.SkippedExecutables, res.Remote.SkippedExecutables} {
		for _, p := range list {
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			skipped = append(skipped, p)
		}
	}
	if len(skipped) == 0 {
		return ""
	}
	return fmt.Sprintf("skipped  %d executable file(s): %s", len(skipped), summarise(skipped, 5))
}

// timingsLine renders the stage timings of a run on one line.
func timingsLine(res gitp2p.SyncResult) string {
	if len(res.Timings) == 0 {
		return ""
	}
	parts := make([]string, 0, len(res.Timings))
	for _, t := range res.Timings {
		parts = append(parts, fmt.Sprintf("%s %s", t.Stage, timingSpan(t.Ms)))
	}
	return "timings  " + strings.Join(parts, "  ")
}

// timingSpan prints a duration the way a person reads it: seconds with one
// decimal from a second up, milliseconds below.
func timingSpan(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}

// timingsOrNil is the stage breakdown for the JSON output: only there when
// --timings asked for it, so --json stays byte-identical without the flag.
func timingsOrNil(res gitp2p.SyncResult, parsed gitP2PArgs) []gitp2p.Timing {
	if !parsed.Timings {
		return nil
	}
	return res.Timings
}

// printTimings prints the stage breakdown when --timings asked for it.
func printTimings(res gitp2p.SyncResult, parsed gitP2PArgs) {
	if !parsed.Timings {
		return
	}
	if line := timingsLine(res); line != "" {
		fmt.Println(line)
	}
}

func mappedLine(res gitp2p.SyncResult) string {
	owner := res.Remote.Mapping
	if owner == nil {
		if res.Owner.Source != "" {
			return "recorded this checkout (" + res.Owner.Source + ")"
		}
		return "unclaimed"
	}
	if owner.Matches(res.Owner.Source, res.Owner.OwnerID, res.Owner.Host) {
		return "this checkout"
	}
	return "other checkout: " + owner.String()
}

// printConflictHint says what the way out is, by the kind of conflict: a missing
// path is a first sync (it creates, nothing is overwritten), while remote edits
// are someone's work and replacing them is a choice.
func printConflictHint(conflict *gitp2p.ConflictError) {
	switch conflict.Kind {
	case "remote-missing":
		fmt.Fprintf(os.Stderr, "hint: the first sync creates the path as a worktree of the cached repository; nothing is overwritten\n")
		fmt.Fprintf(os.Stderr, "hint: re-run: %s\n", rerunCommand("--force-match-local"))
	case "remote-not-checkout":
		fmt.Fprintf(os.Stderr, "hint: nothing on the server was changed\n")
	case "remote-edits":
		fmt.Fprintf(os.Stderr, "hint: replacing discards those edits; the server keeps a backup branch\n")
		fmt.Fprintf(os.Stderr, "hint: re-run: %s\n", rerunCommand("--force-match-local"))
	default:
		fmt.Fprintf(os.Stderr, "hint: nothing on the server was changed\n")
	}
}

// rerunCommand rebuilds this invocation with one flag appended, so the hint is
// something a person can paste back: the same binary, the same options, the one
// flag that resolves the conflict.
func rerunCommand(flag string) string {
	parts := append([]string{filepath.Base(os.Args[0])}, os.Args[1:]...)
	return strings.TrimSpace(strings.Join(parts, " ") + " " + flag)
}

// printMappingError renders a claim conflict: who holds the remote worktree, who
// is asking, and the two ways out.
func printMappingError(err *gitp2p.MappingError, verb g2pVerb) {
	fmt.Fprintf(os.Stderr, "Error: remote worktree is mapped to another checkout\n")
	for _, line := range err.Detail() {
		fmt.Fprintf(os.Stderr, "  %s\n", line)
	}
	fmt.Fprintf(os.Stderr, "hint: %s, or free this one by deleting its record\n", verb.mapping)
	if err.GitDir != "" {
		fmt.Fprintf(os.Stderr, "      %s/gitp2p.json on the server\n", err.GitDir)
	} else {
		fmt.Fprintf(os.Stderr, "      <the worktree's git dir>/gitp2p.json on the server\n")
	}
}

// printInit reports what a first sync had to set up.
func printInit(w io.Writer, init *gitp2p.InitReport) {
	printInitCache(w, init.Cache)
	switch {
	case init.CloneBytes > 0:
		fmt.Fprintf(w, "clone    %s into the cache\n", humanBytes(init.CloneBytes))
	case init.Cache.HasCommit:
		fmt.Fprintf(w, "clone    0 B (commit already in the cache)\n")
	}
	printInitWorktree(w, init.Worktree)
}

// printInitCache reports the cache repository the first sync picked: what the
// lookup answered, printed as soon as that answer arrives.
func printInitCache(w io.Writer, cache gitp2p.CacheInfo) {
	switch {
	case cache.Created:
		fmt.Fprintf(w, "cache    %s  (created, origin %s)\n", cache.Cache, cache.Origin)
	case cache.Reused:
		fmt.Fprintf(w, "cache    %s  (reused, origin %s)\n", cache.Cache, cache.Origin)
	default:
		fmt.Fprintf(w, "cache    %s\n", cache.Cache)
	}
}

// printInitWorktree reports the worktree created for the target, from the step
// frame the server streams when the worktree exists.
func printInitWorktree(w io.Writer, wt gitp2p.InitResult) {
	branch := wt.Branch
	if wt.Detached {
		branch = "detached"
	}
	if wt.Created {
		fmt.Fprintf(w, "worktree %s  (branch %s)\n", wt.Path, branch)
	} else {
		fmt.Fprintf(w, "worktree %s  (already a checkout)\n", wt.Path)
	}
	if wt.Warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", wt.Warning)
	}
}

// printConflicts names the paths a sync would overwrite, with the reason, so the
// decision to force can be made from the output alone.
func printConflicts(conflicts []gitp2p.Conflict) {
	if len(conflicts) == 0 {
		return
	}
	const limit = 10
	for i, c := range conflicts {
		if i == limit {
			fmt.Fprintf(os.Stderr, "  +%d more path(s)\n", len(conflicts)-limit)
			break
		}
		if c.Reason == "both-edited" {
			fmt.Fprintf(os.Stderr, "  %s  both sides edited (local %s, server %s)\n",
				c.Path, shortBlob(c.Local), shortBlob(c.Remote))
			continue
		}
		fmt.Fprintf(os.Stderr, "  %s  %s\n", c.Path, c.Reason)
	}
}

func conflictPaths(conflicts []gitp2p.Conflict) []string {
	paths := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		paths = append(paths, c.Path)
	}
	return paths
}

func shortBlob(blob string) string {
	if blob == "" {
		return "absent"
	}
	return shortSHA(blob)
}

// ignoredLine summarises which ignore rules took part, so a surprising
// "this file was not transferred" can be answered from the output alone.
func ignoredLine(mode gitp2p.IgnoreMode, effective, local, remote []string) string {
	return fmt.Sprintf("%s: %d excluded (local %d, remote %d)", mode, len(effective), len(local), len(remote))
}

// warnBranchMismatch reports that the server's branch pointer is being moved to
// a commit that its own upstream may not contain: a later `git pull` there would
// have to merge.
func warnBranchMismatch(localDir string, remote gitp2p.Facts) {
	local := localBranch(localDir)
	remoteBranch := strings.TrimSpace(remote.Branch)
	if local == "" || remoteBranch == "" || remoteBranch == "HEAD" || local == remoteBranch {
		return
	}
	fmt.Fprintf(os.Stderr, "warning: server is on branch %q but this machine is on %q; the server's %s will point at this commit\n",
		remoteBranch, local, remoteBranch)
}

// summarise prints at most max items, then a count of the rest.
func summarise(items []string, max int) string {
	if len(items) <= max {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:max], ", ") + fmt.Sprintf(", +%d more", len(items)-max)
}

// backupRecoveryLines renders the recovery commands for a backup.
func backupRecoveryLines(b *gitp2p.Backup) []string {
	return b.RecoveryLines()
}

// syncJSON is the machine-readable sync report.
// infoTarget is where a run goes, for machine readers: the path and how it was
// chosen (derived from the local path, or an explicit --remote).
type infoTarget struct {
	Path   string `json:"path"`
	Source string `json:"source"`
	// Tunnel names the peer that serves the remote side; absent for a direct
	// server run.
	Tunnel string `json:"tunnel,omitempty"`
}

// targetOf reports the target and its source.
func targetOf(parsed gitP2PArgs) infoTarget {
	if parsed.RemoteDerived {
		return infoTarget{Path: parsed.Remote, Source: "derived", Tunnel: parsed.Tunnel}
	}
	return infoTarget{Path: parsed.Remote, Source: "explicit", Tunnel: parsed.Tunnel}
}

// conflictJSON is one blocked path, named with the checkout it lives in.
type conflictJSON struct {
	Child string `json:"child,omitempty"`
	Path  string `json:"path"`
	Kind  string `json:"kind,omitempty"`
}

// conflictsJSON lists the main checkout's blocked paths, with their kinds.
func conflictsJSON(conflicts []gitp2p.Conflict) []conflictJSON {
	if len(conflicts) == 0 {
		return nil
	}
	out := make([]conflictJSON, 0, len(conflicts))
	for _, c := range conflicts {
		kind := c.Kind
		if kind == "" {
			kind = c.Reason
		}
		out = append(out, conflictJSON{Path: c.Path, Kind: kind})
	}
	return out
}

type syncJSON struct {
	Local            gitp2p.Snapshot   `json:"local"`
	Remote           gitp2p.Facts      `json:"remote"`
	IgnoredMode      gitp2p.IgnoreMode `json:"ignored_mode"`
	EffectiveIgnored []string          `json:"effective_ignored"`
	LocalPath        string            `json:"local_path"`
	LocalWas         string            `json:"local_was,omitempty"`
	Target           infoTarget        `json:"target"`
	User             string            `json:"user,omitempty"`
	RemoteDerived    bool              `json:"remote_derived"`
	Mapping          *gitp2p.Owner     `json:"mapping,omitempty"`
	Conflicts        []conflictJSON    `json:"conflicts,omitempty"`
	Children         []childSync       `json:"children,omitempty"`
	State            gitp2p.State      `json:"state"`
	Ahead            int               `json:"ahead"`
	Behind           int               `json:"behind"`
	Action           string            `json:"action"`
	Bytes            int64             `json:"bytes"`
	Paths            int               `json:"paths"`
	Noop             bool              `json:"noop"`
	DryRun           bool              `json:"dry_run"`
	Timings          []gitp2p.Timing   `json:"timings,omitempty"`
}

// httpFacts asks the server's /facts endpoint for the remote checkout's state.
// The request carries this machine's ignore set so the server can merge both
// sides' rules and answer the effective set both of them must use.
type httpFacts struct {
	ep   gitp2pEndpoint
	user string
}

func (p *httpFacts) Facts(ctx context.Context, remotePath string, req gitp2p.FactsRequest) (gitp2p.Facts, error) {
	var out gitp2p.Facts
	if req.User == "" {
		req.User = p.user
	}
	body, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	path := "/api/gitp2p/" + gitp2p.EncodeRepo(remotePath) + "/facts"
	resp, err := p.ep.Do(ctx, http.MethodPost, path, "application/json", bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return out, err
	}
	if resp.Status != http.StatusOK {
		msg := strings.TrimSpace(string(resp.Body))
		if resp.Status == http.StatusNotFound {
			msg = "server is older than this client (missing /api/gitp2p/{repo}/facts); upgrade ai-critic on the remote"
		}
		return out, fmt.Errorf("facts failed (%d): %s", resp.Status, msg)
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return out, fmt.Errorf("facts response: %w", err)
	}
	return out, nil
}

// httpFetcher fetches one commit through the server's git endpoint.
type httpFetcher struct {
	cli   *client.Client
	quiet bool
}

// fetchArgs is the argv of one fetch from the server. A big repository takes
// minutes over the wire, so unless the run is quiet git is asked to report its
// progress and the default --quiet is left out.
func (f *httpFetcher) fetchArgs(remote, sha, dstDir string) []string {
	args := []string{"-C", dstDir,
		// A stalled connection must fail instead of hanging the command.
		"-c", "http.lowSpeedLimit=1000",
		"-c", "http.lowSpeedTime=60",
	}
	if f.cli.Token != "" {
		args = append(args, "-c", "http.extraHeader=Authorization: Bearer "+f.cli.Token)
	}
	args = append(args, "fetch")
	if f.quiet {
		args = append(args, "--quiet")
	} else {
		args = append(args, "--progress")
	}
	return append(args, remote, sha)
}

func (f *httpFetcher) Fetch(ctx context.Context, remotePath, sha, dstDir string) error {
	remote := fmt.Sprintf("%s/api/gitp2p/%s",
		strings.TrimRight(f.cli.Server, "/"), gitp2p.EncodeRepo(remotePath))
	return runGitFetch(ctx, f.fetchArgs(remote, sha, dstDir), f.quiet)
}

// runGitFetch runs one git fetch and, unless quiet, prints git's progress lines
// as they arrive. The fetch runs against a URL (the server's git endpoint) or a
// bundle file (a tunnel peer's bundle), so the args carry which.
func runGitFetch(ctx context.Context, args []string, quiet bool) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	if quiet {
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("git fetch: %v\n%s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// git reports progress on stderr, rewriting one line with carriage returns;
	// print it throttled, and keep the tail for the error message.
	tail := newTailBuffer(fetchErrorTailBytes)
	printed := printFetchProgress(stderr, os.Stdout, tail, fetchProgressInterval)
	waitErr := cmd.Wait()
	if waitErr != nil {
		if msg := strings.TrimSpace(tail.String()); msg != "" {
			return fmt.Errorf("git fetch: %v\n%s", waitErr, msg)
		}
		return fmt.Errorf("git fetch: %w", waitErr)
	}
	_ = printed
	return nil
}

const (
	fetchProgressInterval = 500 * time.Millisecond
	fetchErrorTailBytes   = 4 << 10
)

// printFetchProgress prints the progress updates git writes while fetching (they
// are separated by carriage returns, not newlines), at most one every interval —
// except lines about the remote's own work and the final 100%, which always show.
// It answers how many lines were printed.
func printFetchProgress(r io.Reader, w io.Writer, tail io.Writer, interval time.Duration) int {
	reader := bufio.NewReader(r)
	printed := 0
	last := time.Time{}
	for {
		line, err := readCRLine(reader)
		if line != "" {
			if tail != nil {
				_, _ = io.WriteString(tail, line+"\n")
			}
			line = strings.TrimRight(line, " \t")
			now := time.Now()
			// The lines that mark a phase are worth seeing even mid-interval; the
			// percentages in between are throttled like any other update.
			important := strings.Contains(line, "100%") ||
				strings.Contains(line, "done.") ||
				strings.Contains(line, "Resolving deltas")
			if important || last.IsZero() || now.Sub(last) >= interval {
				fmt.Fprintf(w, "%-9s%s\n", "fetch", line)
				last, printed = now, printed+1
			}
		}
		if err != nil {
			return printed
		}
	}
}

// readCRLine reads one line terminated by either \r or \n (git's progress uses
// carriage returns to overwrite the same line).
func readCRLine(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		c, err := r.ReadByte()
		if err != nil {
			return b.String(), err
		}
		if c == '\r' || c == '\n' {
			return b.String(), nil
		}
		b.WriteByte(c)
	}
}

// tailBuffer keeps the last N bytes written to it.
type tailBuffer struct {
	buf []byte
	max int
}

func newTailBuffer(max int) *tailBuffer { return &tailBuffer{max: max} }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }

// mappingFile is where "this local checkout lives there" is remembered, so a
// later run needs neither --remote nor --user.
// excludesWithDefaults makes --exclude additive: the built-in build-output
// exclusions always apply, and each --exclude entry is added to them. Passing a
// list alone would drop .build/, artifacts/ and friends the moment one path is
// named on the command line.
func excludesWithDefaults(user []string) []string {
	out := append([]string{}, gitp2p.DefaultExcludes()...)
	seen := map[string]struct{}{}
	for _, e := range out {
		seen[e] = struct{}{}
	}
	for _, e := range user {
		if e == "" {
			continue
		}
		if _, ok := seen[e]; ok {
			continue
		}
		seen[e] = struct{}{}
		out = append(out, e)
	}
	return out
}

// devnetHomeDir is devnet's per-machine directory: $DEVNET_HOME, else
// ~/.devnet. gitp2p reads it once, to migrate the owner id and cache entries a
// machine recorded before its store moved into ~/.ai-critic.
func devnetHomeDir() string {
	if home := strings.TrimSpace(os.Getenv(legacyDevnetHomeEnv)); home != "" {
		return home
	}
	userHome, err := testhooks.UserHomeDir()
	if err != nil || strings.TrimSpace(userHome) == "" {
		return ""
	}
	return filepath.Join(userHome, ".devnet")
}

// scratchCacheDir is where the local/remote pair keeps the repository that
// receives objects this machine does not have. Keeping it between runs means a
// repeated sync only transfers what is new instead of the whole history.
func scratchCacheDir(local, remote string) string {
	opts := gitp2pOptionsOf()
	base := gitp2pScratchBase(opts)
	if base == "" {
		return ""
	}
	sum := sha1.Sum([]byte(local + "\x00" + remote))
	key := fmt.Sprintf("%x", sum[:8])
	migrateScratchEntry(opts, base, key)
	return filepath.Join(base, key)
}

func resolveLocalPath(parsed *gitP2PArgs) error {
	given := parsed.Local
	if given == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		given = wd
	}
	abs, err := filepath.Abs(given)
	if err != nil {
		return err
	}
	top, err := gitp2p.Toplevel(abs)
	if err != nil {
		return fmt.Errorf("gitp2p: --local %s: %w", given, err)
	}
	parsed.Local = top
	parsed.LocalWas = given
	if !samePath(top, abs) {
		fmt.Fprintf(os.Stderr, "notice: --local resolved to the git toplevel: %s (cwd was %s)\n", top, abs)
	}
	return nil
}

// samePath compares two paths after resolving symlinks, so /private/var and /var
// are not reported as different directories.
func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

// resolveRemotePath fills in --remote when it was omitted. The remote side is
// this checkout's own path: "~" stands for the target user's home, so a local
// $HOME/Projects/x becomes <user home>/Projects/x. Two checkouts therefore get
// two remote directories instead of sharing one.
//
// There is no memory of a previous --remote: the derivation is deterministic, so
// the same checkout always lands on the same path. What keeps two checkouts off
// one path is the ownership record on the server (see MappingError), not a local
// note.
func resolveRemotePath(parsed *gitP2PArgs) error {
	return resolveRemotePathWith(context.Background(), nil, parsed)
}

// resolveRemotePathWith derives the target without a client, so the rules stay
// testable.
func resolveRemotePathWith(_ context.Context, _ gitp2p.FactsProvider, parsed *gitP2PArgs) error {
	if parsed.Remote == "" {
		parsed.Remote = pathfmt.TildeHome(parsed.Local)
		parsed.RemoteDerived = true
	}
	parsed.RemoteExplicit = !parsed.RemoteDerived
	return nil
}

// hostname identifies this machine in the worktree's ownership record, so the
// same path on another machine is recognised as another checkout.
func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// readOwnerIDConfig reads the owner_id from an old per-machine config (devnet's
// home is the default). A missing file is not an error: the caller falls back
// to the next source.
func readOwnerIDConfig(home string) (string, error) {
	if home == "" {
		return "", nil
	}
	path := filepath.Join(home, "config.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	var cfg struct {
		OwnerID string `json:"owner_id"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return strings.TrimSpace(cfg.OwnerID), nil
}

// ownerID is the identity recorded as the owner of a remote worktree; see
// gitp2pOwnerID for the resolution order.
func ownerID() string {
	return gitp2pOwnerID(gitp2pOptionsOf())
}

// portableSource is the checkout path recorded as the owner: home-relative so
// the host (/Users/...) and pod (/root/...) spell the shared checkout the same.
func portableSource(local string) string {
	return pathfmt.FoldHome(local)
}

// mappingOf is the owner to report: what the remote had, or what this sync
// claimed when the remote was free.
func mappingOf(res gitp2p.SyncResult) *gitp2p.Owner {
	if res.Remote.Mapping != nil {
		return res.Remote.Mapping
	}
	if res.Owner.Source != "" {
		return &res.Owner
	}
	return nil
}

// httpClaimer records this checkout as the owner of the worktree. A sync that
// changes nothing still claims the target, which is how the next agent learns it
// is taken.
type httpClaimer struct {
	ep   gitp2pEndpoint
	user string
}

func (c *httpClaimer) Claim(ctx context.Context, repo string, owner gitp2p.Owner) error {
	body, err := json.Marshal(struct {
		gitp2p.Owner
		User string `json:"user,omitempty"`
	}{Owner: owner, User: c.user})
	if err != nil {
		return err
	}
	resp, err := c.ep.Do(ctx, http.MethodPost, "/api/gitp2p/"+gitp2p.EncodeRepo(repo)+"/claim", "application/json", bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	raw := resp.Body
	if resp.Status == http.StatusConflict {
		// The server answers with the owner details; surface them as a claim
		// conflict so the verb prints the same hint as the local check.
		var out struct {
			Remote string        `json:"remote"`
			Owner  *gitp2p.Owner `json:"owner"`
			This   gitp2p.Owner  `json:"this"`
			GitDir string        `json:"git_dir"`
		}
		if json.Unmarshal(raw, &out) == nil && out.Owner != nil {
			return &gitp2p.MappingError{Remote: out.Remote, Owner: out.Owner, This: out.This, GitDir: out.GitDir}
		}
		return fmt.Errorf("claim failed (409): %s", strings.TrimSpace(string(raw)))
	}
	if resp.Status != http.StatusOK {
		return fmt.Errorf("claim failed (%d): %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	return nil
}

// httpInitializer talks to the cache and init endpoints. It is only used when a
// forced sync targets a path that does not exist yet.
type httpInitializer struct {
	ep    gitp2pEndpoint
	user  string
	quiet bool
}

func (i *httpInitializer) postJSON(ctx context.Context, path string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := i.ep.Do(ctx, http.MethodPost, path, "application/json", bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return err
	}
	if resp.Status != http.StatusOK {
		return fmt.Errorf("%s failed (%d): %s", path, resp.Status, strings.TrimSpace(string(resp.Body)))
	}
	return json.Unmarshal(resp.Body, out)
}

func (i *httpInitializer) LookupCache(ctx context.Context, req gitp2p.CacheRequest) (gitp2p.CacheInfo, error) {
	var out gitp2p.CacheInfo
	if req.User == "" {
		req.User = i.user
	}
	err := i.postJSON(ctx, "/api/gitp2p/_cache/lookup", req, &out)
	if err == nil && !i.quiet {
		printInitCache(os.Stdout, out)
		if out.HasCommit {
			fmt.Println("clone    0 B (commit already in the cache)")
		}
	}
	return out, err
}

// uploadProgressReader prints how much of a request body has been sent, at most
// once every couple of seconds, so a long upload reads as progress instead of a
// hang.
type uploadProgressReader struct {
	r      io.Reader
	total  int64
	done   int64
	last   time.Time
	start  time.Time
	prefix string
}

func (p *uploadProgressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	// A zero-byte read is the end of the stream, not another progress tick: the
	// completion line is printed once, when the last byte goes out.
	if n == 0 || p.done == 0 || p.total <= 0 {
		return n, err
	}
	now := time.Now()
	if p.start.IsZero() {
		p.start = now
	}
	// Report on the first read, on completion, and every two seconds in between.
	last := p.done == p.total || p.last.IsZero() || now.Sub(p.last) >= 2*time.Second
	if last {
		p.last = now
		pct := int(p.done * 100 / p.total)
		rate := ""
		if elapsed := now.Sub(p.start).Seconds(); elapsed > 0.5 {
			rate = fmt.Sprintf(", %s/s", humanBytes(int64(float64(p.done)/elapsed)))
		}
		fmt.Printf("%s%s / %s  %d%%%s\n", p.prefix, humanBytes(p.done), humanBytes(p.total), pct, rate)
	}
	return n, err
}

func (i *httpInitializer) PushCache(ctx context.Context, cache string, bundle []byte, shallow []string) error {
	var out map[string]string
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	metaPart, err := mw.CreateFormField("meta")
	if err != nil {
		return err
	}
	if err := json.NewEncoder(metaPart).Encode(struct {
		Cache   string   `json:"cache"`
		Shallow []string `json:"shallow,omitempty"`
	}{Cache: cache, Shallow: shallow}); err != nil {
		return err
	}
	bundlePart, err := mw.CreateFormFile("bundle", "cache.bundle")
	if err != nil {
		return err
	}
	if _, err := bundlePart.Write(bundle); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	// A first cache fill carries the repository's whole history: hundreds of
	// megabytes over a slow link, which looks like a hang if nothing is printed.
	// The upload reports its bytes as they go (this is the request body, not the
	// server's stream, so the counter sits here).
	var reader io.Reader = &body
	if !i.quiet {
		reader = &uploadProgressReader{r: &body, total: int64(body.Len()), prefix: "upload   "}
	}
	resp, err := i.ep.Do(ctx, http.MethodPost, "/api/gitp2p/_cache/fetch", mw.FormDataContentType(), reader, int64(body.Len()))
	if err != nil {
		return err
	}
	raw := resp.Body
	if resp.Status != http.StatusOK {
		return fmt.Errorf("cache fetch failed (%d): %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if !i.quiet {
		fmt.Printf("clone    %s into the cache\n", humanBytes(int64(len(bundle))))
	}
	return nil
}

// InitWorktree reads the streaming init response: the worktree step prints the
// line as soon as the worktree exists, before the rest of the sync asks the
// checkout for its state.
func (i *httpInitializer) InitWorktree(ctx context.Context, req gitp2p.InitRequest) (gitp2p.InitResult, error) {
	var out gitp2p.InitResult
	// The target path travels in the URL, like every other per-checkout call.
	path := "/api/gitp2p/" + gitp2p.EncodeRepo(req.Target) + "/init/stream"
	payload, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	done, err := i.ep.ConsumeStream(ctx, http.MethodPost, path, "application/json", bytes.NewReader(payload), int64(len(payload)), func(ev client.StreamEvent, raw map[string]any) error {
		switch ev.Type {
		case "step":
			if !i.quiet && mapString(raw, "step") == "worktree" {
				printInitWorktree(os.Stdout, initResultFromFields(raw))
			}
		case "error":
			return fmt.Errorf("init: %s", ev.Message)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if err := decodeStreamResponse(done, &out); err != nil {
		return out, err
	}
	return out, nil
}

// decodeStreamResponse decodes the "response" field of a stream's done frame
// into out: the streaming endpoint carries the same document as the JSON one.
func decodeStreamResponse(done map[string]any, out any) error {
	raw, ok := done["response"]
	if !ok {
		return fmt.Errorf("stream ended without a result")
	}
	payload, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(payload, out)
}

// mapString reads a string field out of a stream frame.
func mapString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// mapBool reads a boolean field out of a stream frame.
func mapBool(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

// mapInt reads a number field out of a stream frame.
func mapInt(m map[string]any, key string) int {
	v, _ := m[key].(float64)
	return int(v)
}

// mapStrings reads a string list out of a stream frame.
func mapStrings(m map[string]any, key string) []string {
	list, _ := m[key].([]any)
	out := make([]string, 0, len(list))
	for _, it := range list {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func initResultFromFields(raw map[string]any) gitp2p.InitResult {
	return gitp2p.InitResult{
		Path:     mapString(raw, "path"),
		Branch:   mapString(raw, "branch"),
		Detached: mapBool(raw, "detached"),
		Created:  mapBool(raw, "created"),
		Warning:  mapString(raw, "warning"),
	}
}

// httpUploader posts the plan and the bundle as multipart/form-data: the meta
// part carries the landing instructions and the effective exclusion set, the
// bundle part carries the objects.
type httpUploader struct {
	ep    gitp2pEndpoint
	quiet bool
}

// UploadSync posts the plan and the bundle as multipart/form-data to the
// streaming sync endpoint and prints the steps of the apply as they arrive:
// the meta part carries the landing instructions and the effective exclusion
// set, the bundle part carries the objects.
func (u *httpUploader) UploadSync(ctx context.Context, req gitp2p.SyncRequest, bundle []byte) (gitp2p.SyncResponse, error) {
	var out gitp2p.SyncResponse

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	metaPart, err := mw.CreateFormField("meta")
	if err != nil {
		return out, err
	}
	if err := json.NewEncoder(metaPart).Encode(req); err != nil {
		return out, err
	}
	bundlePart, err := mw.CreateFormFile("bundle", "sync.bundle")
	if err != nil {
		return out, err
	}
	if _, err := bundlePart.Write(bundle); err != nil {
		return out, err
	}
	if err := mw.Close(); err != nil {
		return out, err
	}

	path := "/api/gitp2p/" + gitp2p.EncodeRepo(req.Repo) + "/sync/stream"
	done, err := u.ep.ConsumeStream(ctx, http.MethodPost, path, mw.FormDataContentType(), &body, int64(body.Len()), func(ev client.StreamEvent, raw map[string]any) error {
		switch ev.Type {
		case "step":
			if !u.quiet {
				printSyncStep(raw)
			}
		case "error":
			if mapBool(raw, "conflict") {
				return &gitp2p.ConflictError{Reason: ev.Message}
			}
			return fmt.Errorf("sync failed: %s", ev.Message)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if err := decodeStreamResponse(done, &out); err != nil {
		return out, fmt.Errorf("sync response: %w", err)
	}
	return out, nil
}

// printSyncStep renders one step of the streaming apply in the lines the
// command has always printed.
func printSyncStep(raw map[string]any) {
	switch mapString(raw, "step") {
	case "discard":
		commits := mapInt(raw, "commits")
		paths := mapStrings(raw, "paths")
		files := mapStrings(raw, "files")
		if commits > 0 {
			fmt.Printf("discard  %d server commit(s)\n", commits)
		}
		if len(paths) > 0 {
			fmt.Printf("discard  %d server-modified path(s): %s\n", len(paths), summarise(paths, 5))
		}
		if len(files) > 0 {
			fmt.Printf("discard  %d server-only file(s): %s\n", len(files), summarise(files, 5))
		}
	case "backup-branch":
		// Commits only: the branch is the whole backup, nothing was copied.
		fmt.Printf("backup   branch %s -> %s  (%d commit(s), %d ms)\n",
			mapString(raw, "branch"), shortSHA(mapString(raw, "head")),
			mapInt(raw, "commits"), mapInt(raw, "ms"))
		for _, line := range mapStrings(raw, "recovery") {
			fmt.Printf("         %s\n", line)
		}
	case "backup":
		fmt.Printf("backup   %s  (%d path(s), branch %s, %d ms)\n",
			mapString(raw, "path"), mapInt(raw, "paths"), mapString(raw, "branch"), mapInt(raw, "ms"))
		for _, line := range mapStrings(raw, "recovery") {
			fmt.Printf("         %s\n", line)
		}
	case "applied":
		fmt.Printf("remote   %s  dirty %d  (applied in %d ms)\n",
			shortSHA(mapString(raw, "head")), mapInt(raw, "paths"), mapInt(raw, "ms"))
	}
}

func short(f gitp2p.Facts) string { return shortSHA(f.Head) }

func shortSHA(sha string) string {
	if len(sha) > 9 {
		return sha[:9]
	}
	return sha
}

// localBranch names the checked-out branch; detached HEAD (as in a linked
// worktree) reports HEAD.
func localBranch(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func shortHead(f gitp2p.Facts) string { return short(f) }

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
