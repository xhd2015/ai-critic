package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
	"github.com/xhd2015/dot-pkgs/go-pkgs/pathfmt"
	lessflags "github.com/xhd2015/less-flags"
)

const gitp2pHelp = `Usage: remote-agent gitp2p [OPTIONS] <action>

Compare (and align) two checkouts of the same repository that live on different
machines, without any git credential.

Actions:
  status        compare history and working tree; reports what differs
  sync          make the server's checkout match this machine's

Options:
  --local DIR   checkout to sync (default: the git toplevel of the current
                directory; running from a subdirectory prints a notice)
  --remote PATH checkout on the server. Default: this checkout's own path with
                $HOME folded to "~", i.e. mirrored under --user's home — so two
                checkouts never share a remote directory. When that mirrored
                path is taken (nested checkouts mirror nested), the same path
                flattened into ~/gitp2p/<a+b+c> is used instead
  --user NAME   pod user to run as (default: root, which has no toolchain)
  --exclude PAT skip this path prefix (repeatable); defaults: .build/ artifacts/
                node_modules/ dist/
  --force-match-local
                (sync) overwrite the server checkout even when that discards
                work only it had; the server backs it up first. Also creates a
                missing (or empty) server path: the repository is cached under
                the server's repos dir (matched by remote.origin.url), a git
                worktree is added from that cache on the same branch, and this
                machine's uncommitted changes are copied in
  --dry-run     (sync) print the plan, change nothing
  --max-mb N    (sync) refuse payloads larger than N MiB (default 64)
  --json        machine-readable output (no ANSI)
  -h, --help

How it works: the local side is read with plain git; the server reports its
state as JSON over its own endpoint (/api/gitp2p), and the commits a comparison
or a sync needs travel the same way, so no port is opened and nothing dials back
to this machine. The server path is always a worktree: the first sync makes it
one from a cached clone, later syncs are incremental.

A sync never discards work that exists only on the server: it refuses unless the
server's working tree is untouched, or holds exactly what a previous sync put
there (refs/gitp2p/last-sync). --force-match-local overrides that refusal; the
server then first creates a backup branch gitp2p-backup-<ts> plus a worktree in
its temp directory holding the exact pre-sync content, and prints how to
inspect, diff and restore it.

Exit codes: status 0 identical, 2 different, 1 error.
             sync   0 synced or already in sync, 2 conflict, 1 error.

Examples:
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
		Int("--max-mb", &out.MaxMB).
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
	case "status", "sync":
		out.Action = rest[0]
	default:
		return out, fmt.Errorf("unknown gitp2p action %q (want status or sync)", rest[0])
	}
	return out, nil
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

// runGitP2P implements `remote-agent gitp2p`.
func runGitP2P(resolve func() (*client.Client, error), args []string) error {
	if wantsHelp(args) {
		fmt.Print(gitp2pHelp)
		return nil
	}
	parsed, err := parseGitP2PArgs(args)
	if err != nil {
		return err
	}
	if err := resolveLocalPath(&parsed); err != nil {
		return err
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	if err := resolveRemotePath(cli, &parsed); err != nil {
		return err
	}
	if parsed.Action == "sync" {
		return runGitP2PSync(cli, parsed)
	}
	return runGitP2PStatus(cli, parsed)
}

func runGitP2PStatus(cli *client.Client, parsed gitP2PArgs) error {
	// status needs the same comparison sync performs, so run it as a dry run:
	// one implementation, so the two verbs can never drift apart.
	res, err := gitp2p.Sync(context.Background(), gitp2p.SyncOptions{
		Local:       parsed.Local,
		Remote:      parsed.Remote,
		User:        parsed.User,
		Source:      parsed.Local,
		Host:        hostname(),
		Excludes:    parsed.Excludes,
		DryRun:      true,
		Facts:       &httpFacts{cli: cli, user: parsed.User},
		Fetcher:     &httpFetcher{cli: cli},
		Uploader:    &httpUploader{cli: cli},
		Initializer: &httpInitializer{cli: cli, user: parsed.User},
	})
	if me, isMapping := err.(*gitp2p.MappingError); isMapping {
		printMappingError(me)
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
			LocalPath:        parsed.Local,
			LocalWas:         parsed.LocalWas,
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
		fmt.Printf("mapped   %s\n", mappedLine(res))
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
	RemoteDerived    bool              `json:"remote_derived"`
	Mapping          *gitp2p.Owner     `json:"mapping,omitempty"`
	State            gitp2p.State      `json:"state"`
	Ahead            int               `json:"ahead"`
	Behind           int               `json:"behind"`
	FilesEqual       bool              `json:"files_equal"`
	Bytes            int64             `json:"bytes"`
	Paths            int               `json:"paths"`
	Conflict         string            `json:"conflict,omitempty"`
}

func conflictReason(c *gitp2p.ConflictError) string {
	if c == nil {
		return ""
	}
	return c.Error()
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

func runGitP2PSync(cli *client.Client, parsed gitP2PArgs) error {
	maxBytes := int64(parsed.MaxMB) << 20
	if parsed.MaxMB <= 0 {
		maxBytes = 64 << 20
	}
	res, err := gitp2p.Sync(context.Background(), gitp2p.SyncOptions{
		Local:       parsed.Local,
		Remote:      parsed.Remote,
		User:        parsed.User,
		Source:      parsed.Local,
		Host:        hostname(),
		Excludes:    parsed.Excludes,
		DryRun:      parsed.DryRun,
		Force:       parsed.Force,
		MaxBytes:    maxBytes,
		Facts:       &httpFacts{cli: cli, user: parsed.User},
		Fetcher:     &httpFetcher{cli: cli},
		Uploader:    &httpUploader{cli: cli},
		Claimer:     &httpClaimer{cli: cli, user: parsed.User},
		Initializer: &httpInitializer{cli: cli, user: parsed.User},
	})
	if err != nil {
		if me, ok := err.(*gitp2p.MappingError); ok {
			printMappingError(me)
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
				fmt.Fprintf(os.Stderr, "hint: nothing on the server was changed; re-run with --force-match-local to replace them (the server keeps a backup)\n")
			}
			return &ExitError{Code: 2}
		}
		return err
	}

	if parsed.JSON {
		out, mErr := json.MarshalIndent(syncJSON{
			Local:            res.Local,
			Remote:           res.Remote,
			IgnoredMode:      res.Mode,
			EffectiveIgnored: res.EffectiveIgnored,
			State:            res.State,
			Ahead:            res.Ahead,
			Behind:           res.Behind,
			Action:           res.Action,
			Bytes:            res.Bytes,
			Paths:            res.Paths,
			Noop:             res.Noop,
			DryRun:           parsed.DryRun,
			LocalPath:        parsed.Local,
			LocalWas:         parsed.LocalWas,
			RemoteDerived:    parsed.RemoteDerived,
			Mapping:          mappingOf(res),
		}, "", "  ")
		if mErr != nil {
			return mErr
		}
		fmt.Println(string(out))
		return nil
	}

	filesEqual := res.Local.Tree != "" && res.Local.Tree == res.Remote.Tree
	fmt.Printf("local    %s  %s  dirty %d\n", shortSHA(res.Local.Head), localBranch(parsed.Local), res.Local.Dirty)
	fmt.Printf("remote   %s  %s  dirty %d\n", shortHead(res.Remote), res.Remote.Branch, res.Remote.Dirty)
	fmt.Printf("history  %s\n", historyLine(res))
	fmt.Printf("files    %s\n", filesLine(res, filesEqual))
	fmt.Printf("ignored  %s\n", ignoredLine(res.Mode, res.EffectiveIgnored, res.LocalIgnored, res.Remote.Ignored))
	fmt.Printf("mapped   %s\n", mappedLine(res))

	// A first sync reports what it set up before anything else: it may well be a
	// noop afterwards (the cache already held the commit and nothing is dirty).
	if res.Init != nil {
		printInit(os.Stdout, res.Init)
	}
	if res.Noop {
		fmt.Printf("state    already in sync\n")
		return nil
	}
	if parsed.DryRun {
		if len(res.Discards) > 0 {
			fmt.Printf("discard  %d server path(s): %s\n", len(res.Discards), summarise(conflictPaths(res.Discards), 5))
		}
		fmt.Printf("dry-run  would send %s (%s)\n", res.Action, humanBytes(res.Bytes))
		return nil
	}
	warnBranchMismatch(parsed.Local, res.Remote)
	fmt.Printf("syncing  %s (%s)\n", res.Action, humanBytes(res.Bytes))
	if res.Applied != nil {
		if d := res.Applied.Discarded; d != nil {
			if d.Commits > 0 {
				fmt.Printf("discard  %d server commit(s)\n", d.Commits)
			}
			if len(d.Paths) > 0 {
				fmt.Printf("discard  %d server-modified path(s): %s\n", len(d.Paths), summarise(d.Paths, 5))
			}
			if len(d.Files) > 0 {
				fmt.Printf("discard  %d server-only file(s): %s\n", len(d.Files), summarise(d.Files, 5))
			}
		}
		if b := res.Applied.Backup; b != nil {
			fmt.Printf("backup   %s  (%d path(s), branch %s)\n", b.Path, b.Paths, b.Branch)
			for _, line := range backupRecoveryLines(b) {
				fmt.Printf("         %s\n", line)
			}
		}
		fmt.Printf("remote   %s  dirty %d  (applied in %d ms)\n",
			shortSHA(res.Applied.HeadAfter), res.Applied.Paths, res.Applied.Ms)
	}
	fmt.Printf("state    synced\n")
	return nil
}

// mappedLine describes who owns the remote worktree.
func mappedLine(res gitp2p.SyncResult) string {
	owner := res.Remote.Mapping
	if owner == nil {
		if res.Owner.Source != "" {
			return "recorded this checkout (" + res.Owner.Source + ")"
		}
		return "unclaimed"
	}
	if owner.Matches(res.Owner.Source, res.Owner.Host) {
		return "this checkout"
	}
	return "other checkout: " + owner.String()
}

// printMappingError renders a claim conflict: who holds the remote worktree, who
// is asking, and the two ways out.
func printMappingError(err *gitp2p.MappingError) {
	fmt.Fprintf(os.Stderr, "Error: remote worktree is mapped to another checkout\n")
	for _, line := range err.Detail() {
		fmt.Fprintf(os.Stderr, "  %s\n", line)
	}
	fmt.Fprintf(os.Stderr, "hint: sync somewhere else with --remote <path>, or free this one by deleting its record\n")
	if err.GitDir != "" {
		fmt.Fprintf(os.Stderr, "      %s/gitp2p.json on the server\n", err.GitDir)
	} else {
		fmt.Fprintf(os.Stderr, "      <the worktree's git dir>/gitp2p.json on the server\n")
	}
}

// printInit reports what a first sync had to set up.
func printInit(w io.Writer, init *gitp2p.InitReport) {
	cache := init.Cache
	switch {
	case cache.Created:
		fmt.Fprintf(w, "cache    %s  (created, origin %s)\n", cache.Cache, cache.Origin)
	case cache.Reused:
		fmt.Fprintf(w, "cache    %s  (reused, origin %s)\n", cache.Cache, cache.Origin)
	default:
		fmt.Fprintf(w, "cache    %s\n", cache.Cache)
	}
	switch {
	case init.CloneBytes > 0:
		fmt.Fprintf(w, "clone    %s into the cache\n", humanBytes(init.CloneBytes))
	case cache.HasCommit:
		fmt.Fprintf(w, "clone    0 B (commit already in the cache)\n")
	}
	wt := init.Worktree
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
type syncJSON struct {
	Local            gitp2p.Snapshot   `json:"local"`
	Remote           gitp2p.Facts      `json:"remote"`
	IgnoredMode      gitp2p.IgnoreMode `json:"ignored_mode"`
	EffectiveIgnored []string          `json:"effective_ignored"`
	LocalPath        string            `json:"local_path"`
	LocalWas         string            `json:"local_was,omitempty"`
	RemoteDerived    bool              `json:"remote_derived"`
	Mapping          *gitp2p.Owner     `json:"mapping,omitempty"`
	State            gitp2p.State      `json:"state"`
	Ahead            int               `json:"ahead"`
	Behind           int               `json:"behind"`
	Action           string            `json:"action"`
	Bytes            int64             `json:"bytes"`
	Paths            int               `json:"paths"`
	Noop             bool              `json:"noop"`
	DryRun           bool              `json:"dry_run"`
}

// httpFacts asks the server's /facts endpoint for the remote checkout's state.
// The request carries this machine's ignore set so the server can merge both
// sides' rules and answer the effective set both of them must use.
type httpFacts struct {
	cli  *client.Client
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
	httpReq, err := p.cli.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	httpReq = httpReq.WithContext(ctx)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := p.cli.Do(httpReq)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(payload))
		if resp.StatusCode == http.StatusNotFound {
			msg = "server is older than this client (missing /api/gitp2p/{repo}/facts); upgrade ai-critic on the remote"
		}
		return out, fmt.Errorf("facts failed (%d): %s", resp.StatusCode, msg)
	}
	if err := json.Unmarshal(payload, &out); err != nil {
		return out, fmt.Errorf("facts response: %w", err)
	}
	return out, nil
}

// httpFetcher fetches one commit through the server's git endpoint.
type httpFetcher struct{ cli *client.Client }

func (f *httpFetcher) Fetch(ctx context.Context, remotePath, sha, dstDir string) error {
	remote := fmt.Sprintf("%s/api/gitp2p/%s",
		strings.TrimRight(f.cli.Server, "/"), gitp2p.EncodeRepo(remotePath))
	args := []string{"-C", dstDir,
		// A stalled connection must fail instead of hanging the command.
		"-c", "http.lowSpeedLimit=1000",
		"-c", "http.lowSpeedTime=60",
	}
	if f.cli.Token != "" {
		args = append(args, "-c", "http.extraHeader=Authorization: Bearer "+f.cli.Token)
	}
	args = append(args, "fetch", "--quiet", remote, sha)

	cmd := exec.CommandContext(ctx, "git", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git fetch: %v\n%s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// mappingFile is where "this local checkout lives there" is remembered, so a
// later run needs neither --remote nor --user.
func mappingFile() string {
	home := os.Getenv("DEVNET_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		home = filepath.Join(userHome, ".devnet")
	}
	return filepath.Join(home, "path-mapping.json")
}

type pathMapping struct {
	Local  string `json:"local"`
	Remote string `json:"remote"`
	User   string `json:"user,omitempty"`
	// Explicit marks a target the user chose with --remote. A derived target is
	// only a cache of a rule: when the rule changes (or the path stops being
	// usable) it is derived again instead of pinning a stale directory.
	Explicit  bool   `json:"explicit,omitempty"`
	Origin    string `json:"origin,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type pathMappingFile struct {
	Version  int           `json:"version"`
	Mappings []pathMapping `json:"mappings"`
}

