package agentcli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// showSkillRemote is a Remote with a working callback and a resolver counter.
func showSkillRemote(calls *int, text *string) Remote {
	return Remote{
		OnShowSkill: func() error {
			// Same convention as every other agentcli handler: print to the
			// process stdout, which RunWithWriters has redirected.
			*text = "---\nname: demo\n---\n\n# demo\n"
			fmt.Print(*text)
			return nil
		},
		Resolve: func() (Remote, error) {
			*calls++
			return Remote{Server: "http://127.0.0.1:1", Token: "t"}, nil
		},
	}
}

func TestShowSkillPrintsAndSkipsResolve(t *testing.T) {
	var calls int
	var text string
	var out, errBuf bytes.Buffer

	if err := RunRemote(showSkillRemote(&calls, &text), []string{"--show-skill"}, &out, &errBuf); err != nil {
		t.Fatalf("RunRemote: %v (stderr=%s)", err, errBuf.String())
	}
	if got := out.String(); got != text {
		t.Fatalf("stdout = %q want the callback's text %q", got, text)
	}
	if calls != 0 {
		t.Fatalf("Resolve was called %d times; --show-skill must not touch the transport", calls)
	}
}

func TestShowSkillUnsupportedWhenNoCallback(t *testing.T) {
	var calls int
	var out, errBuf bytes.Buffer
	rc := Remote{Resolve: func() (Remote, error) { calls++; return Remote{}, nil }}

	err := RunRemote(rc, []string{"--show-skill"}, &out, &errBuf)
	if err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("err = %v want a 'not supported' error", err)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout should stay empty, got %q", out.String())
	}
	if calls != 0 {
		t.Fatalf("Resolve must not run for an unsupported --show-skill (calls=%d)", calls)
	}
}

func TestShowSkillRejectsCommand(t *testing.T) {
	var calls int
	var text string
	var out, errBuf bytes.Buffer

	err := RunRemote(showSkillRemote(&calls, &text), []string{"--show-skill", "exec", "--", "id"}, &out, &errBuf)
	if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("err = %v want a 'cannot be combined' error", err)
	}
	if calls != 0 {
		t.Fatalf("transport must not run when the flag is misused (calls=%d)", calls)
	}
}

func TestHelpAdvertisesShowSkillOnlyWhenSupported(t *testing.T) {
	var calls int
	var text string
	var withOut, withoutOut, errBuf bytes.Buffer

	if err := RunRemote(showSkillRemote(&calls, &text), []string{"-h"}, &withOut, &errBuf); err != nil {
		t.Fatalf("help with skill: %v", err)
	}
	if err := RunRemote(Remote{}, []string{"-h"}, &withoutOut, &errBuf); err != nil {
		t.Fatalf("help without skill: %v", err)
	}
	if !strings.Contains(withOut.String(), "--show-skill") {
		t.Fatalf("help should list --show-skill when a skill exists:\n%s", withOut.String())
	}
	if strings.Contains(withoutOut.String(), "--show-skill") {
		t.Fatalf("help must not list --show-skill when the host has no skill:\n%s", withoutOut.String())
	}
	if calls != 0 {
		t.Fatalf("help must not resolve the transport (calls=%d)", calls)
	}
}

// TestResolveClientUsesLazyResolve proves the deferred resolver feeds the client
// (the path every real command takes).
func TestResolveClientUsesLazyResolve(t *testing.T) {
	var calls int
	seededRemote = &Remote{
		Resolve: func() (Remote, error) {
			calls++
			return Remote{Server: "http://127.0.0.1:9", Token: "tok"}, nil
		},
	}
	defer func() { seededRemote = nil }()

	cli, err := resolveClient("", 0, "", false, "")
	if err != nil {
		t.Fatalf("resolveClient: %v", err)
	}
	if calls != 1 {
		t.Fatalf("Resolve calls = %d want 1", calls)
	}
	if cli.Server != "http://127.0.0.1:9" || cli.Token != "tok" {
		t.Fatalf("client = %+v want the resolved server/token", cli)
	}
}
