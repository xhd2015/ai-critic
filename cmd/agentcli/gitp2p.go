package agentcli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
	lessflags "github.com/xhd2015/less-flags"
)

const gitp2pHelp = `Usage: remote-agent gitp2p [OPTIONS] <action>

Compare two checkouts of the same repository that live on different machines,
without any git credential.

Actions:
  status        report identical / ahead / behind / diverged

Options:
  --local DIR   local checkout (default: current directory)
  --remote PATH checkout on the server (absolute, or relative to --user's home)
  --user NAME   probe the server as that user (default: the server's own user)
  --json        machine-readable output (no ANSI)
  -h, --help

How it works: the local side is read with plain git; the server answers
"head / branch / dirty" in one exec call; the commits needed for the comparison
are fetched through the server's own git endpoint (/api/gitp2p), so no port is
opened and nothing dials back to this machine.

Exit codes: 0 identical, 2 different (ahead/behind), 3 diverged, 1 error.

Examples:
  remote-agent gitp2p --local ~/src/ai --remote /work/repos/ai status
  remote-agent gitp2p --remote '~/workspaces/devnet-work/ai' --user modern-go status --json
`

// gitP2PArgs is the parsed command line of `remote-agent gitp2p`.
type gitP2PArgs struct {
	Local  string
	Remote string
	User   string
	JSON   bool
}

// parseGitP2PArgs parses the flags and the single positional action. The action
// may appear before or after the flags.
func parseGitP2PArgs(args []string) (gitP2PArgs, error) {
	var out gitP2PArgs
	rest, err := lessflags.
		String("--local", &out.Local).
		String("--remote", &out.Remote).
		String("--user", &out.User).
		Bool("--json", &out.JSON).
		HelpFunc("-h,--help", func() { fmt.Print(gitp2pHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		return out, err
	}
	if len(rest) != 1 {
		return out, fmt.Errorf("gitp2p needs exactly one action (status); see 'remote-agent gitp2p --help'")
	}
	if rest[0] != "status" {
		return out, fmt.Errorf("unknown gitp2p action %q (want status)", rest[0])
	}
	return out, nil
}

// exitCodeForState maps an outcome onto the documented exit code.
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
	local, remote, user, asJSON := parsed.Local, parsed.Remote, parsed.User, parsed.JSON
	if local == "" {
		wd, wdErr := os.Getwd()
		if wdErr != nil {
			return wdErr
		}
		local = wd
	}
	if remote == "" {
		return fmt.Errorf("gitp2p: --remote is required")
	}

	cli, err := resolve()
	if err != nil {
		return err
	}

	res, err := gitp2p.Status(context.Background(), gitp2p.Options{
		Local:   local,
		Remote:  remote,
		Runner:  &execRunner{cli: cli, user: user},
		Fetcher: &httpFetcher{cli: cli},
	})
	if err != nil {
		return err
	}

	if asJSON {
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

// execRunner runs the remote probe through the server's exec endpoint.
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

func shortHead(f gitp2p.Facts) string {
	if len(f.Head) > 9 {
		return f.Head[:9]
	}
	return f.Head
}
