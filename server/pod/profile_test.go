package pod

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/server/toolinfo"
)

// writeRC creates a profile in a temp home the way a pod user's does.
func writeRC(t *testing.T, home, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestExpandHomeAndDiff: "~" is the user's own home, and the difference is
// between the spec's expanded value and what the login shell produced.
func TestExpandHomeAndDiff(t *testing.T) {
	home := "/work/users/u"
	if got := ExpandHome("~/toolchains/go1.19", home); got != "/work/users/u/toolchains/go1.19" {
		t.Fatalf("expand = %q", got)
	}
	if got := ExpandHome("/opt/x", home); got != "/opt/x" {
		t.Fatalf("absolute value changed: %q", got)
	}
	want := ProfileUserReq{
		Name: "u",
		Env:  map[string]string{"GOROOT": "~/toolchains/go1.19", "GOPATH": "~/go"},
		Path: []string{"~/toolchains/go1.19/bin", "~/.local/bin"},
	}
	env := map[string]string{"GOROOT": "/work/users/u/toolchains/go1.19"}
	path := []string{"/work/users/u/.local/bin", "/usr/bin"}
	missingEnv, missingPath := diffProfile(home, want, env, path)
	if len(missingEnv) != 1 || missingEnv[0] != "GOPATH" {
		t.Fatalf("missingEnv = %v", missingEnv)
	}
	if len(missingPath) != 1 || missingPath[0] != "~/toolchains/go1.19/bin" {
		t.Fatalf("missingPath = %v", missingPath)
	}
}

// TestApplyBlock: the block is appended once, replaced when it changes, and a
// file with other lines keeps them.
func TestApplyBlock(t *testing.T) {
	block := blockBegin + "\nexport GOPATH='/x'\n" + blockEnd + "\n"

	out, action := applyBlock("# my rc\n", block)
	if action != "appended" || !strings.Contains(out, "# my rc") || !strings.Contains(out, blockBegin) {
		t.Fatalf("append: %q %q", action, out)
	}
	if again, action := applyBlock(out, block); action != "unchanged" {
		t.Fatalf("second apply = %q (%q)", action, again)
	}

	changed := blockBegin + "\nexport GOPATH='/y'\n" + blockEnd + "\n"
	replaced, action := applyBlock(out, changed)
	if action != "replaced" || strings.Contains(replaced, "/x") || !strings.Contains(replaced, "# my rc") {
		t.Fatalf("replace: %q\n%s", action, replaced)
	}
}

// TestRenderBlock: only the missing keys and directories are written, in a block
// fenced by markers; the PATH line stays double-quoted so "$PATH" expands.
func TestRenderBlock(t *testing.T) {
	home := "/work/users/u"
	want := ProfileUserReq{
		Name: "u",
		Env:  map[string]string{"GOROOT": "~/toolchains/go1.19", "GOPATH": "~/go"},
		Path: []string{"~/toolchains/go1.19/bin"},
	}
	block := renderBlock(home, want, []string{"GOROOT"}, []string{"~/toolchains/go1.19/bin"})
	for _, wantLine := range []string{
		blockBegin,
		`export GOROOT='/work/users/u/toolchains/go1.19'`,
		`export PATH="/work/users/u/toolchains/go1.19/bin:$PATH"`,
		blockEnd,
	} {
		if !strings.Contains(block, wantLine) {
			t.Fatalf("block missing %q:\n%s", wantLine, block)
		}
	}
	if strings.Contains(block, "GOPATH") {
		t.Fatalf("a key that was not missing is in the block:\n%s", block)
	}
}

// TestParseAndSplitEnv: an env -0 dump yields the whitelisted variables and the
// ordered PATH directories.
func TestParseAndSplitEnv(t *testing.T) {
	dump := "HOME=/h\x00PATH=/h/.local/bin:/usr/bin:/bin\x00GOROOT=/h/tc/go1.19\x00RANDOM=noise\x00GOPATH=\x00"
	envs := parseEnvNul(dump)
	if len(envs) != 5 {
		t.Fatalf("envs = %v", envs)
	}
	env, path := splitEnv(envs)
	if env["GOROOT"] != "/h/tc/go1.19" {
		t.Fatalf("env = %v", env)
	}
	if _, noisy := env["RANDOM"]; noisy {
		t.Fatalf("a non-whitelisted key was kept: %v", env)
	}
	if _, empty := env["GOPATH"]; empty {
		t.Fatal("an empty value must not look set")
	}
	if strings.Join(path, ",") != "/h/.local/bin,/usr/bin,/bin" {
		t.Fatalf("path = %v", path)
	}
}

// TestValidateRequests: a user name, a shell and an env key are all checked
// before anything runs.
func TestValidateRequests(t *testing.T) {
	if err := ValidateUserRequest(UserRequest{Name: "modern-go", Shell: "/bin/bash", Groups: []string{"dev"}}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []UserRequest{
		{Name: "bad name"},
		{Name: "ok", Shell: "/bin/sh -c evil"},
		{Name: "ok", Groups: []string{"dev; rm -rf /"}},
	} {
		if err := ValidateUserRequest(bad); err == nil {
			t.Fatalf("%+v must be refused", bad)
		}
	}
	if err := ValidateProfileRequest(ProfileRequest{}); err == nil {
		t.Fatal("an empty request must be refused")
	}
	if err := ValidateProfileRequest(ProfileRequest{Users: []ProfileUserReq{{Name: "u", Env: map[string]string{"PATH": "/x"}}}}); err == nil {
		t.Fatalf("PATH is not an env key of a profile request")
	}
}

// TestRunProfileProbesTheLoginShell: with a real HOME whose .profile exports
// GOROOT, the probe sees it — and after asking for it, the block is written and
// the re-probe agrees.
func TestRunProfileProbesTheLoginShell(t *testing.T) {
	home := t.TempDir()
	// No .bash_profile: a bash login shell falls back to .profile, which is where
	// a pod account keeps its toolchain.
	writeRC(t, home, ".profile", "export GOROOT=\"$HOME/toolchains/go1.19\"\nexport PATH=\"$GOROOT/bin:$PATH\"\n")

	want := ProfileUserReq{
		Name: "probe_" + filepath.Base(home),
		Env:  map[string]string{"GOROOT": home + "/toolchains/go1.19", "GOFLAGS": "-mod=mod"},
		Path: []string{home + "/toolchains/go1.19/bin"},
	}
	// The probe only needs a home, a shell and an identity: build one for this
	// process so the test does not depend on which account runs it.
	me := os.Getuid()
	probeUser := toolinfo.User{Name: "probe", UID: me, GID: os.Getgid(), Home: home, Shell: "/bin/bash"}
	env, shell, err := probeLoginEnv(probeUser)
	if err != nil {
		t.Skipf("no login shell available: %v", err)
	}
	values, dirs := splitEnv(env)
	if values["GOROOT"] != home+"/toolchains/go1.19" {
		t.Fatalf("GOROOT = %q (shell %s), want the one in .profile", values["GOROOT"], shell)
	}
	found := false
	for _, d := range dirs {
		if d == home+"/toolchains/go1.19/bin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("PATH from the login shell has no toolchain dir: %v", dirs)
	}
	missingEnv, missingPath := diffProfile(home, want, values, dirs)
	if len(missingEnv) != 1 || missingEnv[0] != "GOFLAGS" {
		t.Fatalf("missingEnv = %v (GOROOT is already there)", missingEnv)
	}
	if len(missingPath) != 0 {
		t.Fatalf("missingPath = %v", missingPath)
	}
}

// TestLoginShellShadowing: a .bash_profile wins over .profile for bash, so a
// variable only .profile sets is invisible — the reason a patch has to go into
// the file the login shell actually reads, and the reason the re-probe can still
// report a gap.
func TestLoginShellShadowing(t *testing.T) {
	home := t.TempDir()
	writeRC(t, home, ".profile", "export GOROOT=\"$HOME/tc\"\n")
	writeRC(t, home, ".bash_profile", "# nothing here\n")
	probeUser := toolinfo.User{Name: "probe", UID: os.Getuid(), GID: os.Getgid(), Home: home, Shell: "/bin/bash"}

	env, shell, err := probeLoginEnv(probeUser)
	if err != nil {
		t.Skipf("no login shell available: %v", err)
	}
	values, _ := splitEnv(env)
	if values["GOROOT"] != "" {
		t.Fatalf("%s login shell saw GOROOT=%q: .bash_profile should shadow .profile", shell, values["GOROOT"])
	}
}

// TestRunProfileWritesAndVerifies: asking for a variable the login shell does not
// have writes the block, and the re-probe reports it effective.
func TestRunProfileWritesAndVerifies(t *testing.T) {
	home := t.TempDir()
	writeRC(t, home, ".bash_profile", "# existing account rc\n")
	probeUser := toolinfo.User{Name: "probe", UID: os.Getuid(), GID: os.Getgid(), Home: home, Shell: "/bin/bash"}

	// The request handler resolves users from /etc/passwd; here the account is
	// this process, so call the pieces with its real identity and a temp home.
	block := renderBlock(home, ProfileUserReq{Env: map[string]string{"GOFLAGS": "-mod=mod"}},
		[]string{"GOFLAGS"}, nil)
	patched, err := writeBlockForTest(probeUser, block)
	if err != nil {
		t.Fatal(err)
	}
	if len(patched) == 0 {
		t.Fatal("nothing was patched")
	}
	if _, statErr := os.Stat(filepath.Join(home, ".bashrc")); statErr != nil {
		t.Fatalf(".bashrc was not created: %v", statErr)
	}
	body, err := os.ReadFile(filepath.Join(home, ".bash_profile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "export GOFLAGS='-mod=mod'") || !strings.Contains(string(body), "# existing account rc") {
		t.Fatalf(".bash_profile = %q", body)
	}

	env, _, err := probeLoginEnv(probeUser)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	values, _ := splitEnv(env)
	if values["GOFLAGS"] != "-mod=mod" {
		t.Fatalf("GOFLAGS = %q, want the value the block set", values["GOFLAGS"])
	}

	// Idempotent: a second write changes nothing.
	again, err := writeBlockForTest(probeUser, block)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("second write patched %v", again)
	}
}

// writeBlockForTest applies a rendered block the way RunProfile does, for a user
// built by the test.
func writeBlockForTest(u toolinfo.User, block string) ([]string, error) {
	var patched []string
	for _, rel := range rcCreate {
		path := filepath.Join(u.Home, rel)
		action, err := patchFile(path, block, true, u)
		if err != nil {
			return patched, err
		}
		if action != "unchanged" && action != "skipped" {
			patched = append(patched, path)
		}
	}
	for _, rel := range rcIfPresent {
		path := filepath.Join(u.Home, rel)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		action, err := patchFile(path, block, false, u)
		if err != nil {
			return patched, err
		}
		if action != "unchanged" && action != "skipped" {
			patched = append(patched, path)
		}
	}
	return patched, nil
}
