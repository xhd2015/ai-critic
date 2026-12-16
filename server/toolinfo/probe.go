package toolinfo

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// probeTimeout bounds one external command: a tool that hangs on --version must
// not hang the inventory.
const probeTimeout = 3 * time.Second

// Tool is one entry of the inventory.
type Tool struct {
	Name       string      `json:"name"`
	Path       string      `json:"path"`
	Version    string      `json:"version,omitempty"`
	Manager    string      `json:"manager,omitempty"` // rpm | dpkg | tarball | toolchain | ""
	Package    string      `json:"package,omitempty"` // package name-version when a manager owns it
	GOROOT     string      `json:"goroot,omitempty"`
	GOPATH     string      `json:"gopath,omitempty"`
	Env        []string    `json:"env,omitempty"` // "KEY=value" pairs worth restoring
	Duplicates []Duplicate `json:"duplicates,omitempty"`
	Error      string      `json:"error,omitempty"`
}

// Duplicate is another copy of the same binary further down the PATH.
type Duplicate struct {
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
	Manager string `json:"manager,omitempty"`
	Package string `json:"package,omitempty"`
}

// toolSpec says how to ask one program who it is.
type toolSpec struct {
	name string
	args []string
	// pattern picks the version out of the command's output. The first match
	// wins; a nil pattern falls back to the first version-looking token.
	pattern *regexp.Regexp
	// env are extra environment variables to read for this tool (go only).
	envKeys []string
}

func rx(p string) *regexp.Regexp { return regexp.MustCompile(p) }

// toolSpecs is the fixed inventory. It is deliberately a constant: the point is
// a comparable, restorable list, not everything that happens to be installed.
var toolSpecs = []toolSpec{
	{name: "git", args: []string{"--version"}, pattern: rx(`git version (\S+)`)},
	{name: "go", args: []string{"version"}, pattern: rx(`go version (\S+)`),
		envKeys: []string{"GOROOT", "GOPATH", "GOFLAGS", "GOMODCACHE", "GOCACHE", "GOTOOLCHAIN"}},
	{name: "node", args: []string{"--version"}, pattern: rx(`v(\d+\.\d+\.\d+)`)},
	{name: "npm", args: []string{"--version"}, pattern: rx(`(\d+\.\d+\.\d+)`)},
	{name: "python3", args: []string{"--version"}, pattern: rx(`Python (\d+\.\d+\.\d+)`)},
	{name: "pip3", args: []string{"--version"}, pattern: rx(`pip (\d+\.\d+(?:\.\d+)?)`)},
	{name: "java", args: []string{"-version"}, pattern: rx(`(?:openjdk|java) version "?([\w._]+)"?`)},
	{name: "mvn", args: []string{"-v"}, pattern: rx(`Apache Maven (\d+\.\d+\.\d+)`)},
	{name: "gradle", args: []string{"--version"}, pattern: rx(`Gradle (\d+\.\d+(?:\.\d+)?)`)},
	{name: "docker", args: []string{"--version"}, pattern: rx(`Docker version ([^,\s]+)`)},
	{name: "make", args: []string{"--version"}, pattern: rx(`GNU Make (\d+\.\d+(?:\.\d+)?)`)},
	{name: "gcc", args: []string{"--version"}, pattern: rx(`gcc (?:\([^)]*\) )?(\d+\.\d+\.\d+)`)},
	{name: "curl", args: []string{"--version"}, pattern: rx(`curl (\d+\.\d+\.\d+)`)},
	{name: "jq", args: []string{"--version"}, pattern: rx(`jq-(\d+\.\d+(?:\.\d+)?)`)},
	{name: "sqlite3", args: []string{"--version"}, pattern: rx(`(\d+\.\d+\.\d+)`)},
	{name: "protoc", args: []string{"--version"}, pattern: rx(`libprotoc (\d+\.\d+\.\d+)`)},
	{name: "kubectl", args: []string{"version", "--client"}, pattern: rx(`v(\d+\.\d+\.\d+)`)},
	{name: "golangci-lint", args: []string{"--version"}, pattern: rx(`version v?(\d+\.\d+\.\d+)`)},
	{name: "dlv", args: []string{"version"}, pattern: rx(`Version: (\d+\.\d+\.\d+)`)},
	{name: "tmux", args: []string{"-V"}, pattern: rx(`tmux (\S+)`)},
	{name: "vim", args: []string{"--version"}, pattern: rx(`VIM - Vi IMproved (\d+\.\d+)`)},
	{name: "rsync", args: []string{"--version"}, pattern: rx(`version (\d+\.\d+\.\d+)`)},
	{name: "openssl", args: []string{"version"}, pattern: rx(`OpenSSL (\S+)`)},
}