func loadMappings() pathMappingFile {
	file := mappingFile()
	out := pathMappingFile{Version: 1}
	if file == "" {
		return out
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return pathMappingFile{Version: 1}
	}
	return out
}

// lookupMapping finds a recorded remote path for localDir (and user, when given).
func lookupMapping(localDir, user string) (pathMapping, bool) {
	localAbs, _ := filepath.Abs(localDir)
	for _, m := range loadMappings().Mappings {
		if m.Local != localAbs {
			continue
		}
		if user != "" && m.User != "" && m.User != user {
			continue
		}
		return m, true
	}
	return pathMapping{}, false
}

// saveMapping records (or refreshes) one entry.
func saveMapping(m pathMapping) {
	file := mappingFile()
	if file == "" {
		return
	}
	localAbs, err := filepath.Abs(m.Local)
	if err == nil {
		m.Local = localAbs
	}
	m.UpdatedAt = time.Now().Format(time.RFC3339)

	current := loadMappings()
	replaced := false
	for i := range current.Mappings {
		if current.Mappings[i].Local == m.Local {
			current.Mappings[i] = m
			replaced = true
			break
		}
	}
	if !replaced {
		current.Mappings = append(current.Mappings, m)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return
	}
	if b, err := json.MarshalIndent(current, "", "  "); err == nil {
		_ = os.WriteFile(file, append(b, '\n'), 0o644)
	}
}

