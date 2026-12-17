package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/server/tools"
	lessflags "github.com/xhd2015/less-flags"
)

func toolsHelp() string {
	name := active.Name
	if name == "" {
		name = "remote-agent"
	}
	return fmt.Sprintf(`Usage: %s tools <group> [action] [options]

The tool groups a server is expected to have.

Groups:
  common    the common set: every tool of the foundation and language
            categories, plus lsof and dig (network), kool (coding),
            chromium and playwright (testing). Nothing from virtualization.

Actions:
  list      which of the common tools are installed (default; read-only)
  install   install the missing ones, with the server's own install scripts

Options:
  --dry-run  (install) print what would be installed and how
  --json     machine-readable output
  -h, --help Show this help

Examples:
  %s tools common list
  %s tools common install --dry-run
  %s tools common install
`, name, name, name, name)
}

const toolsCommonUsage = `Usage: %s tools common <action> [--json] [--dry-run]

Actions:
  list      which of the 18 common tools are installed (default)
  install   install the missing ones, as the server user

Options:
  --dry-run  (install) print the plan, run nothing
  --json     one JSON document
  -h, --help Show this help
`

func runTools(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 {
		fmt.Print(toolsHelp())
		return nil
	}
	group := args[0]
	switch group {
	case "-h", "--help", "help":
		fmt.Print(toolsHelp())
		return nil
	case "common":
		return runToolsCommon(resolve, args[1:])
	default:
		return fmt.Errorf("unknown tools group %q (want common); see '%s tools -h'", group, active.Name)
	}
}

