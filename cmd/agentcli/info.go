package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/cmd/agentcli/streamcmd"
	lessflags "github.com/xhd2015/less-flags"

	"github.com/xhd2015/ai-critic/cmd/agentcli/testhooks"
)

const infoHelp = `Usage: remote-agent info <command> [OPTIONS]

Collect what is on the remote machine and what the machine is: the facts a
rebuilt or reset host loses first.

Commands:
  tools      toolchain inventory per user: version, install path, package owner,
             other copies on PATH, go environment
  os         machine image: os, virtualisation, cpu, memory, disk, network,
             container limits, plus live cpu/memory usage and io pressure
  repos      repository caches under /work/repos with origin and creation time
  worktrees  the caches plus the worktrees checked out of them, from git
  all        every part above, collected by the server in one request

Every command streams as it collects; --json prints one document instead.
--save writes that document under the data dir for this server and says where.

Examples:
  remote-agent info os
  remote-agent info tools --all-users
  remote-agent info all
  remote-agent info all --json > server.info.json
  remote-agent info all --save
`

const infoToolsHelp = `Usage: remote-agent info tools [OPTIONS]

Inventory the tools installed for one or more users: name, version, absolute
path, which package manager owns it, other copies on PATH, and the per-user
toolchains.

Options:
  --all-users      every non-system user with a home directory (default: the
                   server's own user)
  --user NAME      inventory this user (repeatable)
  --json           print one JSON document instead of streamed lines
  --save [PATH]    write the document under the data dir (implies --json)
  --backup [DIR]   write a timestamped copy and keep the last 7 days
  --keep DUR       retention for --backup (default 168h)
  -h, --help       Show this help message.

Exit status: 0 when the inventory was collected (a missing tool is data), 1 on an
error (unreachable server, unknown flag, unwritable save path).
`

const infoOSHelp = `Usage: remote-agent info os [OPTIONS]

Describe the machine: os and kernel, whether it runs on a hypervisor and/or in a
container, cpu model and topology, memory and its modules, disk, network,
container limits and process limits, then sample one window for cpu usage,
memory usage and io pressure.

Options:
  --interval DUR   sampling window for the usage and io sections (default 1s;
                   0 collects the static sections only)
  --samples N      average over N windows (default 1)
  --json           print one JSON document instead of streamed lines
  --save [PATH]    write the document under the data dir (implies --json)
  --backup [DIR]   write a timestamped copy and keep the last 7 days
  --keep DUR       retention for --backup (default 168h)
  -h, --help       Show this help message.
`

const infoReposHelp = `Usage: remote-agent info repos [OPTIONS]

List the repository caches gitp2p keeps on the machine: name, origin, absolute
path, when it was created, by whom, and when it was last used. An entry whose
directory is gone is shown as stale.

Options:
  --json           print one JSON document instead of a streamed tree
  --save [PATH]    write the document under the data dir (implies --json)
  --backup [DIR]   write a timestamped copy and keep the last 7 days
  --keep DUR       retention for --backup (default 168h)
  -h, --help       Show this help message.
`

const infoWorktreesHelp = `Usage: remote-agent info worktrees [OPTIONS]

List the caches and the worktrees checked out of each one, as git reports them
right now (a cache that cannot be read keeps an error and does not hide the
others).

Options:
  --json           print one JSON document instead of a streamed tree
  --save [PATH]    write the document under the data dir (implies --json)
  --backup [DIR]   write a timestamped copy and keep the last 7 days
  --keep DUR       retention for --backup (default 168h)
  -h, --help       Show this help message.
`

const infoAllHelp = `Usage: remote-agent info all [OPTIONS]

Everything the other commands report, collected by the server in one request:
os and live usage, the tool inventory, the repository caches and their worktrees.

Options:
  --interval DUR   sampling window for the usage and io sections (default 1s;
                   0 collects the static sections only)
  --samples N      average over N windows (default 1)
  --all-users      inventory every user's tools, not just the server's own
  --user NAME      inventory this user's tools (repeatable)
  --json           print one JSON document instead of streamed lines
  --save [PATH]    write the document under the data dir (implies --json)
  --backup [DIR]   write a timestamped copy and keep the last 7 days
  --keep DUR       retention for --backup (default 168h)
  -h, --help       Show this help message.

The saved file is <data dir>/servers/<server-id>/info.json, where the server id
is the alias when you connect through one, else host_port. A failed part does not
fail the run: it is reported in the document's errors and on stderr.
`

