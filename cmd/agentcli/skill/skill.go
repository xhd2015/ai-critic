package skill

import (
	"embed"
	"fmt"
	"strings"

	"github.com/xhd2015/skills/skillcmd"
)

// skillRoot is the root SKILL.md served by `remote-agent skill --show`.
//
// SSOT: this directory. After edits, mirror SKILL.md and topics to
// $AI/skills/remote-agent (downstream copy). TestSkillIndexMatchesTree
// guards index↔tree consistency.
//
//go:embed SKILL.md
var skillRoot string

// Nested topics: path "upload" → upload/TOPIC.md (Shape 3).
// SSOT: this directory; mirror <topic>/TOPIC.md to $AI/skills/remote-agent
// after edits.
//
// The gitp2p topic is the mirror-checkout workflow: its commands carry the
// __CLI__ placeholder (see render.go), so the same text serves remote-agent,
// an alias wrapper (devpod-agent), a tunnel peer or an embedder (devnet), and
// `skill --install` writes it as the standalone <cli>-gitp2p-workflow skill.
//
//go:embed config
//go:embed alias
//go:embed exec
//go:embed upload
//go:embed download
//go:embed edit
//go:embed service
//go:embed cron
//go:embed seal
//go:embed git
//go:embed gitp2p
//go:embed server
//go:embed request
//go:embed proxy
//go:embed port
//go:embed grok
//go:embed install
//go:embed deploy-service
//go:embed initialize-new-server
//go:embed go
//go:embed cloudflare-proxy
//go:embed cloudflared
var skillTree embed.FS

const skillName = "remote-agent"

const skillUsage = "remote-agent skill --install"

// extraSkillHelp documents the two flags this host adds to the skill surface.
const extraSkillHelp = `
gitp2p topic options (before or after the command):
  --cli PREFIX        CLI written into the topic's commands (default: the alias
                      wrapper that invoked this command, else remote-agent)
  --skill-name NAME   name of the standalone workflow skill that --install
                      writes beside remote-agent (default: <prefix>-gitp2p-workflow)
`

// Options is the invocation context the CLI prefix is derived from.
type Options struct {
	// AliasBinary is the wrapper name that invoked this command (devpod-agent),
	// empty when remote-agent itself was called (devpod-agent skill … arrives
	// as `remote-agent --alias devpod skill …`).
	AliasBinary string
}

// Handle runs remote-agent skill (--show / --install / --list).
// Legacy word subcommands show|install|list|topics are accepted as aliases.
func Handle(args []string) error {
	return HandleWith(Options{}, args)
}

// HandleWith runs remote-agent skill with the invocation context opts.
func HandleWith(opts Options, args []string) error {
	cli, skillNameFlag, args, err := extractRenderArgs(args)
	if err != nil {
		return err
	}
	prefix := resolveCLIPrefix(opts, cli)

	host := &skillcmd.SingleSkill{
		Name:        skillName,
		RootContent: skillRoot,
		TreeFS:      renderFS{base: skillTree, cli: prefix},
		Usage:       skillUsage,
		Help:        skillcmd.DefaultSingleSkillHelp(skillUsage, skillName) + extraSkillHelp,
	}
	normalized := normalizeSkillArgs(args)
	if err := host.Handle(normalized); err != nil {
		return err
	}
	if !installsSkill(normalized) {
		return nil
	}
	// --install writes the workflow a second time, as a standalone skill agents
	// discover by name beside remote-agent: <cli>-gitp2p-workflow/SKILL.md.
	return installWorkflowSkill(prefix, skillNameFlag, stripTopicArg(normalized))
}

// resolveCLIPrefix picks the CLI the topic's commands are written in: an
// explicit --cli wins, then the alias wrapper that invoked us (devpod-agent),
// then the binary's own name.
func resolveCLIPrefix(opts Options, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if opts.AliasBinary != "" {
		return opts.AliasBinary
	}
	return DefaultCLIPrefix
}

// extractRenderArgs removes --cli and --skill-name (both "--flag value" and
// "--flag=value") from args.
func extractRenderArgs(args []string) (cli, skillNameFlag string, rest []string, err error) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, ok := strings.Cut(arg, "=")
		if !ok {
			name = arg
		}
		if name != "--cli" && name != "--skill-name" {
			rest = append(rest, arg)
			continue
		}
		if !ok {
			if i+1 >= len(args) || args[i+1] == "" {
				return "", "", nil, fmt.Errorf("%s needs a value", name)
			}
			i++
			value = args[i]
		}
		if value == "" {
			return "", "", nil, fmt.Errorf("%s needs a value", name)
		}
		if name == "--cli" {
			cli = value
		} else {
			skillNameFlag = value
		}
	}
	if skillNameFlag != "" && !skillNamePattern.MatchString(skillNameFlag) {
		return "", "", nil, fmt.Errorf("--skill-name %q: want letters, digits, dot, underscore or dash", skillNameFlag)
	}
	return cli, skillNameFlag, rest, nil
}

// installsSkill reports whether the normalized args ask for --install (and not
// for help: `--install --help` prints usage and writes nothing).
func installsSkill(args []string) bool {
	install, help := false, false
	for _, a := range args {
		switch a {
		case "--install":
			install = true
		case "-h", "--help":
			help = true
		}
	}
	return install && !help
}

// stripTopicArg drops a leading known topic token (`skill gitp2p --install …`),
// which the install destination parser would otherwise read as a directory.
func stripTopicArg(args []string) []string {
	topics, err := skillcmd.ListTreeTopics(skillTree)
	if err != nil {
		return args
	}
	known := make(map[string]struct{}, len(topics))
	for _, t := range topics {
		known[t] = struct{}{}
	}
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if _, ok := known[strings.Trim(a, "/")]; !ok {
			break
		}
		out := make([]string, 0, len(args)-1)
		out = append(out, args[:i]...)
		out = append(out, args[i+1:]...)
		return out
	}
	return args
}

// installWorkflowSkill writes the standalone gitp2p workflow skill, named
// <prefix>-gitp2p-workflow (or --skill-name), with the same install options.
func installWorkflowSkill(prefix, explicitName string, installArgs []string) error {
	name := explicitName
	if name == "" {
		name = WorkflowSkillName(prefix)
	}
	content, err := RenderWorkflowSkill(name, prefix)
	if err != nil {
		return err
	}
	return (&skillcmd.SingleSkill{
		Name:        name,
		RootContent: content,
		Usage:       "remote-agent skill --install",
	}).Handle(installArgs)
}

func normalizeSkillArgs(args []string) []string {
	if len(args) == 0 {
		return []string{"--help"}
	}
	switch args[0] {
	case "show":
		return append([]string{"--show"}, args[1:]...)
	case "install":
		return append([]string{"--install"}, args[1:]...)
	case "list", "topics":
		return append([]string{"--list"}, args[1:]...)
	default:
		return args
	}
}