// resolveLocalPath turns --local into the checkout it means: the git toplevel.
// One checkout per worktree is what keeps two agents apart, and the toplevel is
// also the key the path mapping is stored under, so running from a subdirectory
// has to resolve to the same thing as running from the root.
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
func resolveRemotePath(cli *client.Client, parsed *gitP2PArgs) error {
	var probe gitp2p.FactsProvider
	if cli != nil {
		probe = &httpFacts{cli: cli, user: parsed.User}
	}
	return resolveRemotePathWith(context.Background(), probe, parsed)
}

// resolveRemotePathWith derives the target without a client, so the rules stay
// testable: probe answers whether a path can hold a checkout.
func resolveRemotePathWith(ctx context.Context, probe gitp2p.FactsProvider, parsed *gitP2PArgs) error {
	mapping, hasMapping := lookupMapping(parsed.Local, parsed.User)
	if hasMapping && parsed.User == "" {
		parsed.User = mapping.User
	}
	usable := func(remote string) bool {
		return probe == nil || remoteFree(ctx, probe, remote, parsed.User)
	}

	explicit := parsed.Remote != ""
	switch {
	case explicit:
		// The command line is the contract: use it and remember it.
	case hasMapping && mapping.Explicit && usable(mapping.Remote):
		parsed.Remote = mapping.Remote
		explicit = true
	case hasMapping && mapping.Explicit:
		fmt.Fprintf(os.Stderr, "notice: recorded target %s cannot hold a checkout; deriving instead\n", mapping.Remote)
		why := deriveRemoteTarget(ctx, probe, parsed)
		announceTarget(mapping.Remote, parsed.Remote, why)
	default:
		// No usable recorded choice. A mapping written by an older version holds a
		// derived path that the rules may no longer produce; derive again and say
		// so, rather than failing on a directory that was never the user's choice.
		why := deriveRemoteTarget(ctx, probe, parsed)
		if hasMapping && mapping.Remote != "" && mapping.Remote != parsed.Remote {
			fmt.Fprintf(os.Stderr, "notice: recorded target %s was derived by an older rule; now using %s\n",
				mapping.Remote, parsed.Remote)
		} else {
			announceTarget(mapping.Remote, parsed.Remote, why)
		}
	}
	parsed.RemoteExplicit = explicit

	if parsed.Action == "sync" && !parsed.DryRun {
		saveMapping(pathMapping{
			Local: parsed.Local, Remote: parsed.Remote, User: parsed.User,
			Explicit: explicit, Origin: localOrigin(parsed.Local),
		})
	}
	return nil
}

