package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestShowTopicRendersDefaultCLI proves the gitp2p topic writes the binary's
// own name when no alias wrapper and no --cli say otherwise, and never surfaces
// the placeholder.
func TestShowTopicRendersDefaultCLI(t *testing.T) {
	stdout, err := captureStdout(t, func() error {
		return Handle([]string{"--show", "gitp2p"})
	})
	if err != nil {
		t.Fatalf("Handle(--show gitp2p): %v", err)
	}
	if strings.Contains(stdout, CLIPlaceholder) {
		t.Fatalf("placeholder %s left in the output:\n%s", CLIPlaceholder, stdout)
	}
	for _, want := range []string{
		"remote-agent gitp2p mirror --user modern-go",
		"remote-agent gitp2p status --user modern-go",
		"name: remote-agent/gitp2p",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("--show gitp2p missing %q; got:\n%s", want, stdout)
		}
	}
}

// TestShowTopicAliasBinaryPrefix proves a wrapper invocation (`devpod-agent
// skill …` arrives as `remote-agent --alias devpod skill …`) writes the wrapper
// name into the commands.
func TestShowTopicAliasBinaryPrefix(t *testing.T) {
	stdout, err := captureStdout(t, func() error {
		return HandleWith(Options{AliasBinary: "devpod-agent"}, []string{"--show", "gitp2p"})
	})
	if err != nil {
		t.Fatalf("HandleWith(alias): %v", err)
	}
	if strings.Contains(stdout, CLIPlaceholder) {
		t.Fatalf("placeholder left in the output:\n%s", stdout)
	}
	if !strings.Contains(stdout, "devpod-agent gitp2p mirror --user modern-go") {
		t.Fatalf("alias prefix not applied; got:\n%s", stdout)
	}
	if strings.Contains(stdout, "remote-agent gitp2p mirror") {
		t.Fatalf("alias prefix must replace the default; got:\n%s", stdout)
	}
}

// TestShowTopicCLIFlag proves --cli wins over the alias and works in both flag
// orders and the --flag=value form.
func TestShowTopicCLIFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--show", "gitp2p", "--cli", "devnet work.dev remote-agent"},
		{"--cli", "devnet work.dev remote-agent", "show", "gitp2p"},
		{"--show", "gitp2p", "--cli=devnet work.dev remote-agent"},
	} {
		stdout, err := captureStdout(t, func() error {
			return HandleWith(Options{AliasBinary: "devpod-agent"}, args)
		})
		if err != nil {
			t.Fatalf("HandleWith(%v): %v", args, err)
		}
		if !strings.Contains(stdout, "devnet work.dev remote-agent gitp2p mirror --user modern-go") {
			t.Fatalf("HandleWith(%v): --cli not applied; got:\n%s", args, stdout)
		}
	}
}

// TestCLIFlagNeedsValue rejects a missing or empty --cli instead of printing a
// document that still carries the placeholder.
func TestCLIFlagNeedsValue(t *testing.T) {
	for _, args := range [][]string{
		{"--show", "gitp2p", "--cli"},
		{"--show", "gitp2p", "--cli="},
		{"--show", "gitp2p", "--skill-name"},
	} {
		if err := Handle(args); err == nil {
			t.Fatalf("Handle(%v): want an error, got nil", args)
		}
	}
}

// TestSkillListIncludesGitp2p keeps the new topic discoverable.
func TestSkillListIncludesGitp2p(t *testing.T) {
	stdout, err := captureStdout(t, func() error {
		return Handle([]string{"--list"})
	})
	if err != nil {
		t.Fatalf("Handle(--list): %v", err)
	}
	for _, line := range strings.Split(stdout, "\n") {
		if strings.TrimSpace(line) == "gitp2p" {
			return
		}
	}
	t.Fatalf("--list does not include gitp2p; got:\n%s", stdout)
}