func runToolsCommon(resolve func() (*client.Client, error), args []string) error {
	var jsonOut, dryRun bool
	rest, err := lessflags.
		Bool("--json", &jsonOut).
		Bool("--dry-run", &dryRun).
		HelpFunc("-h,--help", func() { fmt.Fprintf(os.Stdout, toolsCommonUsage, active.Name) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	action := "list"
	if len(rest) > 0 {
		action = rest[0]
		rest = rest[1:]
	}
	if len(rest) > 0 {
		return fmt.Errorf("tools common takes one action, got %v; see '%s tools common -h'", rest, active.Name)
	}
	switch action {
	case "list":
		if dryRun {
			return fmt.Errorf("--dry-run is for install only; 'tools common list' changes nothing")
		}
		cli, err := resolve()
		if err != nil {
			return err
		}
		return runToolsCommonList(cli, jsonOut)
	case "install":
		cli, err := resolve()
		if err != nil {
			return err
		}
		return runToolsCommonInstall(cli, jsonOut, dryRun)
	case "-h", "--help", "help":
		fmt.Fprintf(os.Stdout, toolsCommonUsage, active.Name)
		return nil
	default:
		return fmt.Errorf("unknown tools common action %q (want list or install); see '%s tools common -h'", action, active.Name)
	}
}

// commonTools picks the common set out of a tool response, in catalog order.
func commonTools(all []tools.ToolInfo) []tools.ToolInfo {
	out := make([]tools.ToolInfo, 0, len(all))
	for _, t := range all {
		if tools.IsCommonTool(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func toolNames(list []tools.ToolInfo) []string {
	names := make([]string, len(list))
	for i, t := range list {
		names[i] = t.Name
	}
	return names
}

func missingTools(list []tools.ToolInfo) []tools.ToolInfo {
	var missing []tools.ToolInfo
	for _, t := range list {
		if !t.Installed {
			missing = append(missing, t)
		}
	}
	return missing
}

type toolsListJSON struct {
	OS        string           `json:"os"`
	Common    []tools.ToolInfo `json:"common"`
	Installed int              `json:"installed"`
	Missing   []string         `json:"missing"`
}

func runToolsCommonList(cli *client.Client, jsonOut bool) error {
	resp, err := cli.GetTools()
	if err != nil {
		return err
	}
	common := commonTools(resp.Tools)
	missing := missingTools(common)
	if jsonOut {
		out, err := json.MarshalIndent(toolsListJSON{
			OS: resp.OS, Common: common, Installed: len(common) - len(missing), Missing: toolNames(missing),
		}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(out))
		return nil
	}
	fmt.Printf("common   %d tools on %s\n", len(common), resp.OS)
	for _, t := range common {
		if !t.Installed {
			fmt.Printf("  %-10s %-12s missing\n", t.Name, t.Category)
			continue
		}
		detail := strings.TrimSpace(t.Version)
		if t.Path != "" {
			if detail != "" {
				detail += "  "
			}
			detail += t.Path
		}
		fmt.Printf("  %-10s %-12s installed  %s\n", t.Name, t.Category, detail)
	}
	fmt.Printf("installed %d, missing %d (of %d)\n", len(common)-len(missing), len(missing), len(common))
	if len(missing) > 0 {
		fmt.Printf("run '%s tools common install' to install the missing ones\n", active.Name)
	}
	return nil
}

type toolsInstallJSON struct {
	Missing   []string `json:"missing"`
	Installed []string `json:"installed,omitempty"`
	Satisfied []string `json:"satisfied,omitempty"`
	Failed    []string `json:"failed,omitempty"`
	Skipped   []string `json:"skipped,omitempty"`
}

func runToolsCommonInstall(cli *client.Client, jsonOut, dryRun bool) error {
	resp, err := cli.GetTools()
	if err != nil {
		return err
	}
	common := commonTools(resp.Tools)
	missing := missingTools(common)
	if len(missing) == 0 {
		if jsonOut {
			out, _ := json.MarshalIndent(toolsInstallJSON{Missing: []string{}}, "", "  ")
			fmt.Println(string(out))
			return nil
		}
		fmt.Printf("common   0 missing of %d — nothing to install\n", len(common))
		return nil
	}
	if dryRun {
		fmt.Printf("would install %d of %d: %s\n", len(missing), len(common), strings.Join(toolNames(missing), ", "))
		for _, t := range missing {
			steps := t.AutoInstallCmd
			if steps == "" {
				fmt.Printf("  %s  (not auto-installable)\n", t.Name)
				continue
			}
			printToolCommand(t.Name, steps)
		}
		return nil
	}

	// The status is refreshed after every install: a tool can arrive as another
	// one's dependency (npm comes with node), and then it must not be installed
	// again under its own entry.
	status := make(map[string]tools.ToolInfo, len(common))
	for _, t := range common {
		status[t.Name] = t
	}
	total := len(missing)
	var installed, satisfied []string
	var failed, skipped []string
	idx := func(i int) string { return fmt.Sprintf("[%d/%d]", i+1, total) }
	for i, t := range missing {
		cur := status[t.Name]
		if cur.Installed {
			satisfied = append(satisfied, t.Name)
			fmt.Printf("%s %-10s satisfied   (installed with another tool)\n", idx(i), t.Name)
			continue
		}
		if cur.AutoInstallCmd == "" {
			skipped = append(skipped, t.Name)
			fmt.Fprintf(os.Stderr, "warning: %s cannot be installed automatically on this server: %s\n", t.Name, firstLineOf(cur.InstallLinux))
			continue
		}
		fmt.Printf("%s %-10s installing\n", idx(i), t.Name)
		printToolCommand(t.Name, cur.AutoInstallCmd)
		if err := cli.InstallTool(t.Name, func(ev client.ServerStreamEvent) {
			if ev.Type == "log" && ev.Message != "" {
				fmt.Printf("      %s\n", ev.Message)
			}
		}); err != nil {
			failed = append(failed, t.Name)
			fmt.Printf("%s %-10s failed      %s\n", idx(i), t.Name, firstLineOf(err.Error()))
			continue
		}
		if refreshed, rerr := cli.GetTools(); rerr == nil {
			for _, tt := range commonTools(refreshed.Tools) {
				status[tt.Name] = tt
			}
			cur = status[t.Name]
		}
		if !cur.Installed {
			failed = append(failed, t.Name)
			fmt.Printf("%s %-10s failed      install finished but the tool is not on PATH\n", idx(i), t.Name)
			continue
		}
		installed = append(installed, t.Name)
		fmt.Printf("%s %-10s installed   %s\n", idx(i), t.Name, toolDetail(cur))
	}

	if jsonOut {
		out, err := json.MarshalIndent(toolsInstallJSON{
			Missing: toolNames(missing), Installed: installed, Satisfied: satisfied, Failed: failed, Skipped: skipped,
		}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(out))
	} else {
		fmt.Printf("installed %d, satisfied %d, failed %d, skipped %d (of %d missing)\n",
			len(installed), len(satisfied), len(failed), len(skipped), total)
	}
	if len(failed)+len(skipped) > 0 {
		notDone := append(append([]string{}, failed...), skipped...)
		return fmt.Errorf("%d of %d common tools were not installed: %s", len(notDone), total, strings.Join(notDone, ", "))
	}
	return nil
}

// printToolCommand shows the steps of an install script, one `$` line each, so
// a multi-line install (apt-get update, then the package) says what it will do.
func printToolCommand(name, script string) {
	lines := strings.Split(strings.TrimRight(script, "\n"), "\n")
	for i, line := range lines {
		label := name
		if i > 0 {
			label = ""
		}
		fmt.Printf("  %-10s $ %s\n", label, line)
	}
}

// toolDetail is the version and path of an installed tool, one line.
func toolDetail(t tools.ToolInfo) string {
	detail := strings.TrimSpace(t.Version)
	if t.Path != "" {
		if detail != "" {
			detail += "  "
		}
		detail += t.Path
	}
	return detail
}