// deriveRemoteTarget picks a target from the checkout's own shape: a checkout
// that holds other checkouts goes flat (it must not own their directory), a
// plain one mirrors its path, and a mirror that is occupied falls back to flat.
// It returns why the target is not the plain mirror, for the caller to announce
// once the choice is known to have changed.
func deriveRemoteTarget(ctx context.Context, probe gitp2p.FactsProvider, parsed *gitP2PArgs) string {
	parsed.Remote = pathfmt.TildeHome(parsed.Local)
	parsed.RemoteDerived = true
	if hasNestedCheckout(parsed.Local) {
		flat := flatRemote(parsed.Local)
		parsed.Remote = flat
		return fmt.Sprintf("%s contains other checkouts", parsed.Local)
	}
	if probe != nil && !remoteFree(ctx, probe, parsed.Remote, parsed.User) {
		flat := flatRemote(parsed.Local)
		if remoteFree(ctx, probe, flat, parsed.User) {
			reason := fmt.Sprintf("%s is not a git checkout", parsed.Remote)
			parsed.Remote = flat
			return reason
		}
	}
	return ""
}

// announceTarget prints a notice only when the target is not what was recorded:
// a steady-state run stays quiet.
func announceTarget(recorded, chosen, why string) {
	if why == "" || recorded == chosen {
		return
	}
	fmt.Fprintf(os.Stderr, "notice: %s; using %s\n", why, chosen)
}