// The info commands take no positional arguments, so the --save varargs flag
// (which slurps tokens that do not start with "-") cannot confuse anything else.
// Each command starts its parser from a real flag: less-flags has no empty
// builder constructor.

// runInfo dispatches the info command group.
func runInfo(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 {
		fmt.Print(infoHelp)
		return nil
	}
	switch args[0] {
	case "tools":
		return runInfoTools(resolve, args[1:])
	case "os":
		return runInfoOS(resolve, args[1:])
	case "repos":
		return runInfoRepos(resolve, args[1:])
	case "worktrees":
		return runInfoWorktrees(resolve, args[1:])
	case "all":
		return runInfoAll(resolve, args[1:])
	case "-h", "--help", "help":
		fmt.Print(infoHelp)
		return nil
	default:
		return fmt.Errorf("unknown info command %q (want tools, os, repos, worktrees or all); see 'remote-agent info -h'", args[0])
	}
}

// runInfoTools streams the per-user tool inventory.
func runInfoTools(resolve func() (*client.Client, error), args []string) error {
	var allUsers, jsonOut bool
	var users []string
	var save, backup *[]string
	var keep string
	args, err := lessflags.
		Bool("--json", &jsonOut).
		Bool("--all-users", &allUsers).
		StringSlice("--user", &users).
		Varargs("--save", &save).
		Varargs("--backup", &backup).
		String("--keep", &keep).
		HelpFunc("-h,--help", func() { fmt.Print(infoToolsHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("info tools takes no positional arguments, got %v; see 'remote-agent info tools -h'", args)
	}
	body := map[string]any{"all_users": allUsers}
	if len(users) > 0 {
		body["users"] = users
	}
	return runInfoCommand(resolve, infoRequest{
		path: "/api/remote-agent/info/tools/stream", body: body,
		json: jsonOut, save: save, backup: backup, keep: keep, saveName: "info.tools.json",
	})
}

// runInfoOS streams the machine image.
func runInfoOS(resolve func() (*client.Client, error), args []string) error {
	var interval string
	var samples int
	var jsonOut bool
	var save, backup *[]string
	var keep string
	args, err := lessflags.
		Bool("--json", &jsonOut).
		String("--interval", &interval).
		Int("--samples", &samples).
		Varargs("--save", &save).
		Varargs("--backup", &backup).
		String("--keep", &keep).
		HelpFunc("-h,--help", func() { fmt.Print(infoOSHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("info os takes no positional arguments, got %v; see 'remote-agent info os -h'", args)
	}
	intervalMS, err := infoIntervalMS(interval)
	if err != nil {
		return err
	}
	body := map[string]any{"interval_ms": intervalMS}
	if samples > 0 {
		body["samples"] = samples
	}
	return runInfoCommand(resolve, infoRequest{
		path: "/api/remote-agent/info/os/stream", body: body,
		json: jsonOut, save: save, backup: backup, keep: keep, saveName: "info.os.json",
	})
}

// runInfoRepos streams the registry.
func runInfoRepos(resolve func() (*client.Client, error), args []string) error {
	return runInfoList(resolve, args, infoRequest{
		path: "/api/gitp2p/_repos/list/stream", saveName: "info.repos.json",
	})
}

// runInfoWorktrees streams the caches with their live worktrees.
func runInfoWorktrees(resolve func() (*client.Client, error), args []string) error {
	return runInfoList(resolve, args, infoRequest{
		path: "/api/gitp2p/_repos/worktrees/stream", saveName: "info.worktrees.json",
	})
}

// runInfoList is the shared body of the two repo listings: --json and --save,
// nothing else.
func runInfoList(resolve func() (*client.Client, error), args []string, req infoRequest) error {
	var jsonOut bool
	var save, backup *[]string
	var keep string
	help := func() { fmt.Print(infoReposHelp) }
	if req.saveName == "info.worktrees.json" {
		help = func() { fmt.Print(infoWorktreesHelp) }
	}
	args, err := lessflags.
		Bool("--json", &jsonOut).
		Varargs("--save", &save).
		Varargs("--backup", &backup).
		String("--keep", &keep).
		HelpFunc("-h,--help", help).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("info %s takes no positional arguments, got %v",
			strings.TrimSuffix(strings.TrimPrefix(req.saveName, "info."), ".json"), args)
	}
	req.json, req.save, req.backup, req.keep = jsonOut, save, backup, keep
	return runInfoCommand(resolve, req)
}

// runInfoAll collects everything through one request.
func runInfoAll(resolve func() (*client.Client, error), args []string) error {
	var interval string
	var samples int
	var allUsers, jsonOut bool
	var users []string
	var save, backup *[]string
	var keep string
	args, err := lessflags.
		Bool("--json", &jsonOut).
		String("--interval", &interval).
		Int("--samples", &samples).
		Bool("--all-users", &allUsers).
		StringSlice("--user", &users).
		Varargs("--save", &save).
		Varargs("--backup", &backup).
		String("--keep", &keep).
		HelpFunc("-h,--help", func() { fmt.Print(infoAllHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("info all takes no positional arguments, got %v; see 'remote-agent info all -h'", args)
	}
	intervalMS, err := infoIntervalMS(interval)
	if err != nil {
		return err
	}
	body := map[string]any{"interval_ms": intervalMS, "all_users": allUsers}
	if samples > 0 {
		body["samples"] = samples
	}
	if len(users) > 0 {
		body["users"] = users
	}
	return runInfoCommand(resolve, infoRequest{
		path: "/api/remote-agent/info/all/stream", body: body,
		json: jsonOut, save: save, backup: backup, keep: keep, saveName: "info.json",
	})
}

// infoIntervalMS turns --interval into the window the server should sample. Not
// passing the flag means -1 ("the server's default"), which is how an explicit
// "--interval 0" keeps its meaning: static sections only.
func infoIntervalMS(interval string) (int, error) {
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

// parseInfoKeep reads a retention: a Go duration, or a day count like "30d"
// (Go has no day unit, and "7 days" is how people say it).
func parseInfoKeep(raw string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		count, err := strconv.Atoi(days)
		if err != nil || count <= 0 {
			return 0, fmt.Errorf("--keep %q: want days like 30d or a duration like 168h", raw)
		}
		return time.Duration(count) * 24 * time.Hour, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("--keep %q: want days like 30d or a duration like 168h", raw)
	}
	return parsed, nil
}

// infoRequest is one info subcommand: where to ask, and where to put the answer.
type infoRequest struct {
	path     string
	body     map[string]any
	json     bool
	save     *[]string // nil when --save was not given
	backup   *[]string // nil when --backup was not given
	keep     string    // --keep, only meaningful with --backup
	saveName string
}

// infoDefaultKeep is how long a --backup keeps files when --keep is not given.
const infoDefaultKeep = 7 * 24 * time.Hour

// infoNow is the clock the backup names and the retention use; a variable so a
// test can pin it.
var infoNow = time.Now

// infoKeepDuration resolves --keep: only valid with --backup, and only forward.
func infoKeepDuration(keep string, backup bool) (time.Duration, error) {
	if keep == "" {
		if backup {
			return infoDefaultKeep, nil
		}
		return 0, nil
	}
	if !backup {
		return 0, fmt.Errorf("--keep only applies to --backup")
	}
	parsed, err := parseInfoKeep(keep)
	if err != nil {
		return 0, err
	}
	if parsed <= 0 {
		return 0, fmt.Errorf("--keep must be positive (got %q)", keep)
	}
	return parsed, nil
}

// runInfoCommand runs one info command: stream the lines, print the document, or
// save it. Saving needs the resolved server first, because the default location
// is per server.
func runInfoCommand(resolve func() (*client.Client, error), req infoRequest) error {
	if req.save != nil && req.backup != nil {
		return fmt.Errorf("--save and --backup cannot be used together")
	}
	backup := req.backup != nil
	save := req.save != nil
	writeMode := save || backup

	keep, err := infoKeepDuration(req.keep, backup)
	if err != nil {
		return err
	}

	var savePath string
	var backupDir, backupBase string
	getClient := func() (*client.Client, error) {
		c, err := resolve()
		if err != nil {
			return nil, err
		}
		switch {
		case save:
			path, err := infoSavePath(infoSavePaths(req.save), req.saveName, c.Server)
			if err != nil {
				return nil, err
			}
			savePath = path
		case backup:
			dir, base, err := infoBackupDir(infoSavePaths(req.backup), req.saveName, c.Server)
			if err != nil {
				return nil, err
			}
			backupDir, backupBase = dir, base
		}
		return c, nil
	}

	spec := streamcmd.Spec{Method: http.MethodPost, Path: req.path, Body: req.body}
	if !writeMode && !req.json {
		// Streaming text: print each finished line as it arrives.
		spec.Printer = streamcmd.Printer{Log: printInfoLine}
		return streamcmd.Run(getClient, spec)
	}
	spec.After = func(done map[string]any) error {
		doc := infoDocument(done)
		if !writeMode {
			return printJSONValue(doc)
		}
		encoded, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		if save {
			if err := writeFileAtomic(savePath, append(encoded, '\n')); err != nil {
				return fmt.Errorf("save %s: %w", savePath, err)
			}
			if req.json {
				fmt.Println(string(encoded))
				return nil
			}
			fmt.Printf("%-9s %s\n", "saved", savePath)
			return nil
		}

		// --backup: one timestamped file per run, then drop what aged out.
		now := infoNow()
		path := filepath.Join(backupDir, backupBase+"-"+now.Format("2006-01-02-15-04-05")+".json")
		if err := writeFileAtomic(path, append(encoded, '\n')); err != nil {
			return fmt.Errorf("backup %s: %w", path, err)
		}
		kept, pruned, err := pruneInfoBackups(backupDir, keep, now)
		if err != nil {
			return fmt.Errorf("prune %s: %w", backupDir, err)
		}
		if req.json {
			fmt.Println(string(encoded))
			return nil
		}
		fmt.Printf("%-9s %s  (kept %d, pruned %d)\n", "backup", path, kept, pruned)
		return nil
	}
	return streamcmd.Run(getClient, spec)
}

// infoDocument pulls the document out of the closing frame. The tools endpoints
// call it "document", the gitp2p endpoints call it "response"; either way the
// envelope itself is not what the caller wants.
func infoDocument(done map[string]any) any {
	if doc, ok := done["document"]; ok {
		return doc
	}
	if doc, ok := done["response"]; ok {
		return doc
	}
	return done
}

// printJSONValue prints one JSON document, indented.
func printJSONValue(v any) error {
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(encoded))
	return nil
}

// printInfoLine prints one streamed line. The server renders these with their own
// label alignment and marks them verbatim; anything unmarked gets the usual
// indent so it does not collide with the labels.
func printInfoLine(ev client.StreamEvent) error {
	if ev.Verbatim {
		fmt.Println(ev.Message)
	} else {
		fmt.Printf("  %s\n", ev.Message)
	}
	streamcmd.FlushStdout()
	return nil
}

// infoDataDir is the product data directory: ~/.ai-critic, unless the host that
// embedded this CLI (devnet) names its own.
func infoDataDir() string {
	if dir := remoteDataDir(); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ai-critic")
}

// infoSavePaths is the --save value: the paths given, with an empty list meaning
// "the default location".
func infoSavePaths(value *[]string) []string {
	if value == nil {
		return nil
	}
	return *value
}

// infoSavePath answers where --save writes: the path given, or
// <data dir>/servers/<server-id>/<name>.
func infoSavePath(args []string, name, server string) (string, error) {
	if len(args) > 1 {
		return "", fmt.Errorf("--save takes at most one path (got %d)", len(args))
	}
	if len(args) == 1 {
		return expandHome(args[0]), nil
	}
	dataDir := infoDataDir()
	if dataDir == "" {
		return "", fmt.Errorf("--save: cannot resolve the data directory (set HOME)")
	}
	id := infoServerID(server)
	if id == "" {
		return "", fmt.Errorf("--save: cannot derive a server id from %q", server)
	}
	return filepath.Join(dataDir, "servers", id, name), nil
}

// infoBackupDir resolves where --backup writes: the directory given, or the same
// per-server directory --save uses. The file name gains a timestamp, so a backup
// never overwrites the previous one.
func infoBackupDir(args []string, name, server string) (dir, base string, err error) {
	if len(args) > 1 {
		return "", "", fmt.Errorf("--backup takes at most one directory (got %d)", len(args))
	}
	base = strings.TrimSuffix(name, ".json")
	if len(args) == 1 {
		return expandHome(args[0]), base, nil
	}
	dataDir := infoDataDir()
	if dataDir == "" {
		return "", "", fmt.Errorf("--backup: cannot resolve the data directory (set HOME)")
	}
	id := infoServerID(server)
	if id == "" {
		return "", "", fmt.Errorf("--backup: cannot derive a server id from %q", server)
	}
	return filepath.Join(dataDir, "servers", id), base, nil
}

// backupFilePattern matches the names one --backup base writes: the base, an
// optional .suffix, a timestamp and .json. Anything else in the directory
// belongs to someone else and is never pruned.
func backupFilePattern(base string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(base) + `(\.[a-z]+)?-(\d{4}-\d{2}-\d{2}-\d{2}-\d{2}-\d{2})\.json$`)
}

// pruneInfoBackups is pruneBackups for the info documents.
func pruneInfoBackups(dir string, keep time.Duration, now time.Time) (kept, pruned int, err error) {
	return pruneBackups(dir, "info", keep, now)
}

// pruneBackups deletes the backup files of one base in dir older than keep, and
// reports how many backups remain and how many were removed. A file whose name
// carries an unparsable timestamp falls back to its modification time.
func pruneBackups(dir, base string, keep time.Duration, now time.Time) (kept, pruned int, err error) {
	pattern := backupFilePattern(base)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		match := pattern.FindStringSubmatch(entry.Name())
		if match == nil {
			continue
		}
		when, parseErr := time.ParseInLocation("2006-01-02-15-04-05", match[2], now.Location())
		if parseErr != nil {
			info, statErr := entry.Info()
			if statErr != nil {
				continue
			}
			when = info.ModTime()
		}
		if now.Sub(when) > keep {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return kept, pruned, err
			}
			pruned++
			continue
		}
		kept++
	}
	return kept, pruned, nil
}

// infoServerID names the directory a server's saved documents live in: the alias
// this command connected through, else the address with the punctuation removed.
func infoServerID(server string) string {
	if alias := activeAliasName; alias != "" {
		return sanitizeServerID(alias)
	}
	return sanitizeServerID(server)
}

var serverIDUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// sanitizeServerID turns a server URL (or alias) into one path component.
func sanitizeServerID(raw string) string {
	raw = strings.TrimSpace(raw)
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		host := parsed.Host
		if parsed.Scheme == "" {
			host = parsed.Path
		}
		raw = host
	}
	raw = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(raw, "http://"), "https://"), "/")
	raw = serverIDUnsafe.ReplaceAllString(raw, "_")
	raw = strings.Trim(raw, "_")
	return raw
}

// expandHome expands a leading "~" so a shell-less caller gets the same path,
// resolved against the CLI's home (an embedder or a test may scope it).
func expandHome(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := testhooks.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
		}
	}
	return path
}

// writeFileAtomic writes through a temporary file in the same directory, so a
// failed save never leaves a half-written document behind.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".info-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
