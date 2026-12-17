package projectinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRepo builds a checkout with one commit and an origin.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "."},
		{"config", "user.email", "t@e.test"},
		{"config", "user.name", "t"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "-A"},
		{"commit", "-q", "-m", "one"},
		{"remote", "add", "origin", "git@example.test:x/demo.git"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

// TestInfoReportsOriginHeadAndRef: facts, not commands.
func TestInfoReportsOriginHeadAndRef(t *testing.T) {
	dir := gitRepo(t)
	res, err := Info(Request{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if res.Origin != "git@example.test:x/demo.git" {
		t.Fatalf("origin = %q", res.Origin)
	}
	if res.Head == "" {
		t.Fatal("no head")
	}
	if res.RefExists {
		t.Fatal("no ref was asked for")
	}

	res, err = Info(Request{Dir: dir, Ref: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.RefExists {
		t.Fatalf("HEAD should exist: %+v", res)
	}

	res, err = Info(Request{Dir: dir, Ref: "refs/heads/nope"})
	if err != nil {
		t.Fatal(err)
	}
	if res.RefExists {
		t.Fatal("a missing ref must not exist")
	}
}

// TestInfoRefusesWhatItCannotTrust: a relative dir, a missing dir and a ref that
// looks like an option are all refused before git runs.
func TestInfoRefusesWhatItCannotTrust(t *testing.T) {
	dir := gitRepo(t)
	for _, req := range []Request{
		{Dir: "relative/path"},
		{Dir: filepath.Join(dir, "nope")},
		{Dir: dir, Ref: "--upload-pack=touch /tmp/x"},
		{Dir: dir, Ref: "-c core.pager=cat"},
	} {
		if _, err := Info(req); err == nil {
			t.Fatalf("%+v must be refused", req)
		}
	}
	if _, err := Info(Request{Dir: dir, Ref: strings.Repeat("a", 300)}); err == nil {
		t.Fatal("an oversized ref must be refused")
	}
}
