package skill

import (
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/xhd2015/skills/skillcmd"
)

// CLIPlaceholder is the token the gitp2p topic writes where a command should
// start with the CLI the reader invokes. It is substituted when the topic is
// printed or installed, so no file ever surfaces the literal token.
const CLIPlaceholder = "__CLI__"

// DefaultCLIPrefix is the CLI written into the topic's commands when the
// invocation is neither through an alias wrapper nor given --cli: the binary
// itself is remote-agent.
const DefaultCLIPrefix = "remote-agent"

// standaloneSkillSuffix names the standalone skill that --install writes from
// the gitp2p topic: <cli>-gitp2p-workflow (devpod-agent-gitp2p-workflow).
const standaloneSkillSuffix = "-gitp2p-workflow"

// workflowTopic is the topic the placeholder lives in, and the one whose
// standalone skill --install writes.
const workflowTopic = "gitp2p"

// skillNamePattern matches a skill directory name: a plain, shell-friendly
// identifier.
var skillNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// replaceCLI substitutes every placeholder in content with cli.
func replaceCLI(content, cli string) string {
	if cli == "" {
		cli = DefaultCLIPrefix
	}
	return strings.ReplaceAll(content, CLIPlaceholder, cli)
}

// renderFS serves the embedded skill tree with the placeholder substituted, so
// every skill action (--show, --header, --install) reads the rendered text.
type renderFS struct {
	base fs.FS
	cli  string
}

func (r renderFS) Open(name string) (fs.File, error) {
	f, err := r.base.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if info.IsDir() {
		return f, nil
	}
	data, readErr := io.ReadAll(f)
	f.Close()
	if readErr != nil {
		return nil, readErr
	}
	return &renderFile{info: info, data: []byte(replaceCLI(string(data), r.cli))}, nil
}

func (r renderFS) ReadFile(name string) ([]byte, error) {
	data, err := fs.ReadFile(r.base, name)
	if err != nil {
		return nil, err
	}
	return []byte(replaceCLI(string(data), r.cli)), nil
}

func (r renderFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(r.base, name)
}

// renderFile is one rendered file: its bytes and the original file's metadata.
type renderFile struct {
	info fs.FileInfo
	data []byte
	off  int
}

func (f *renderFile) Stat() (fs.FileInfo, error) { return f.info, nil }

func (f *renderFile) Read(p []byte) (int, error) {
	if f.off >= len(f.data) {
		return 0, io.EOF
	}
	n := copy(p, f.data[f.off:])
	f.off += n
	return n, nil
}

func (f *renderFile) Close() error { return nil }

// RenderTopic returns an embedded topic with every placeholder replaced by cli
// (DefaultCLIPrefix when cli is empty).
func RenderTopic(topic, cli string) (string, error) {
	topic = strings.Trim(topic, "/")
	data, err := fs.ReadFile(skillTree, path.Join(topic, "TOPIC.md"))
	if err != nil {
		return "", fmt.Errorf("unknown topic: %s", topic)
	}
	return replaceCLI(string(data), cli), nil
}

// RenderTopicBody returns a topic's markdown without its YAML frontmatter, for
// a host that embeds the workflow in a skill document of its own (devnet).
func RenderTopicBody(topic, cli string) (string, error) {
	full, err := RenderTopic(topic, cli)
	if err != nil {
		return "", err
	}
	return skillcmd.TrimHeader(full), nil
}

// RenderWorkflowSkill returns a standalone SKILL.md for the gitp2p workflow: its
// own frontmatter (name, description with the Slash line) and the rendered
// topic body.
func RenderWorkflowSkill(name, cli string) (string, error) {
	if name == "" {
		name = WorkflowSkillName(cli)
	}
	if !skillNamePattern.MatchString(name) {
		return "", fmt.Errorf("invalid skill name %q: want letters, digits, dot, underscore or dash", name)
	}
	full, err := RenderTopic(workflowTopic, cli)
	if err != nil {
		return "", err
	}
	header, err := skillcmd.ParseSkillHeader(full)
	if err != nil {
		return "", fmt.Errorf("parse %s frontmatter: %w", workflowTopic, err)
	}
	description := strings.Join(strings.Fields(header.Description+" Slash: /"+name+"."), " ")
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("name: " + name + "\n")
	b.WriteString("description: >-\n")
	for _, line := range wrapWords(description, 78) {
		b.WriteString("  " + line + "\n")
	}
	b.WriteString("---\n\n")
	b.WriteString(skillcmd.TrimHeader(full))
	b.WriteString("\n")
	return b.String(), nil
}

// WorkflowSkillName is the standalone skill name for a CLI prefix:
// <cli>-gitp2p-workflow. A prefix with spaces (an embedder such as devnet)
// folds them to dashes so the name stays a directory name.
func WorkflowSkillName(cli string) string {
	if cli == "" {
		cli = DefaultCLIPrefix
	}
	fields := strings.Fields(cli)
	if len(fields) == 0 {
		fields = []string{DefaultCLIPrefix}
	}
	return strings.Join(fields, "-") + standaloneSkillSuffix
}

// wrapWords folds text into lines of at most width characters at word breaks.
func wrapWords(text string, width int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	lines := []string{words[0]}
	for _, w := range words[1:] {
		last := len(lines) - 1
		if len(lines[last])+1+len(w) <= width {
			lines[last] += " " + w
			continue
		}
		lines = append(lines, w)
	}
	return lines
}
