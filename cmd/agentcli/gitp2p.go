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
there (refs/gitp2p/last-sync).

Exit codes: status 0 identical, 2 different, 3 diverged, 1 error.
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
	res, err := gitp2p.Status(context.Background(), gitp2p.Options{
		Local:   parsed.Local,
		Remote:  parsed.Remote,
		Runner:  &execRunner{cli: cli, user: parsed.User},
		Fetcher: &httpFetcher{cli: cli},
	})
	if err != nil {
		return err
	}

	if parsed.JSON {
		out, mErr := json.MarshalIndent(res, "", "  ")
		if mErr != nil {
			return mErr
		}
		fmt.Println(string(out))
	} else {
		fmt.Printf("local    %s  %s  dirty %d\n", shortHead(res.Local), res.Local.Branch, res.Local.Dirty)
		fmt.Printf("remote   %s  %s  dirty %d\n", shortHead(res.Remote), res.Remote.Branch, res.Remote.Dirty)
		switch res.State {
		case gitp2p.StateAhead:
			fmt.Printf("state    ahead %d\n", res.Ahead)
		case gitp2p.StateBehind:
			fmt.Printf("state    behind %d\n", res.Behind)
		case gitp2p.StateDiverged:
			fmt.Printf("state    diverged (ahead %d, behind %d)\n", res.Ahead, res.Behind)
		default:
			fmt.Printf("state    %s\n", res.State)
		}
	}

	code, ok := exitCodeForState(res.State)
	if !ok {
		return fmt.Errorf("could not classify %s against %s", res.Local.Path, res.Remote.Path)
	}
	if code == 0 {
		return nil
	}
	return &ExitError{Code: code}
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
			fmt.Fprintf(os.Stderr, "hint: nothing on the server was changed\n")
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

	history := "identical"
	if res.State == gitp2p.StateAhead {
		history = fmt.Sprintf("local ahead %d", res.Ahead)
	}
	files := "identical"
	if res.Local.Tree != res.Remote.Tree {
		if res.Paths > 0 {
			files = fmt.Sprintf("differ: %d local change(s), %s", res.Paths, humanBytes(res.Bytes))
		} else {
			files = fmt.Sprintf("differ: remote lags behind the commits above, %s", humanBytes(res.Bytes))
		}
	}
	fmt.Printf("local    %s  %s  dirty %d\n", shortSHA(res.Local.Head), localBranch(parsed.Local), res.Local.Dirty)
	fmt.Printf("remote   %s  %s  dirty %d\n", shortHead(res.Remote), res.Remote.Branch, res.Remote.Dirty)
	fmt.Printf("history  %s\n", history)
	fmt.Printf("files    %s\n", files)

	if res.Noop {
		fmt.Printf("state    already in sync\n")
		return nil
	}
	if parsed.DryRun {
		fmt.Printf("dry-run  would send %s (%s)\n", res.Action, humanBytes(res.Bytes))
		return nil
	}
	fmt.Printf("syncing  %s (%s)\n", res.Action, humanBytes(res.Bytes))
	if res.Applied != nil {
		fmt.Printf("remote   %s  dirty %d  (applied in %d ms)\n",
			shortSHA(res.Applied.HeadAfter), res.Applied.Paths, res.Applied.Ms)
	}
	fmt.Printf("state    synced\n")
	return nil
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
