package toolinfo

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// regexpFor keeps the test cases readable.
func regexpFor(pattern string) *regexp.Regexp { return regexp.MustCompile(pattern) }

// TestParseVersion covers the shapes real tools print: git and go name
// themselves, java writes to stderr with quotes, tmux has a letter suffix.
func TestParseVersion(t *testing.T) {
	cases := []struct {
		tool string
		out  string
		want string
	}{
		{"git", "git version 2.45.2\n", "2.45.2"},
		{"go", "go version go1.25.3 linux/amd64\n", "go1.25.3"},
		{"node", "v20.11.1\n", "20.11.1"},
		{"npm", "10.2.4\n", "10.2.4"},
		{"java", "openjdk version \"17.0.9\" 2023-10-17\nOpenJDK Runtime Environment\n", "17.0.9"},
		{"tmux", "tmux 3.3a\n", "3.3a"},
		{"python3", "Python 3.9.18\n", "3.9.18"},
		{"docker", "Docker version 24.0.7, build afdd53b\n", "24.0.7"},
		{"jq", "jq-1.6\n", "1.6"},
		{"mvn", "Apache Maven 3.9.6 (84904d3)\n", "3.9.6"},
		{"protoc", "libprotoc 25.1\n", "25.1"},
		{"golangci-lint", "golangci-lint has version 1.55.2 built with go1.21.4\n", "1.55.2"},
		{"openssl", "OpenSSL 1.1.1k  FIPS 25 Mar 2021\n", "1.1.1k"},
		{"git", "", ""},
	}
	specs := map[string]toolSpec{}
	for _, spec := range toolSpecs {
		specs[spec.name] = spec
	}
	for _, c := range cases {
		spec, ok := specs[c.tool]
		if !ok {
			t.Fatalf("no spec for %q", c.tool)
		}
		if got := parseVersion(c.out, spec); got != c.want {
			t.Errorf("%s: parseVersion(%q) = %q, want %q", c.tool, c.out, got, c.want)
		}
	}
}

// TestLookupToolFindsEveryCopy: a tarball install ahead of the package manager's
// copy is exactly the case the inventory has to show.
func TestLookupToolFindsEveryCopy(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeExecutable(t, filepath.Join(first, "git"), "#!/bin/sh\necho git version 2.45.2\n")
	writeExecutable(t, filepath.Join(second, "git"), "#!/bin/sh\necho git version 2.30.2\n")

	paths := lookupTool([]PathDir{{Dir: first, From: "base"}, {Dir: second, From: "base"}}, "git")
	if len(paths) != 2 {
		t.Fatalf("paths = %v, want two copies", paths)
	}
	if paths[0] != filepath.Join(first, "git") {
		t.Fatalf("first path = %s, want the PATH-first copy", paths[0])
	}
	if got := lookupTool([]PathDir{{Dir: first, From: "base"}}, "nope"); len(got) != 0 {
		t.Fatalf("a missing tool must yield no paths, got %v", got)
	}
}

// TestProbeToolBuildsInventoryEntry: version, package ownership fallback and the
// duplicate copy are all part of the entry.
func TestProbeToolBuildsInventoryEntry(t *testing.T) {
	home := t.TempDir()
	toolDir := filepath.Join(home, "toolchains", "go1.21", "bin")
	dupDir := t.TempDir()
	if err := os.MkdirAll(toolDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(toolDir, "git"), "#!/bin/sh\necho git version 2.45.2\n")
	writeExecutable(t, filepath.Join(dupDir, "git"), "#!/bin/sh\necho git version 2.30.2\n")

	dirs := []PathDir{{Dir: toolDir, From: "toolchains"}, {Dir: dupDir, From: "base"}}
	user := User{Name: currentUser(nil).Name, UID: os.Getuid(), GID: os.Getgid(), Home: home}

	tool := probeTool(context.Background(), user, dirs, probeEnv(user, dirs), toolSpec{
		name: "git", args: []string{"--version"}, pattern: regexpFor(`git version (\S+)`),
	})
	if tool.Path != filepath.Join(toolDir, "git") {
		t.Fatalf("path = %s", tool.Path)
	}
	if tool.Version != "2.45.2" {
		t.Fatalf("version = %q", tool.Version)
	}
	if len(tool.Duplicates) != 1 || tool.Duplicates[0].Version != "2.30.2" {
		t.Fatalf("duplicates = %+v", tool.Duplicates)
	}
	if tool.Manager != "toolchain" {
		t.Fatalf("a copy under the user's home is a toolchain install; manager = %q", tool.Manager)
	}
	if tool.Duplicates[0].Manager != "" {
		t.Fatalf("a loose temp-dir copy has no owner; duplicate manager = %q", tool.Duplicates[0].Manager)
	}
}