// TestInstallWritesWorkflowSkill proves --install writes the standalone skill
// beside remote-agent, named for the invoking CLI and rendered in its prefix.
func TestInstallWritesWorkflowSkill(t *testing.T) {
	tests := []struct {
		name   string
		opts   Options
		args   []string
		want   string
		prefix string
	}{
		{name: "binary", args: []string{"--install", "--codex"}, want: "remote-agent-gitp2p-workflow", prefix: "remote-agent"},
		{name: "alias", opts: Options{AliasBinary: "devpod-agent"}, args: []string{"--install", "--codex"}, want: "devpod-agent-gitp2p-workflow", prefix: "devpod-agent"},
		{name: "skill-name", args: []string{"--install", "--codex", "--skill-name", "devnet-gitp2p-workflow"}, want: "devnet-gitp2p-workflow", prefix: "remote-agent"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			prevWD, err := os.Getwd()
			if err != nil {
				t.Fatalf("getwd: %v", err)
			}
			defer func() {
				if chdirErr := os.Chdir(prevWD); chdirErr != nil {
					t.Fatalf("restore cwd: %v", chdirErr)
				}
			}()
			if err := os.Chdir(tmpDir); err != nil {
				t.Fatalf("chdir tempdir: %v", err)
			}

			if err := HandleWith(tc.opts, tc.args); err != nil {
				t.Fatalf("HandleWith(%v): %v", tc.args, err)
			}
			standalone := filepath.Join(tmpDir, ".codex", "skills", tc.want, "SKILL.md")
			content, err := os.ReadFile(standalone)
			if err != nil {
				t.Fatalf("standalone skill not installed at %s: %v", standalone, err)
			}
			text := string(content)
			if !strings.Contains(text, "name: "+tc.want+"\n") {
				t.Fatalf("standalone frontmatter missing name %q:\n%s", tc.want, text)
			}
			if !strings.Contains(text, "Slash: /"+tc.want+".") {
				t.Fatalf("standalone description missing the Slash line:\n%s", text)
			}
			if !strings.Contains(text, tc.prefix+" gitp2p mirror --user modern-go") {
				t.Fatalf("standalone commands not rendered with %q:\n%s", tc.prefix, text)
			}
			if strings.Contains(text, CLIPlaceholder) {
				t.Fatalf("standalone skill still carries the placeholder:\n%s", text)
			}
			topicFile := filepath.Join(tmpDir, ".codex", "skills", "remote-agent", "gitp2p", "TOPIC.md")
			if _, err := os.Stat(topicFile); err != nil {
				t.Fatalf("the topic copy should stay under remote-agent: %v", err)
			}
		})
	}
}

// TestInstallsSkillSkipsHelp keeps `--install --help` (usage only) from also
// writing the workflow skill. skillcmd itself answers help via os.Exit, so the
// predicate is checked directly.
func TestInstallsSkillSkipsHelp(t *testing.T) {
	if installsSkill([]string{"--install", "--codex"}) != true {
		t.Fatal("--install should install the workflow skill")
	}
	for _, args := range [][]string{
		{"--install", "--help"},
		{"--install", "-h"},
		{"--show", "gitp2p"},
	} {
		if installsSkill(args) {
			t.Fatalf("installsSkill(%v) = true, want false", args)
		}
	}
}

// TestRenderTopicBody drops the frontmatter so a host can embed the workflow in
// a skill document of its own (devnet).
func TestRenderTopicBody(t *testing.T) {
	body, err := RenderTopicBody("gitp2p", "devnet work.dev remote-agent")
	if err != nil {
		t.Fatalf("RenderTopicBody: %v", err)
	}
	if strings.HasPrefix(body, "---") {
		t.Fatalf("body should not start with frontmatter:\n%s", body)
	}
	if !strings.Contains(body, "devnet work.dev remote-agent gitp2p mirror --user modern-go") {
		t.Fatalf("body not rendered with the given prefix:\n%s", body)
	}
	if strings.Contains(body, CLIPlaceholder) {
		t.Fatalf("body carries the placeholder:\n%s", body)
	}
}

// TestWorkflowSkillName keeps the directory name a plain identifier when the
// prefix is a multi-word embedder command.
func TestWorkflowSkillName(t *testing.T) {
	tests := map[string]string{
		"":                               "remote-agent-gitp2p-workflow",
		"remote-agent":                   "remote-agent-gitp2p-workflow",
		"devpod-agent":                   "devpod-agent-gitp2p-workflow",
		"devnet work.dev remote-agent":   "devnet-work.dev-remote-agent-gitp2p-workflow",
		"  devnet   work.dev   remote-a": "devnet-work.dev-remote-a-gitp2p-workflow",
	}
	for cli, want := range tests {
		if got := WorkflowSkillName(cli); got != want {
			t.Errorf("WorkflowSkillName(%q) = %q, want %q", cli, got, want)
		}
	}
}
