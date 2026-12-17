package pod

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
	"github.com/xhd2015/ai-critic/server/toolinfo"
	toolspkg "github.com/xhd2015/ai-critic/server/tools"
)

// versionPattern bounds what a spec may ask for: "19", "1.19", "1.19.13" — never
// a URL, never a path.
var versionPattern = regexp.MustCompile(`^\d+(\.\d+){0,2}$`)

// toolchainNames are the toolchains a user block may name.
var toolchainNames = map[string]bool{"go": true, "node": true}

// ToolchainUserReq is one user's desired toolchains and user-scoped packages.
type ToolchainUserReq struct {
	Name       string            `json:"name"`
	Toolchains map[string]string `json:"toolchains,omitempty"`
	Packages   []string          `json:"packages,omitempty"`
}

// ToolchainRequest asks for toolchains to be looked at, or installed.
type ToolchainRequest struct {
	Apply  bool               `json:"apply"`
	DryRun bool               `json:"dry_run"`
	Users  []ToolchainUserReq `json:"users"`
}

// ToolchainInfo is one toolchain as the server sees it.
type ToolchainInfo struct {
	Tool      string `json:"tool"`
	Requested string `json:"requested,omitempty"`
	Resolved  string `json:"resolved,omitempty"`
	Dir       string `json:"dir"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

// PackageInfo is one user-scoped package as the server sees it.
type PackageInfo struct {
	Name    string `json:"name"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// ToolchainUser is the outcome for one user.
type ToolchainUser struct {
	Name       string          `json:"name"`
	Home       string          `json:"home"`
	Toolchains []ToolchainInfo `json:"toolchains,omitempty"`
	Packages   []PackageInfo   `json:"packages,omitempty"`
}

// ValidateToolchainRequest checks names and version shapes before anything runs.
func ValidateToolchainRequest(req ToolchainRequest) error {
	if len(req.Users) == 0 {
		return fmt.Errorf("no users given")
	}
	for _, u := range req.Users {
		if err := ValidateUserRequest(UserRequest{Name: u.Name}); err != nil {
			return err
		}
		for tool, version := range u.Toolchains {
			if !toolchainNames[tool] {
				return fmt.Errorf("unknown toolchain %q (want go or node)", tool)
			}
			if !versionPattern.MatchString(version) {
				return fmt.Errorf("invalid version %q for %s", version, tool)
			}
		}
		for _, name := range u.Packages {
			if _, ok := toolspkg.LookupUserPackage(name); !ok {
				return fmt.Errorf("%q is not a per-user package", name)
			}
		}
	}
	return nil
}

// RegisterToolchainAPI registers the toolchain endpoint (SSE: downloads and go
// installs take time and are worth watching).
func RegisterToolchainAPI(mux *http.ServeMux) {
	mux.HandleFunc("/api/remote-agent/pod/toolchains/stream", handleToolchains)
}

func handleToolchains(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ToolchainRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid toolchain request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := ValidateToolchainRequest(req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	pw := progress.NewWriter(w)
	if pw == nil {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	emit := func(message string) { _ = pw.EmitLog(message, true) }

	users, err := RunToolchains(req, emit)
	if err != nil {
		_ = pw.EmitError(err.Error())
		return
	}
	failed := 0
	for _, u := range users {
		for _, tc := range u.Toolchains {
			if !tc.OK {
				_ = pw.EmitProgress(progress.Item{ID: u.Name + "/" + tc.Tool, Layer: "toolchain", Name: tc.Tool, Status: "failed", Detail: tc.Error})
			}
			if tc.OK && tc.Resolved != "" && tc.Requested != "" && !strings.HasPrefix(tc.Resolved, tc.Requested) {
				_ = pw.EmitProgress(progress.Item{ID: u.Name + "/" + tc.Tool, Layer: "toolchain", Name: tc.Tool, Status: "failed", Detail: "installed " + tc.Resolved})
			}
			if !tc.OK {
				failed++
			}
		}
		for _, p := range u.Packages {
			if !p.OK {
				failed++
				_ = pw.EmitProgress(progress.Item{ID: u.Name + "/" + p.Name, Layer: "package", Name: p.Name, Status: "failed", Detail: p.Error})
			}
		}
	}
	_ = pw.EmitDone(map[string]any{"document": map[string]any{
		"users": users, "failed": failed, "dry_run": req.DryRun, "applied": req.Apply && !req.DryRun,
	}})
}

// RunToolchains observes (Apply false) or installs (Apply true) the toolchains
// and packages of every user named.
func RunToolchains(req ToolchainRequest, emit func(string)) ([]ToolchainUser, error) {
	if err := ValidateToolchainRequest(req); err != nil {
		return nil, err
	}
	out := make([]ToolchainUser, 0, len(req.Users))
	for _, want := range req.Users {
		u, err := oneUser(want.Name)
		if err != nil {
			return out, err
		}
		cu := ToolchainUser{Name: u.Name, Home: u.Home}

		// A read-only request observes what is there, whatever it asked about: the
		// state is a record of the user, not an answer to a spec.
		if !req.Apply {
			cu.Toolchains = observeToolchains(u)
			cu.Packages = observePackages(u)
			out = append(out, cu)
			continue
		}

		tools := make([]string, 0, len(want.Toolchains))
		for tool := range want.Toolchains {
			tools = append(tools, tool)
		}
		sort.Strings(tools)
		for _, tool := range tools {
			version := want.Toolchains[tool]
			info := ensureToolchain(u, tool, version, !req.DryRun, req.DryRun, emit)
			cu.Toolchains = append(cu.Toolchains, info)
		}
		for _, name := range want.Packages {
			cu.Packages = append(cu.Packages, ensureUserPackage(u, name, want.Toolchains, !req.DryRun, req.DryRun, emit))
		}
		out = append(out, cu)
	}
	return out, nil
}

// observeToolchains lists the toolchains a user already has under ~/toolchains.
func observeToolchains(u toolinfo.User) []ToolchainInfo {
	entries, err := os.ReadDir(filepath.Join(u.Home, "toolchains"))
	if err != nil {
		return nil
	}
	var out []ToolchainInfo
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		tool, version := splitToolchainDir(name)
		if tool == "" {
			continue
		}
		dir := filepath.Join(u.Home, "toolchains", name)
		installed := installedVersion(u, tool, dir)
		if installed == "" {
			// A directory that cannot say what it is: report it so the state is
			// not silently cleaner than the disk.
			out = append(out, ToolchainInfo{Tool: tool, Resolved: version, Dir: dir})
			continue
		}
		out = append(out, ToolchainInfo{Tool: tool, Resolved: installed, Dir: dir, OK: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	return out
}

// splitToolchainDir reads a ~/toolchains entry name: go1.19, node-v24.22.3-linux-x64.
func splitToolchainDir(name string) (tool, version string) {
	switch {
	case strings.HasPrefix(name, "go"):
		return "go", strings.TrimPrefix(name, "go")
	case strings.HasPrefix(name, "node-v"):
		rest := strings.TrimPrefix(name, "node-v")
		if i := strings.Index(rest, "-"); i > 0 {
			rest = rest[:i]
		}
		return "node", rest
	}
	return "", ""
}

// observePackages reports every user-scoped package the catalog knows about.
func observePackages(u toolinfo.User) []PackageInfo {
	var out []PackageInfo
	for _, name := range toolspkg.UserPackages() {
		pkg, ok := toolspkg.LookupUserPackage(name)
		if !ok {
			continue
		}
		env := userGoEnv(u, nil)
		if path, version := packageVersion(u, pkg, env); path != "" {
			out = append(out, PackageInfo{Name: name, Path: path, Version: version, OK: true})
			continue
		}
		out = append(out, PackageInfo{Name: name})
	}
	return out
}

// dirName is where a toolchain lives under ~/toolchains, matching what a
// hand-built toolchain on the pod looks like: go1.19, node-v24.22.3-linux-x64.
func toolchainDir(home, tool, resolved string) string {
	if tool == "go" {
		parts := strings.Split(resolved, ".")
		if len(parts) >= 2 {
			return filepath.Join(home, "toolchains", "go"+parts[0]+"."+parts[1])
		}
		return filepath.Join(home, "toolchains", "go"+resolved)
	}
	return filepath.Join(home, "toolchains", fmt.Sprintf("node-v%s-%s-%s", resolved, goos(), nodeArch()))
}

// ensureToolchain checks one toolchain and installs it when asked. A dry run
// says what it would install without touching anything.
func ensureToolchain(u toolinfo.User, tool, version string, apply, dryRun bool, emit func(string)) ToolchainInfo {
	info := ToolchainInfo{Tool: tool, Requested: version}
	resolved, err := resolveVersion(tool, version)
	if err != nil {
		info.Error = err.Error()
		emit(fmt.Sprintf("toolchain %s: %s %s: %v", u.Name, tool, version, err))
		return info
	}
	info.Resolved = resolved
	info.Dir = toolchainDir(u.Home, tool, resolved)

	// Any release in the requested series that is already on disk satisfies the
	// spec: asking for "24" does not mean chasing each new 24.x every apply.
	if existing, ok := installedInSeries(u, tool, version); ok {
		info.OK = true
		info.Dir = existing.Dir
		info.Resolved = existing.Resolved
		emit(fmt.Sprintf("toolchain %s %s %s — already installed (%s)", u.Name, tool, version, info.Dir))
		return info
	}
	if dryRun {
		info.OK = true
		emit(fmt.Sprintf("toolchain %s %s %s — would install %s (%s)", u.Name, tool, version, resolved, info.Dir))
		return info
	}
	if !apply {
		info.Error = "not installed"
		emit(fmt.Sprintf("toolchain %s %s %s — missing", u.Name, tool, version))
		return info
	}
	emit(fmt.Sprintf("toolchain %s %s %s — installing %s", u.Name, tool, version, resolved))
	if err := installToolchain(u, tool, resolved, info.Dir); err != nil {
		info.Error = err.Error()
		emit(fmt.Sprintf("toolchain %s %s %s — failed: %v", u.Name, tool, version, err))
		return info
	}
	info.OK = true
	emit(fmt.Sprintf("toolchain %s %s %s — installed (%s)", u.Name, tool, version, info.Dir))
	return info
}

// installedInSeries looks through the user's toolchains directory for a release of
// the tool that matches the requested version (exact or series).
func installedInSeries(u toolinfo.User, tool, version string) (ToolchainInfo, bool) {
	for _, tc := range observeToolchains(u) {
		if tc.Tool == tool && tc.OK && versionMatches(tc.Resolved, version) {
			return tc, true
		}
	}
	return ToolchainInfo{}, false
}

// versionMatches reports whether an installed version satisfies a spec version:
// a series ("1" or "1.19") matches any release in it, an exact one only itself.
func versionMatches(installed, want string) bool {
	return installed == want || strings.HasPrefix(installed, want+".")
}

// installedVersion reads what a toolchain directory holds.
func installedVersion(u toolinfo.User, tool, dir string) string {
	bin := filepath.Join(dir, "bin", tool)
	if tool == "node" {
		bin = filepath.Join(dir, "bin", "node")
	}
	if _, err := os.Stat(bin); err != nil {
		return ""
	}
	out, err := runAsUser(u, nil, bin, "--version")
	if err != nil {
		if tool == "go" {
			out, err = runAsUser(u, nil, bin, "version")
		}
		if err != nil {
			return ""
		}
	}
	return parseToolVersion(tool, out)
}

var versionNumber = regexp.MustCompile(`(\d+\.\d+(?:\.\d+)?)`)

// parseToolVersion pulls a version out of `go version` / `node -v` output.
func parseToolVersion(tool, out string) string {
	out = strings.TrimSpace(out)
	if tool == "node" {
		out = strings.TrimPrefix(out, "v")
	}
	if m := versionNumber.FindStringSubmatch(out); len(m) > 1 {
		return m[1]
	}
	return ""
}

// resolveVersion turns a spec version into the concrete release to download.
func resolveVersion(tool, version string) (string, error) {
	switch tool {
	case "go":
		return resolveGoVersion(version)
	case "node":
		return resolveNodeVersion(version)
	}
	return "", fmt.Errorf("unknown toolchain %q", tool)
}

// resolveGoVersion asks go.dev for the releases and picks the highest one in
// the requested series.
func resolveGoVersion(version string) (string, error) {
	body, err := httpGet("https://go.dev/dl/?mode=json&include=all", 15*time.Second)
	if err != nil {
		return "", fmt.Errorf("look up go releases: %w", err)
	}
	var releases []struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &releases); err != nil {
		return "", fmt.Errorf("parse go releases: %w", err)
	}
	var candidates []string
	for _, r := range releases {
		v := strings.TrimPrefix(r.Version, "go")
		if v == version || strings.HasPrefix(v, version+".") {
			candidates = append(candidates, v)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no go release matches %q", version)
	}
	return highestVersion(candidates), nil
}

// resolveNodeVersion asks nodejs.org for the releases and picks the highest one
// in the requested series.
func resolveNodeVersion(version string) (string, error) {
	body, err := httpGet("https://nodejs.org/dist/index.json", 15*time.Second)
	if err != nil {
		return "", fmt.Errorf("look up node releases: %w", err)
	}
	var releases []struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &releases); err != nil {
		return "", fmt.Errorf("parse node releases: %w", err)
	}
	var candidates []string
	for _, r := range releases {
		v := strings.TrimPrefix(r.Version, "v")
		if strings.HasPrefix(v, version+".") || v == version {
			candidates = append(candidates, v)
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("no node release matches %q", version)
	}
	return highestVersion(candidates), nil
}

// highestVersion picks the highest of a list of dotted versions.
func highestVersion(versions []string) string {
	best := ""
	for _, v := range versions {
		if best == "" || compareVersions(v, best) > 0 {
			best = v
		}
	}
	return best
}

func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var ai, bi int
		if i < len(as) {
			ai, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bi, _ = strconv.Atoi(bs[i])
		}
		if ai != bi {
			if ai < bi {
				return -1
			}
			return 1
		}
	}
	return 0
}

// installToolchain downloads one toolchain tarball and unpacks it under the
// user's home, as that user.
func installToolchain(u toolinfo.User, tool, version, dir string) error {
	var url, strip string
	switch tool {
	case "go":
		url = fmt.Sprintf("https://go.dev/dl/go%s.%s-%s.tar.gz", version, goos(), goarch())
		strip = "--strip-components=1"
	case "node":
		url = fmt.Sprintf("https://nodejs.org/dist/v%s/node-v%s-%s-%s.tar.xz", version, version, goos(), nodeArch())
		strip = "--strip-components=1"
	default:
		return fmt.Errorf("unknown toolchain %q", tool)
	}
	parent := filepath.Dir(dir)
	if err := mkdirAsUser(u, parent); err != nil {
		return err
	}
	tmp := dir + ".incoming.tar"
	script := fmt.Sprintf(
		"set -e\nrm -rf %[1]s.tmp %[2]s\ncurl -fsSL %[3]s -o %[2]s\nmkdir -p %[1]s.tmp\ntar -xf %[2]s %[4]s -C %[1]s.tmp\nrm -f %[2]s\nrm -rf %[1]s.mv && ( [ -e %[1]s ] && mv %[1]s %[1]s.mv || true )\nmv %[1]s.tmp %[1]s\nrm -rf %[1]s.mv\n",
		shellQuote(dir), shellQuote(tmp), shellQuote(url), strip)
	if out, err := runAsUser(u, nil, "bash", "-c", script); err != nil {
		return fmt.Errorf("install %s %s: %v: %s", tool, version, err, firstLine(out))
	}
	return nil
}

// ensureUserPackage checks (and installs) a per-user package: a `go install`
// module with the user's own toolchain, or the catalog's script as that user.
func ensureUserPackage(u toolinfo.User, name string, toolchains map[string]string, apply, dryRun bool, emit func(string)) PackageInfo {
	pkg, ok := toolspkg.LookupUserPackage(name)
	if !ok {
		return PackageInfo{Name: name, Error: "not a per-user package"}
	}
	info := PackageInfo{Name: name}

	env := userGoEnv(u, toolchains)
	if path, version := packageVersion(u, pkg, env); path != "" {
		info.Path, info.Version, info.OK = path, version, true
		emit(fmt.Sprintf("package   %s %s — already installed (%s)", u.Name, name, path))
		return info
	}
	if dryRun {
		info.OK = true
		emit(fmt.Sprintf("package   %s %s — would install", u.Name, name))
		return info
	}
	if !apply {
		info.Error = "not installed"
		emit(fmt.Sprintf("package   %s %s — missing", u.Name, name))
		return info
	}
	emit(fmt.Sprintf("package   %s %s — installing", u.Name, name))
	var err error
	if pkg.GoInstall != "" {
		var out string
		out, err = runAsUser(u, env, "go", "install", pkg.GoInstall)
		if err != nil {
			info.Error = fmt.Sprintf("%v: %s", err, firstLine(out))
		}
	} else if len(pkg.Script) > 0 {
		var out string
		out, err = runAsUser(u, env, "bash", "-c", strings.Join(pkg.Script, "\n"))
		if err != nil {
			info.Error = fmt.Sprintf("%v: %s", err, firstLine(out))
		}
	} else {
		info.Error = "no install step for this OS"
	}
	if info.Error != "" {
		emit(fmt.Sprintf("package   %s %s — failed: %s", u.Name, name, firstLine(info.Error)))
		return info
	}
	if path, version := packageVersion(u, pkg, env); path != "" {
		info.Path, info.Version, info.OK = path, version, true
		emit(fmt.Sprintf("package   %s %s — installed (%s)", u.Name, name, path))
		return info
	}
	info.Error = "install finished but the binary is not on the login PATH"
	emit(fmt.Sprintf("package   %s %s — failed: %s", u.Name, name, info.Error))
	return info
}

// userGoEnv is the environment the user's own go toolchain needs: GOROOT of the
// requested go toolchain and a PATH with the toolchains and the user's bins.
func userGoEnv(u toolinfo.User, toolchains map[string]string) []string {
	path := strings.Join([]string{
		filepath.Join(u.Home, ".local", "bin"),
		filepath.Join(u.Home, "go", "bin"),
		filepath.Join(u.Home, ".bun", "bin"),
	}, ":") + ":" + os.Getenv("PATH")
	env := []string{"HOME=" + u.Home, "PATH=" + path}
	if version, ok := toolchains["go"]; ok && version != "" {
		resolved := version
		if r, err := resolveVersion("go", version); err == nil {
			resolved = r
		}
		dir := toolchainDir(u.Home, "go", resolved)
		env = append(env, "GOROOT="+dir, "PATH="+filepath.Join(dir, "bin")+":"+path)
	}
	return env
}

// packageVersion answers where a user-scoped package is and what version it is.
func packageVersion(u toolinfo.User, pkg toolspkg.UserPackage, env []string) (path, version string) {
	// No login shell here: the environment handed in is the one under test.
	out, err := runAsUser(u, env, "bash", "-c", "command -v "+shellQuote(pkg.Name))
	if err != nil {
		return "", ""
	}
	path = strings.TrimSpace(out)
	if path == "" {
		return "", ""
	}
	version = ""
	if verOut, err := runAsUser(u, env, "bash", "-c", pkg.Name+" --version 2>/dev/null || "+pkg.Name+" version 2>/dev/null"); err == nil {
		version = firstLine(verOut)
	}
	return path, version
}

// mkdirAsUser creates a directory owned by the user.
func mkdirAsUser(u toolinfo.User, dir string) error {
	var missing []string
	for p := filepath.Clean(dir); ; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			break
		}
		missing = append(missing, p)
		if next := filepath.Dir(p); next == p {
			break
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if os.Getuid() == 0 {
		for _, p := range missing {
			_ = os.Chown(p, u.UID, u.GID)
		}
	}
	return nil
}

// runAsUser runs one command with the user's identity and environment.
func runAsUser(u toolinfo.User, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = u.Home
	if env == nil {
		env = []string{
			"HOME=" + u.Home,
			"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"USER=" + u.Name,
			"LOGNAME=" + u.Name,
			"LANG=C",
		}
	}
	cmd.Env = env
	if os.Getuid() == 0 && u.UID != 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: uint32(u.UID), Gid: uint32(u.GID)},
		}
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// httpGet fetches one URL with a timeout.
func httpGet(url string, timeout time.Duration) ([]byte, error) {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

// goos and goarch name the platform the download URLs use. Go's arch names are
// not the ones nodejs.org uses (amd64 → x64).
func goos() string   { return runtime.GOOS }
func goarch() string { return runtime.GOARCH }

// nodeArch is the architecture token nodejs.org puts in its tarball names.
func nodeArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "386":
		return "x86"
	case "arm":
		return "armv7l"
	}
	return runtime.GOARCH
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