// TestProbeToolReportsAToolThatDoesNotAnswer: installed but broken is worth
// saying, because that is how a rebuilt machine fails.
func TestProbeToolReportsAToolThatDoesNotAnswer(t *testing.T) {
	toolDir := t.TempDir()
	writeExecutable(t, filepath.Join(toolDir, "git"), "#!/bin/sh\nexit 3\n")
	dirs := []PathDir{{Dir: toolDir, From: "base"}}
	user := User{Name: currentUser(nil).Name, UID: os.Getuid(), GID: os.Getgid(), Home: t.TempDir()}

	tool := probeTool(context.Background(), user, dirs, probeEnv(user, dirs), toolSpec{
		name: "git", args: []string{"--version"}, pattern: regexpFor(`git version (\S+)`),
	})
	if tool.Version != "" || tool.Error == "" {
		t.Fatalf("tool = %+v, want no version and an error", tool)
	}
}

// TestParsePasswdAndResolve keeps the scope rules honest: system accounts and
// users without a home are noise.
func TestParsePasswdAndResolve(t *testing.T) {
	users := passwdUsers([]byte(strings.Join([]string{
		"root:x:0:0:root:/root:/bin/bash",
		"daemon:x:2:2:daemon:/sbin:/usr/sbin/nologin",
		"codelens-dev:x:1002:1002::/work/users/codelens-dev:/bin/bash",
		"broken:x:1003:1003::/nonexistent:/bin/bash",
		"# a comment",
		"short:x:1",
	}, "\n")))
	if len(users) != 4 {
		t.Fatalf("users = %+v, want 4 complete lines", users)
	}
	if users[0].Name != "root" || users[0].UID != 0 || users[0].Home != "/root" {
		t.Fatalf("root parsed as %+v", users[0])
	}
	if !isNoLogin("/usr/sbin/nologin") || isNoLogin("/bin/bash") {
		t.Fatal("nologin detection is wrong")
	}
}

// TestBuildPathWithoutAShell: the base path, the home directories that exist and
// the toolchain roots, each with its origin, and nothing executed.
func TestBuildPathWithoutAShell(t *testing.T) {
	home := t.TempDir()
	for _, dir := range []string{"go/bin", ".local/bin", "toolchains/go1.21/bin", "toolchains/go1.22.1/bin"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// An rc file that both exports a path and tries to run something: the parser
	// takes the assignment and executes nothing.
	profile := filepath.Join(home, ".profile")
	if err := os.WriteFile(profile, []byte(
		"# profile\n"+
			"export PATH=$HOME/tools/bin:$PATH\n"+
			"PATH=\"${HOME}/more/bin:/opt/manual/bin\"\n"+
			"touch /tmp/should-not-be-created\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dirs := buildPath(home)
	byDir := map[string]string{}
	for _, d := range dirs {
		byDir[d.Dir] = d.From
	}
	for _, want := range []string{
		"/usr/local/bin",
		filepath.Join(home, "go/bin"),
		filepath.Join(home, ".local/bin"),
		filepath.Join(home, "toolchains/go1.21/bin"),
		filepath.Join(home, "tools/bin"),
		filepath.Join(home, "more/bin"),
		"/opt/manual/bin",
	} {
		if _, ok := byDir[want]; !ok {
			t.Fatalf("PATH is missing %s: %v", want, dirs)
		}
	}
	if byDir[filepath.Join(home, "toolchains/go1.21/bin")] != "toolchains" {
		t.Fatalf("toolchain dir lost its origin: %v", byDir)
	}
	if byDir[filepath.Join(home, "tools/bin")] != "profile:.profile" {
		t.Fatalf("profile dir lost its origin: %v", byDir)
	}
	if _, err := os.Stat("/tmp/should-not-be-created"); err == nil {
		t.Fatal("an rc file was executed")
	}
	// Duplicates collapse: the base path repeats /usr/bin in most images.
	seen := map[string]bool{}
	for _, d := range dirs {
		if seen[d.Dir] {
			t.Fatalf("duplicate dir %s", d.Dir)
		}
		seen[d.Dir] = true
	}
}

// writeExecutable drops a small program a probe can run.
func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}