// flatPathPart turns a checkout path into one directory name: "/" becomes "+"
// and a literal "+" is doubled, so the mapping stays unique and, unlike the
// mirrored path, can never contain another worktree.
func flatPathPart(localToplevel string) string {
	rel := localToplevel
	if tilted := pathfmt.TildeHome(localToplevel); strings.HasPrefix(tilted, "~/") {
		rel = strings.TrimPrefix(tilted, "~/")
	} else if tilted == "~" {
		rel = "home"
	} else {
		rel = strings.TrimPrefix(localToplevel, "/")
	}
	rel = strings.ReplaceAll(rel, "+", "++")
	return strings.ReplaceAll(rel, "/", "+")
}

// flatRemote is the fallback target when the mirrored path cannot hold a
// checkout: the same information, flattened into one directory.
func flatRemote(localToplevel string) string {
	return "~/gitp2p/" + flatPathPart(localToplevel)
}

// hasNestedCheckout reports whether this checkout contains other git checkouts
// (a workspace repository holding its dependencies, for instance). Such a
// checkout must not mirror itself: its mirror would become the parent directory
// of its children's mirrors, and git cannot put a worktree there.
func hasNestedCheckout(local string) bool {
	root := filepath.Clean(local)
	found := false
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || found {
			return nil // unreadable entries are not a reason to stop
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if path == root {
			return nil
		}
		// A nested checkout is a directory carrying .git (a clone or a worktree).
		if _, statErr := os.Stat(filepath.Join(path, ".git")); statErr == nil {
			found = true
			return filepath.SkipAll
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr == nil && strings.Count(rel, string(filepath.Separator)) >= 2 {
			return filepath.SkipDir // bound the walk
		}
		switch name {
		case "node_modules", "vendor":
			return filepath.SkipDir
		}
		return nil
	})
	return found
}

