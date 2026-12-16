package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/cmd/agentcli/streamcmd"
	"github.com/xhd2015/less-gen/flags"
)

const toolsHelp = `Usage: remote-agent tools <command> [OPTIONS]

Collect what is installed on the remote machine, so a rebuilt or reset machine
can be restored from the answer instead of from memory.

Commands:
  collect    inventory of tools per user (git, go, node, npm, …) with version,
             install path, package owner and any second copy on PATH
  os-info    machine image: os, virtualisation, cpu, memory, disk, network,
             container limits, plus live cpu/memory usage and io pressure
  repos      the repository caches on the machine: what they are, where each
             came from, and which worktrees are checked out of them

Both stream their output as it is collected and print one JSON document with
--json.

Examples:
  remote-agent tools collect
  remote-agent tools collect --all-users
  remote-agent tools collect --json > tools.json
  remote-agent tools os-info
  remote-agent tools os-info --interval 0        # static only, no sampling
  remote-agent tools repos list
  remote-agent tools repos list-worktrees
`

const toolsCollectHelp = `Usage: remote-agent tools collect [OPTIONS]

Inventory the tools installed for one or more users: name, version, absolute
path, which package manager owns it, other copies earlier or later on PATH, and
the per-user toolchains — the facts a machine reset destroys.

Options:
  --all-users        every non-system user with a home directory (default: the
                     server's own user)
  --user NAME        inventory this user (repeatable)
  --json             print one JSON document instead of streamed lines
  -h, --help         Show this help message.

Exit status: 0 when the inventory was collected (a missing tool is data), 1 on
an error (unreachable server, unknown flag, old server without the endpoint).
`

const toolsOSInfoHelp = `Usage: remote-agent tools os-info [OPTIONS]

Describe the machine: os and kernel, whether it runs on a hypervisor and/or in a
container, cpu model and topology, memory and its modules, disk, network,
container limits and process limits, then sample one window for cpu usage,
memory usage and io pressure.

Options:
  --interval DUR     sampling window for the usage and io sections (default 1s;
                     0 collects the static sections only)
  --samples N        average over N windows (default 1)
  --json             print one JSON document instead of streamed lines
  -h, --help         Show this help message.

Exit status: 0 when the machine was described, 1 on an error.
`

const toolsReposHelp = `Usage: remote-agent tools repos <command> [OPTIONS]

The repository caches gitp2p keeps on the machine (by default under
/work/repos), and the worktrees checked out of them.

Commands:
  list            every registered cache: name, origin, absolute path, when it
                  was created, by whom, and when it was last used
  list-worktrees  the same list plus each cache's live worktrees, read from
                  git itself: path, HEAD, branch, owner, locked, prunable

The registry only records where a cache came from; worktrees are always read
live, so this never goes stale. Both stream, and --json prints one document.
`

const toolsReposListHelp = `Usage: remote-agent tools repos list [OPTIONS]

List the repository caches the registry knows about.

Options:
  --json       print one JSON document instead of a streamed tree
  -h, --help   Show this help message.

An entry whose directory is gone is shown as stale: the registry is a record,
not a promise. Exit status is 0 unless the listing itself failed.
`

const toolsReposWorktreesHelp = `Usage: remote-agent tools repos list-worktrees [OPTIONS]

List the caches and the worktrees checked out of each one, as git reports them
right now (a cache that cannot be read keeps an error and does not hide the
others).

Options:
  --json       print one JSON document instead of a streamed tree
  -h, --help   Show this help message.
`

// runTools dispatches the tools command group.
func runTools(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 {
		fmt.Print(toolsHelp)
		return nil
	}
	switch args[0] {
	case "collect":
		return runToolsCollect(resolve, args[1:])
	case "os-info":
		return runToolsOSInfo(resolve, args[1:])
	case "repos":
		return runToolsRepos(resolve, args[1:])
	case "-h", "--help", "help":
		fmt.Print(toolsHelp)
		return nil
	default:
		return fmt.Errorf("unknown tools command %q (want collect or os-info); see 'remote-agent tools -h'", args[0])
	}
}