var genericVersion = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?`)

// parseVersion picks the version out of a tool's version output.
func parseVersion(out string, spec toolSpec) string {
	if spec.pattern != nil {
		if m := spec.pattern.FindStringSubmatch(out); m != nil {
			return strings.TrimSpace(m[1])
		}
	}
	return genericVersion.FindString(out)
}

// lookupTool returns every copy of name on dirs, in PATH order (the first one is
// the one a shell would run).
func lookupTool(dirs []PathDir, name string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range dirs {
		full := filepath.Join(d.Dir, name)
		fi, err := os.Stat(full)
		if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
			continue
		}
		resolved, err := filepath.EvalSymlinks(full)
		if err != nil {
			resolved = full
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		out = append(out, full)
	}
	return out
}

// probeEnv is the environment a probed command runs with: the user's identity
// and their PATH, nothing inherited from the server.
func probeEnv(u User, dirs []PathDir) []string {
	env := []string{
		"HOME=" + u.Home,
		"PATH=" + pathString(dirs),
		"USER=" + u.Name,
		"LOGNAME=" + u.Name,
		"LANG=C",
		"LC_ALL=C",
	}
	if u.Shell != "" {
		env = append(env, "SHELL="+u.Shell)
	}
	return env
}

// runProbe executes one command as the user, bounded by probeTimeout.
func runProbe(ctx context.Context, u User, env []string, path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.Dir = u.Home
	cmd = withUserCredential(cmd, u)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("timeout after %s", probeTimeout)
	}
	return string(out), err
}

// probeTool builds one inventory entry, including where else the binary lives
// and which package owns each copy.
func probeTool(ctx context.Context, u User, dirs []PathDir, env []string, spec toolSpec) Tool {
	tool := Tool{Name: spec.name}
	paths := lookupTool(dirs, spec.name)
	if len(paths) == 0 {
		return Tool{Name: spec.name}
	}
	tool.Path = paths[0]
	out, err := runProbe(ctx, u, env, tool.Path, spec.args...)
	tool.Version = parseVersion(out, spec)
	if tool.Version == "" && err != nil {
		// "installed but does not answer --version" is worth saying: it is how a
		// broken toolchain shows up after a machine was rebuilt.
		tool.Error = firstLine(err.Error())
	}
	tool.Manager, tool.Package = packageOwner(ctx, u, env, tool.Path)

	if len(spec.envKeys) > 0 {
		tool.GOROOT, tool.GOPATH, tool.Env = probeGoEnv(ctx, u, env, tool.Path, spec.envKeys)
	}
	for _, dup := range paths[1:] {
		d := Duplicate{Path: dup}
		if out, err := runProbe(ctx, u, env, dup, spec.args...); err == nil || out != "" {
			d.Version = parseVersion(out, spec)
		}
		d.Manager, d.Package = packageOwner(ctx, u, env, dup)
		tool.Duplicates = append(tool.Duplicates, d)
	}
	return tool
}

// probeGoEnv reads the go environment: GOROOT/GOPATH are promoted to their own
// fields because restoring a Go toolchain needs them, the rest travel as is.
func probeGoEnv(ctx context.Context, u User, env []string, path string, keys []string) (goroot, gopath string, rest []string) {
	out, err := runProbe(ctx, u, env, path, "env")
	if err != nil && strings.TrimSpace(out) == "" {
		return "", "", nil
	}
	values := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		// `go env` quotes values that contain spaces or special characters.
		values[key] = strings.Trim(value, `"'`)
	}
	goroot, gopath = values["GOROOT"], values["GOPATH"]
	for _, key := range keys {
		if key == "GOROOT" || key == "GOPATH" {
			continue
		}
		if v := values[key]; v != "" {
			rest = append(rest, key+"="+v)
		}
	}
	return goroot, gopath, rest
}

// packageOwner asks the system package manager which package installed a path,
// which is what makes the inventory actionable after a reset (dnf install …).
func packageOwner(ctx context.Context, u User, env []string, path string) (manager, pkg string) {
	if rpm, err := exec.LookPath("rpm"); err == nil {
		if out, err := runProbe(ctx, u, env, rpm, "-qf", path); err == nil {
			if line := firstLine(out); line != "" && !strings.Contains(line, "not owned") {
				// rpm -qf answers with name-version-release.arch: everything the
				// restore needs to pin the same build.
				return "rpm", line
			}
		}
	}
	if dpkg, err := exec.LookPath("dpkg"); err == nil {
		if out, err := runProbe(ctx, u, env, dpkg, "-S", path); err == nil {
			name := strings.TrimSpace(strings.SplitN(firstLine(out), ":", 2)[0])
			if name != "" {
				if query, err := exec.LookPath("dpkg-query"); err == nil {
					if ver, err := runProbe(ctx, u, env, query, "-W", "-f=${Version}", name); err == nil {
						if v := strings.TrimSpace(ver); v != "" {
							return "dpkg", name + "=" + v
						}
					}
				}
				return "dpkg", name
			}
		}
	}
	switch {
	case strings.HasPrefix(path, "/usr/local/"):
		return "tarball", ""
	case u.Home != "" && strings.HasPrefix(path, u.Home+"/"):
		return "toolchain", ""
	}
	return "", ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
