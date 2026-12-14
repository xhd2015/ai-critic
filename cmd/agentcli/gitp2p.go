package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
	lessflags "github.com/xhd2015/less-flags"
)

const gitp2pHelp = `Usage: remote-agent gitp2p [OPTIONS] <action>

Compare (and align) two checkouts of the same repository that live on different
machines, without any git credential.

Actions:
  status        compare history and working tree; reports what differs
  sync          make the server's checkout match this machine's

Options:
  --local DIR   local checkout (default: current directory)
  --remote PATH checkout on the server (absolute, or relative to --user's home)
  --user NAME   run the server-side probe as that user
  --exclude PAT skip this path prefix (repeatable); defaults: .build/ artifacts/
                node_modules/ dist/
  --force-match-local
                (sync) overwrite the server checkout even when that discards
                work only it had; the server backs it up first
  --dry-run     (sync) print the plan, change nothing
  --max-mb N    (sync) refuse payloads larger than N MiB (default 64)
  --json        machine-readable output (no ANSI)
  -h, --help

How it works: the local side is read with plain git; the server reports its
state in one exec call, and the commits a comparison or a sync needs travel
through the server's own git endpoint (/api/gitp2p), so no port is opened and
nothing dials back to this machine.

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
	if parsed.Local == "" {
		wd, wdErr := os.Getwd()
		if wdErr != nil {
			return wdErr
		}
		parsed.Local = wd
	}
	if parsed.Remote == "" {
		return fmt.Errorf("gitp2p: --remote is required")
	}

	cli, err := resolve()
	if err != nil {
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
		Local:    parsed.Local,
		Remote:   parsed.Remote,
		Excludes: parsed.Excludes,
		DryRun:   true,
		Prober:   &execProber{cli: cli, user: parsed.User},
		Fetcher:  &httpFetcher{cli: cli},
		Uploader: &httpUploader{cli: cli},
	})
	conflict, isConflict := err.(*gitp2p.ConflictError)
	if err != nil && !isConflict {
		return err
	}

	filesEqual := res.Local.Tree != "" && res.Local.Tree == res.Remote.Tree
	if parsed.JSON {
		out, mErr := json.MarshalIndent(statusJSON{
			Local:      res.Local,
			Remote:     res.Remote,
			State:      res.State,
			Ahead:      res.Ahead,
			Behind:     res.Behind,
			FilesEqual: filesEqual,
			Bytes:      res.Bytes,
			Paths:      res.Paths,
			Conflict:   conflictReason(conflict),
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
		if isConflict {
			fmt.Fprintf(os.Stderr, "Error: %s\n", conflict.Reason)
			for _, detail := range conflict.Detail {
				fmt.Fprintf(os.Stderr, "  %s\n", detail)
			}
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
	Local      gitp2p.Snapshot `json:"local"`
	Remote     gitp2p.Facts    `json:"remote"`
	State      gitp2p.State    `json:"state"`
	Ahead      int             `json:"ahead"`
	Behind     int             `json:"behind"`
	FilesEqual bool            `json:"files_equal"`
	Bytes      int64           `json:"bytes"`
	Paths      int             `json:"paths"`
	Conflict   string          `json:"conflict,omitempty"`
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
		Local:    parsed.Local,
		Remote:   parsed.Remote,
		Excludes: parsed.Excludes,
		DryRun:   parsed.DryRun,
		Force:    parsed.Force,
		MaxBytes: maxBytes,
		Prober:   &execProber{cli: cli, user: parsed.User},
		Fetcher:  &httpFetcher{cli: cli},
		Uploader: &httpUploader{cli: cli},
	})
	if err != nil {
		if conflict, ok := err.(*gitp2p.ConflictError); ok {
			// The server keeps its own work; the fix is a human decision, so
			// report it on stderr and use the documented exit code.
			fmt.Fprintf(os.Stderr, "Error: %s\n", conflict.Reason)
			for _, detail := range conflict.Detail {
				fmt.Fprintf(os.Stderr, "  %s\n", detail)
			}
			if parsed.Force {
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
			Local:  res.Local,
			Remote: res.Remote,
			State:  res.State,
			Ahead:  res.Ahead,
			Behind: res.Behind,
			Action: res.Action,
			Bytes:  res.Bytes,
			Paths:  res.Paths,
			Noop:   res.Noop,
			DryRun: parsed.DryRun,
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

	if res.Noop {
		fmt.Printf("state    already in sync\n")
		return nil
	}
	if parsed.DryRun {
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
	Local  gitp2p.Snapshot `json:"local"`
	Remote gitp2p.Facts    `json:"remote"`
	State  gitp2p.State    `json:"state"`
	Ahead  int             `json:"ahead"`
	Behind int             `json:"behind"`
	Action string          `json:"action"`
	Bytes  int64           `json:"bytes"`
	Paths  int             `json:"paths"`
	Noop   bool            `json:"noop"`
	DryRun bool            `json:"dry_run"`
}

// execRunner runs a shell script on the server through the exec endpoint.
type execRunner struct {
	cli  *client.Client
	user string
}

func (r *execRunner) Output(ctx context.Context, script string) (string, error) {
	argv := []string{"sh", "-c", script}
	if r.user != "" {
		argv = []string{"/sbin/runuser", "-l", r.user, "-c", script}
	}
	var out, errOut strings.Builder
	code, err := r.cli.Exec(client.ExecRequest{Argv: argv, User: r.user}, func(ev client.ExecEvent) {
		switch ev.Type {
		case "stdout":
			out.WriteString(ev.Data)
		case "stderr":
			errOut.WriteString(ev.Data)
		}
	})
	if err != nil {
		return "", err
	}
	if code != 0 {
		return out.String(), fmt.Errorf("remote probe exited %d: %s", code, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// execProber reports the remote checkout's state, including its working-tree
// snapshot, in a single exec call.
type execProber struct {
	cli  *client.Client
	user string
}

func (p *execProber) Probe(ctx context.Context, remotePath string, excludes []string) (gitp2p.Facts, error) {
	script := gitp2p.RemoteSnapshotScript(remotePath, excludes)
	out, err := (&execRunner{cli: p.cli, user: p.user}).Output(ctx, script)
	if err != nil {
		return gitp2p.Facts{}, err
	}
	return gitp2p.ParseRemoteFacts(remotePath, out)
}

// httpFetcher fetches one commit through the server's git endpoint.
type httpFetcher struct{ cli *client.Client }

func (f *httpFetcher) Fetch(ctx context.Context, remotePath, sha, dstDir string) error {
	remote := fmt.Sprintf("%s/api/gitp2p/%s",
		strings.TrimRight(f.cli.Server, "/"), gitp2p.EncodeRepo(remotePath))
	args := []string{"-C", dstDir}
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

// httpUploader posts a bundle and has the server apply it.
type httpUploader struct{ cli *client.Client }

func (u *httpUploader) UploadSync(ctx context.Context, req gitp2p.SyncRequest, bundle []byte) (gitp2p.SyncResponse, error) {
	var out gitp2p.SyncResponse
	query := url.Values{}
	query.Set("target", req.Target)
	query.Set("snapshot", req.Snapshot)
	if req.Force {
		query.Set("force", "1")
	}
	for _, e := range req.Excludes {
		query.Add("exclude", e)
	}
	path := "/api/gitp2p/" + gitp2p.EncodeRepo(req.Repo) + "/sync?" + query.Encode()
	httpReq, err := u.cli.NewRequest(http.MethodPost, path, bytes.NewReader(bundle))
	if err != nil {
		return out, err
	}
	httpReq = httpReq.WithContext(ctx)
	httpReq.Header.Set("Content-Type", "application/x-git-bundle")

	resp, err := u.cli.Do(httpReq)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if resp.StatusCode == http.StatusConflict {
			return out, &gitp2p.ConflictError{Reason: msg}
		}
		return out, fmt.Errorf("sync failed (%d): %s", resp.StatusCode, msg)
	}
	if err := json.Unmarshal(body, &out); err != nil {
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