// runToolsCollect streams the per-user tool inventory.
func runToolsCollect(resolve func() (*client.Client, error), args []string) error {
	var allUsers, jsonOut bool
	var users []string
	args, err := flags.
		Bool("--all-users", &allUsers).
		StringSlice("--user", &users).
		Bool("--json", &jsonOut).
		HelpFunc("-h,--help", func() { fmt.Print(toolsCollectHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("tools collect takes no positional arguments, got %v; see 'remote-agent tools collect -h'", args)
	}
	body := map[string]any{"all_users": allUsers}
	if len(users) > 0 {
		body["users"] = users
	}
	return streamcmd.Run(resolve, toolStreamSpec{
		path:   "/api/remote-agent/tools/collect/stream",
		body:   body,
		json:   jsonOut,
		action: "tools collect",
	}.spec())
}

// runToolsRepos dispatches the repository listing commands.
func runToolsRepos(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 {
		fmt.Print(toolsReposHelp)
		return nil
	}
	switch args[0] {
	case "list":
		return runToolsReposList(resolve, args[1:])
	case "list-worktrees":
		return runToolsReposWorktrees(resolve, args[1:])
	case "-h", "--help", "help":
		fmt.Print(toolsReposHelp)
		return nil
	default:
		return fmt.Errorf("unknown repos command %q (want list or list-worktrees); see 'remote-agent tools repos -h'", args[0])
	}
}

// runToolsReposList streams the registry.
func runToolsReposList(resolve func() (*client.Client, error), args []string) error {
	var jsonOut bool
	args, err := flags.
		Bool("--json", &jsonOut).
		HelpFunc("-h,--help", func() { fmt.Print(toolsReposListHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("tools repos list takes no positional arguments, got %v", args)
	}
	return streamcmd.Run(resolve, toolStreamSpec{
		path: "/api/gitp2p/_repos/list/stream", body: map[string]any{}, json: jsonOut,
	}.spec())
}

// runToolsReposWorktrees streams the caches with their live worktrees.
func runToolsReposWorktrees(resolve func() (*client.Client, error), args []string) error {
	var jsonOut bool
	args, err := flags.
		Bool("--json", &jsonOut).
		HelpFunc("-h,--help", func() { fmt.Print(toolsReposWorktreesHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("tools repos list-worktrees takes no positional arguments, got %v", args)
	}
	return streamcmd.Run(resolve, toolStreamSpec{
		path: "/api/gitp2p/_repos/worktrees/stream", body: map[string]any{}, json: jsonOut,
	}.spec())
}

// runToolsOSInfo streams the machine image.
func runToolsOSInfo(resolve func() (*client.Client, error), args []string) error {
	var interval string
	var samples int
	var jsonOut bool
	args, err := flags.
		String("--interval", &interval).
		Int("--samples", &samples).
		Bool("--json", &jsonOut).
		HelpFunc("-h,--help", func() { fmt.Print(toolsOSInfoHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("tools os-info takes no positional arguments, got %v; see 'remote-agent tools os-info -h'", args)
	}

	intervalMS, err := osInfoIntervalMS(interval)
	if err != nil {
		return err
	}
	body := map[string]any{"interval_ms": intervalMS}
	if samples > 0 {
		body["samples"] = samples
	}
	return streamcmd.Run(resolve, toolStreamSpec{
		path:   "/api/remote-agent/tools/os-info/stream",
		body:   body,
		json:   jsonOut,
		action: "tools os-info",
	}.spec())
}

// osInfoIntervalMS turns --interval into the window the server should sample.
// Not passing the flag means -1 ("use the server's default"), which is how an
// explicit "--interval 0" keeps its meaning: static sections only.
func osInfoIntervalMS(interval string) (int, error) {
	if interval == "" {
		return -1, nil
	}
	parsed, err := time.ParseDuration(interval)
	if err != nil {
		return 0, fmt.Errorf("--interval %q: want a duration like 1s or 500ms", interval)
	}
	if parsed < 0 {
		return 0, fmt.Errorf("--interval must not be negative (got %q)", interval)
	}
	return int(parsed.Milliseconds()), nil
}

// toolStreamSpec is the shared shape of both streaming commands: print each
// finished line as it arrives, or hold everything and print the document.
type toolStreamSpec struct {
	path   string
	body   map[string]any
	json   bool
	action string
}

func (s toolStreamSpec) spec() streamcmd.Spec {
	if s.json {
		return streamcmd.Spec{
			Method: http.MethodPost,
			Path:   s.path,
			Body:   s.body,
			// A JSON caller wants nothing but the document: the streamed lines are
			// for humans.
			Print: 0,
			After: printToolDocument,
		}
	}
	return streamcmd.Spec{
		Method:  http.MethodPost,
		Path:    s.path,
		Body:    s.body,
		Printer: streamcmd.Printer{Log: printToolLine},
	}
}

// printToolLine prints one streamed line. The server renders these with their own
// label alignment and marks them verbatim; anything unmarked gets the usual
// indent so it does not collide with the labels.
func printToolLine(ev client.StreamEvent) error {
	message := ev.Message
	if ev.Verbatim {
		fmt.Println(message)
	} else {
		fmt.Printf("  %s\n", message)
	}
	streamcmd.FlushStdout()
	return nil
}

// printToolDocument prints the collected document for --json. The tools
// endpoints call it "document", the gitp2p endpoints (which predate them) call
// it "response"; either way the envelope itself is not printed.
func printToolDocument(done map[string]any) error {
	doc, ok := done["document"]
	if !ok {
		doc, ok = done["response"]
	}
	if !ok {
		doc = done
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(encoded))
	return nil
}
