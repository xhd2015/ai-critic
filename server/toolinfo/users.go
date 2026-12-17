package toolinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// PathDir is one directory on a user's effective PATH, with where it came from:
// knowing the origin is what makes the inventory usable after a machine reset.
type PathDir struct {
	Dir  string `json:"dir"`
	From string `json:"from"`
}

// User is one scope of the inventory.
type User struct {
	Name  string `json:"user"`
	UID   int    `json:"uid"`
	GID   int    `json:"gid"`
	Home  string `json:"home"`
	Shell string `json:"shell"`
}

// basePath is what every login on this image starts with.
const basePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// homePathDirs are the per-user install locations a toolchain usually lands in.
var homePathDirs = []string{
	"bin",
	".local/bin",
	"go/bin",
	".npm-global/bin",
	".cargo/bin",
	"node/bin",
}

// passwdUsers parses /etc/passwd into users. UID 0 is included; the caller
// decides which ones to probe.
func passwdUsers(data []byte) []User {
	var out []User
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 7 {
			continue
		}
		uid, err := strconv.Atoi(fields[2])
		if err != nil {
			continue
		}
		gid, _ := strconv.Atoi(fields[3])
		out = append(out, User{Name: fields[0], UID: uid, GID: gid, Home: fields[5], Shell: fields[6]})
	}
	return out
}

// resolveUsers picks the scopes to probe: the named ones, or every non-system
// user with an existing home, or just the caller.
func resolveUsers(all bool, names []string) ([]User, error) {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return nil, fmt.Errorf("read /etc/passwd: %w", err)
	}
	users := passwdUsers(data)
	byName := make(map[string]User, len(users))
	for _, u := range users {
		byName[u.Name] = u
	}

	if len(names) > 0 {
		var out []User
		for _, name := range names {
			u, ok := byName[name]
			if !ok {
				return nil, fmt.Errorf("no user %q on this machine", name)
			}
			out = append(out, u)
		}
		return out, nil
	}

	if !all {
		return []User{currentUser(users)}, nil
	}

	var out []User
	for _, u := range users {
		// System accounts (daemons, nobody) carry no toolchain and their shells
		// are nologin; they would only add noise. Root is a real user here: on a
		// pod its home often holds a toolchain.
		if (u.UID != 0 && u.UID < 1000) || isNoLogin(u.Shell) {
			continue
		}
		if fi, err := os.Stat(u.Home); err != nil || !fi.IsDir() {
			continue
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out, nil
}

func isNoLogin(shell string) bool {
	switch filepath.Base(shell) {
	case "nologin", "false", "sync", "shutdown", "halt":
		return true
	}
	return false
}

// currentUser is the user the server runs as, or root when that cannot be told.
func currentUser(users []User) User {
	uid := os.Getuid()
	for _, u := range users {
		if u.UID == uid {
			return u
		}
	}
	home, _ := os.UserHomeDir()
	name := os.Getenv("USER")
	if name == "" {
		name = "root"
	}
	return User{Name: name, UID: uid, GID: os.Getgid(), Home: home, Shell: os.Getenv("SHELL")}
}

var pathAssignment = regexp.MustCompile(`(?m)^\s*(?:export\s+)?PATH\s*=\s*"?([^"\n]*)"?`)

// buildPath assembles a user's PATH without running a shell: the base path, the
// directories tools are conventionally installed into under their home, and the
// directories their rc files put on PATH. Nothing is executed, so a hostile rc
// file cannot run anything either.
func buildPath(home string) []PathDir {
	var out []PathDir
	seen := map[string]bool{}
	add := func(dir, from string) {
		if dir == "" || seen[dir] {
			return
		}
		seen[dir] = true
		out = append(out, PathDir{Dir: dir, From: from})
	}
	for _, dir := range strings.Split(basePath, ":") {
		add(dir, "base")
	}
	if home != "" {
		for _, rel := range homePathDirs {
			full := filepath.Join(home, rel)
			if fi, err := os.Stat(full); err == nil && fi.IsDir() {
				add(full, "home-bin")
			}
		}
		if matches, _ := filepath.Glob(filepath.Join(home, "toolchains", "*", "bin")); len(matches) > 0 {
			sort.Strings(matches)
			for _, dir := range matches {
				add(dir, "toolchains")
			}
		}
	}
	for _, file := range append([]string{"/etc/environment"}, rcFiles(home)...) {
		for _, dir := range pathFromFile(file, home) {
			add(dir, "profile:"+filepath.Base(file))
		}
	}
	return out
}

func rcFiles(home string) []string {
	if home == "" {
		return nil
	}
	var out []string
	for _, rel := range []string{".profile", ".bash_profile", ".bashrc", ".zshrc"} {
		full := filepath.Join(home, rel)
		if _, err := os.Stat(full); err == nil {
			out = append(out, full)
		}
	}
	return out
}

// pathFromFile extracts the directories a file assigns to PATH, expanding the
// forms that appear in practice ($HOME, ${HOME}, ~) and dropping the ones that
// cannot be resolved without a shell ($PATH, $FOO).
func pathFromFile(file, home string) []string {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var out []string
	for _, m := range pathAssignment.FindAllStringSubmatch(string(data), -1) {
		value := m[1]
		value = strings.ReplaceAll(value, "${HOME}", home)
		value = strings.ReplaceAll(value, "$HOME", home)
		for _, dir := range strings.Split(value, ":") {
			dir = strings.TrimSpace(dir)
			if dir == "" || strings.Contains(dir, "$") {
				continue
			}
			if strings.HasPrefix(dir, "~/") {
				dir = filepath.Join(home, dir[2:])
			}
			if !filepath.IsAbs(dir) {
				continue
			}
			out = append(out, dir)
		}
	}
	return out
}

// pathString is the PATH value to hand a probed process.
func pathString(dirs []PathDir) string {
	parts := make([]string, 0, len(dirs))
	for _, d := range dirs {
		parts = append(parts, d.Dir)
	}
	return strings.Join(parts, ":")
}

// LookupUsers resolves the users named, or (names empty) the same set the tool
// inventory reports when it is asked for all users. Exported so other server
// features resolve a user exactly the way the inventory does.
func LookupUsers(names []string) ([]User, error) {
	return resolveUsers(len(names) == 0, names)
}

// HomeEntries are the per-user install locations under a home directory.
func HomeEntries() []string {
	return append([]string(nil), homePathDirs...)
}