// remoteFree reports whether a target can hold a checkout. A path that is
// already a checkout, or missing entirely, is mine to use; a directory holding
// something else (another worktree's parent, for instance) is not.
func remoteFree(ctx context.Context, facts gitp2p.FactsProvider, remote, user string) bool {
	f, err := facts.Facts(ctx, remote, gitp2p.FactsRequest{Mode: gitp2p.IgnoreUnion, User: user})
	if err != nil {
		return true // let the verb report the real failure
	}
	switch f.State {
	case gitp2p.StatePathNotEmpty:
		return false
	default:
		return true
	}
}

// localOrigin reads the local remote.origin.url ("" when there is none).
func localOrigin(dir string) string {
	out, err := exec.Command("git", "-C", dir, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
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
	cli  *client.Client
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
	req, err := c.cli.NewRequest(http.MethodPost, "/api/gitp2p/"+gitp2p.EncodeRepo(repo)+"/claim", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req = req.WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusConflict {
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
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("claim failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// httpInitializer talks to the cache and init endpoints. It is only used when a
// forced sync targets a path that does not exist yet.
type httpInitializer struct {
	cli  *client.Client
	user string
}

func (i *httpInitializer) postJSON(ctx context.Context, path string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	httpReq, err := i.cli.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	httpReq = httpReq.WithContext(ctx)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := i.cli.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s failed (%d): %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.Unmarshal(raw, out)
}

func (i *httpInitializer) LookupCache(ctx context.Context, req gitp2p.CacheRequest) (gitp2p.CacheInfo, error) {
	var out gitp2p.CacheInfo
	if req.User == "" {
		req.User = i.user
	}
	err := i.postJSON(ctx, "/api/gitp2p/_cache/lookup", req, &out)
	return out, err
}

func (i *httpInitializer) PushCache(ctx context.Context, cache string, bundle []byte) error {
	var out map[string]string
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	metaPart, err := mw.CreateFormField("meta")
	if err != nil {
		return err
	}
	if err := json.NewEncoder(metaPart).Encode(map[string]string{"cache": cache}); err != nil {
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
	httpReq, err := i.cli.NewRequest(http.MethodPost, "/api/gitp2p/_cache/fetch", &body)
	if err != nil {
		return err
	}
	httpReq = httpReq.WithContext(ctx)
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := i.cli.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cache fetch failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return json.Unmarshal(raw, &out)
}

func (i *httpInitializer) InitWorktree(ctx context.Context, req gitp2p.InitRequest) (gitp2p.InitResult, error) {
	var out gitp2p.InitResult
	// The target path travels in the URL, like every other per-checkout call.
	path := "/api/gitp2p/" + gitp2p.EncodeRepo(req.Target) + "/init"
	err := i.postJSON(ctx, path, req, &out)
	return out, err
}

// httpUploader posts the plan and the bundle as multipart/form-data: the meta
// part carries the landing instructions and the effective exclusion set, the
// bundle part carries the objects.
type httpUploader struct{ cli *client.Client }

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

	path := "/api/gitp2p/" + gitp2p.EncodeRepo(req.Repo) + "/sync"
	httpReq, err := u.cli.NewRequest(http.MethodPost, path, &body)
	if err != nil {
		return out, err
	}
	httpReq = httpReq.WithContext(ctx)
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := u.cli.Do(httpReq)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(payload))
		if resp.StatusCode == http.StatusConflict {
			return out, &gitp2p.ConflictError{Reason: msg}
		}
		return out, fmt.Errorf("sync failed (%d): %s", resp.StatusCode, msg)
	}
	if err := json.Unmarshal(payload, &out); err != nil {
		return out, fmt.Errorf("sync response: %w", err)
	}
	return out, nil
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
