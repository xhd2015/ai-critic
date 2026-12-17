package pod

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/xhd2015/ai-critic/server/toolinfo"
)

// EnvKeys are the variables a profile request may set and a probe reports: the
// ones a toolchain needs, not the whole environment.
var EnvKeys = []string{"GOROOT", "GOPATH", "GOBIN", "GOFLAGS", "GOTOOLCHAIN", "GOMODCACHE", "GOCACHE"}

const (
	probeTimeout = 5 * time.Second
	// blockBegin and blockEnd fence the lines this server owns. Nothing outside
	// them is ever rewritten.
	blockBegin = "# ----- BEGIN work.dev env -----"
	blockEnd   = "# ----- END work.dev env -----"
)

// ProfileRequest asks for the login environment of some users, and optionally
// for the spec's differences to be written into their shell profiles. It carries
// no command text: the server decides what runs and what is written.
type ProfileRequest struct {
	Apply  bool             `json:"apply"`
	DryRun bool             `json:"dry_run"`
	Users  []ProfileUserReq `json:"users,omitempty"`
}

// ProfileUserReq is one user's desired environment. "~/" stands for that user's
// own home, so the same spec works for any user.
type ProfileUserReq struct {
	Name string            `json:"name"`
	Env  map[string]string `json:"env,omitempty"`
	Path []string          `json:"path,omitempty"`
}

// ProfileUser is what the probe found, and what changed for this user.
type ProfileUser struct {
	Name       string            `json:"name"`
	UserID     int               `json:"uid"`
	Home       string            `json:"home"`
	Shell      string            `json:"shell"`
	ProbeShell string            `json:"probe_shell,omitempty"`
	ProbeOK    bool              `json:"probe_ok"`
	ProbeMS    int64             `json:"probe_ms,omitempty"`
	ProbeError string            `json:"probe_error,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Path       []string          `json:"path,omitempty"`
	// LocalBin is what ~/.local/bin holds: the place a command built by `install`
	// lands, so the state can say whether a spec's install is present.
	LocalBin     []string `json:"local_bin,omitempty"`
	MissingEnv   []string `json:"missing_env,omitempty"`
	MissingPath  []string `json:"missing_path,omitempty"`
	Patched      []string `json:"patched,omitempty"`
	Effective    bool     `json:"effective"`
	StillMissing []string `json:"still_missing,omitempty"`
}

// ValidateProfileRequest checks the shape of a request before anything runs.
func ValidateProfileRequest(req ProfileRequest) error {
	if len(req.Users) == 0 {
		return fmt.Errorf("no users given")
	}
	for _, u := range req.Users {
		if err := ValidateUserRequest(UserRequest{Name: u.Name}); err != nil {
			return err
		}
		for k := range u.Env {
			if !validEnvKey(k) {
				return fmt.Errorf("env key %q is not one of %s", k, strings.Join(EnvKeys, ", "))
			}
		}
	}
	return nil
}

func validEnvKey(key string) bool {
	for _, k := range EnvKeys {
		if k == key {
			return true
		}
	}
	return false
}

// RunProfile probes every user's login environment and, when asked, writes the
// differences into their shell profiles and probes again.
func RunProfile(req ProfileRequest, emit func(string)) ([]ProfileUser, error) {
	if err := ValidateProfileRequest(req); err != nil {
		return nil, err
	}
	out := make([]ProfileUser, 0, len(req.Users))
	for _, want := range req.Users {
		u, err := oneUser(want.Name)
		if err != nil {
			return out, err
		}
		pu := ProfileUser{Name: u.Name, UserID: u.UID, Home: u.Home, Shell: u.Shell}

		started := time.Now()
		envs, shell, err := probeLoginEnv(u)
		pu.ProbeMS = time.Since(started).Milliseconds()
		pu.ProbeShell = shell
		if err != nil {
			pu.ProbeError = err.Error()
			emit(fmt.Sprintf("profile   %s: the login shell could not be probed: %v", u.Name, err))
			out = append(out, pu)
			continue
		}
		pu.ProbeOK = true
		pu.Env, pu.Path = splitEnv(envs)
		pu.LocalBin = localBinEntries(u.Home)
		emit(fmt.Sprintf("profile   %s: %s login shell, %d env key(s), %d PATH dir(s)",
			u.Name, shell, len(pu.Env), len(pu.Path)))

		if !req.Apply {
			pu.Effective = true
			out = append(out, pu)
			continue
		}

		pu.MissingEnv, pu.MissingPath = diffProfile(u.Home, want, pu.Env, pu.Path)
		if len(pu.MissingEnv) == 0 && len(pu.MissingPath) == 0 {
			pu.Effective = true
			emit(fmt.Sprintf("profile   %s: the login shell already matches the spec", u.Name))
			out = append(out, pu)
			continue
		}
		emit(fmt.Sprintf("profile   %s: %d env key(s) and %d PATH dir(s) missing",
			u.Name, len(pu.MissingEnv), len(pu.MissingPath)))

		if req.DryRun {
			for _, k := range pu.MissingEnv {
				emit(fmt.Sprintf("profile   %s: would set %s", u.Name, k))
			}
			for _, d := range pu.MissingPath {
				emit(fmt.Sprintf("profile   %s: would add %s to PATH", u.Name, d))
			}
			pu.Effective = true
			out = append(out, pu)
			continue
		}

		patched, err := writeBlock(u, want, pu.MissingEnv, pu.MissingPath, emit)
		pu.Patched = patched
		if err != nil {
			pu.ProbeError = err.Error()
			emit(fmt.Sprintf("profile   %s: %v", u.Name, err))
			out = append(out, pu)
			continue
		}

		// The point of patching is a login shell that matches: probe again and say
		// what still does not, rather than assuming the write took effect.
		envs, shell, err = probeLoginEnv(u)
		if err != nil {
			pu.ProbeError = err.Error()
			emit(fmt.Sprintf("profile   %s: re-probe failed: %v", u.Name, err))
			out = append(out, pu)
			continue
		}
		env, dirs := splitEnv(envs)
		missingEnv, missingPath := diffProfile(u.Home, want, env, dirs)
		pu.Env, pu.Path = env, dirs
		pu.ProbeShell = shell
		for _, k := range missingEnv {
			pu.StillMissing = append(pu.StillMissing, "env "+k)
		}
		for _, d := range missingPath {
			pu.StillMissing = append(pu.StillMissing, "path "+d)
		}
		pu.Effective = len(pu.StillMissing) == 0
		if pu.Effective {
			emit(fmt.Sprintf("profile   %s: the login shell now matches the spec", u.Name))
		} else {
			emit(fmt.Sprintf("profile   %s: still missing after patching %s: %s",
				u.Name, strings.Join(patched, ", "), strings.Join(pu.StillMissing, ", ")))
		}
		out = append(out, pu)
	}
	return out, nil
}

// oneUser resolves one account the same way the tool inventory does.
func oneUser(name string) (toolinfo.User, error) {
	users, err := toolinfo.LookupUsers([]string{name})
	if err != nil {
		return toolinfo.User{}, err
	}
	if len(users) != 1 {
		return toolinfo.User{}, fmt.Errorf("no user %q on this machine", name)
	}
	return users[0], nil
}

// probeLoginEnv runs an interactive login shell as the user and dumps its
// environment. A login shell is the only way to see what the user's rc files
// really produce — reading them would mean re-implementing shell semantics.
func probeLoginEnv(u toolinfo.User) (envs []string, shell string, err error) {
	shell = "bash"
	switch filepath.Base(u.Shell) {
	case "zsh":
		shell = "zsh"
	case "bash", "sh":
		shell = "bash"
	}
	if _, lookErr := exec.LookPath(shell); lookErr != nil {
		return nil, shell, fmt.Errorf("no %s on this machine", shell)
	}

	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-lic", "env -0")
	// A login shell needs a home and a PATH to start from; everything else it
	// builds itself from the user's own rc files.
	cmd.Env = []string{
		"HOME=" + u.Home,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"USER=" + u.Name,
		"LOGNAME=" + u.Name,
		"SHELL=" + u.Shell,
		"LANG=C",
	}
	cmd.Dir = u.Home
	cmd.Stdin = nil // /dev/null: an interactive shell must not read ours
	if os.Getuid() == 0 && u.UID != 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: uint32(u.UID), Gid: uint32(u.GID)},
			Setsid:     true,
		}
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	// A login shell of a half-configured account complains on stderr (no job
	// control, missing rc); that is not a failure of the probe.
	_ = cmd.Run()
	if ctx.Err() != nil {
		return nil, shell, fmt.Errorf("the login shell did not answer within %s", probeTimeout)
	}
	return parseEnvNul(stdout.String()), shell, nil
}

// parseEnvNul splits an `env -0` dump.
func parseEnvNul(stdout string) []string {
	var out []string
	for _, record := range strings.Split(stdout, "\x00") {
		if record != "" {
			out = append(out, record)
		}
	}
	return out
}

// localBinEntries lists the executables in a user's ~/.local/bin.
func localBinEntries(home string) []string {
	entries, err := os.ReadDir(filepath.Join(home, ".local", "bin"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// splitEnv narrows an environment dump to the keys a profile cares about, plus
// the ordered PATH directories.
func splitEnv(envs []string) (map[string]string, []string) {
	values := make(map[string]string, len(envs))
	var path []string
	for _, e := range envs {
		key, value, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if key == "PATH" {
			for _, dir := range strings.Split(value, ":") {
				if dir = strings.TrimSpace(dir); dir != "" {
					path = append(path, dir)
				}
			}
			continue
		}
		if validEnvKey(key) && value != "" {
			values[key] = value
		}
	}
	return values, path
}

// diffProfile compares the spec with what the login shell produced. Spec values
// are expanded from "~" to the user's home first, so a spec is portable.
func diffProfile(home string, want ProfileUserReq, env map[string]string, path []string) (missingEnv, missingPath []string) {
	for _, key := range sortedKeys(want.Env) {
		expected := ExpandHome(want.Env[key], home)
		if strings.TrimSpace(expected) == "" {
			continue
		}
		if env[key] != expected {
			missingEnv = append(missingEnv, key)
		}
	}
	present := make(map[string]bool, len(path))
	for _, dir := range path {
		present[dir] = true
	}
	for _, dir := range want.Path {
		expanded := ExpandHome(dir, home)
		if strings.TrimSpace(expanded) == "" || present[expanded] {
			continue
		}
		missingPath = append(missingPath, dir)
	}
	return missingEnv, missingPath
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ExpandHome turns "~/x" into <home>/x; any other value is left alone.
func ExpandHome(value, home string) string {
	value = strings.TrimSpace(value)
	if value == "~" {
		return home
	}
	if strings.HasPrefix(value, "~/") {
		return filepath.Join(home, value[2:])
	}
	return value
}

// rcTargets are the files the block goes into. The first group is created when
// missing (that is what a fresh account needs); the second is only patched when
// it already exists, so a distribution template is not duplicated.
var (
	rcCreate    = []string{".bash_profile", ".bashrc", ".zshrc"}
	rcIfPresent = []string{".profile", ".zprofile"}
)

// writeBlock puts the missing keys and directories into the user's rc files, in
// a block this server owns, as that user.
func writeBlock(u toolinfo.User, want ProfileUserReq, missingEnv, missingPath []string, emit func(string)) ([]string, error) {
	block := renderBlock(u.Home, want, missingEnv, missingPath)
	var patched []string
	for _, rel := range rcCreate {
		path := filepath.Join(u.Home, rel)
		action, err := patchFile(path, block, true, u)
		if err != nil {
			return patched, fmt.Errorf("%s: %w", rel, err)
		}
		if action != "unchanged" && action != "skipped" {
			patched = append(patched, path)
			emit(fmt.Sprintf("profile   %s: %s %s", u.Name, action, rel))
		}
	}
	for _, rel := range rcIfPresent {
		path := filepath.Join(u.Home, rel)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		action, err := patchFile(path, block, false, u)
		if err != nil {
			return patched, fmt.Errorf("%s: %w", rel, err)
		}
		if action != "unchanged" && action != "skipped" {
			patched = append(patched, path)
			emit(fmt.Sprintf("profile   %s: %s %s", u.Name, action, rel))
		}
	}
	if len(patched) == 0 {
		emit(fmt.Sprintf("profile   %s: the block is already in place", u.Name))
	}
	return patched, nil
}

// renderBlock writes the block body: the spec's variables, then the PATH line.
// Existing variables are not repeated — only what was missing is added.
func renderBlock(home string, want ProfileUserReq, missingEnv, missingPath []string) string {
	var lines []string
	lines = append(lines, blockBegin)
	for _, key := range missingEnv {
		lines = append(lines, fmt.Sprintf("export %s=%s", key, blockValue(ExpandHome(want.Env[key], home), home)))
	}
	if len(missingPath) > 0 {
		// Inside double quotes so "$PATH" still expands; every character that
		// would otherwise be interpreted is escaped.
		dirs := make([]string, 0, len(missingPath))
		for _, dir := range missingPath {
			dirs = append(dirs, homePrefix(ExpandHome(dir, home), home))
		}
		lines = append(lines, `export PATH="`+strings.Join(dirs, ":")+`:$PATH"`)
	}
	lines = append(lines, blockEnd)
	return strings.Join(lines, "\n") + "\n"
}

// blockValue renders one value for the block: a path under the user's home is
// written as "$HOME/…" (double-quoted, so it expands), anything else single
// quoted. The block then survives a home directory that moves.
func blockValue(value, home string) string {
	if rest, ok := strings.CutPrefix(value, home+"/"); ok {
		return `"$HOME/` + doubleQuoteSafe(rest) + `"`
	}
	if value == home {
		return `"$HOME"`
	}
	return shellQuote(value)
}

// homePrefix is blockValue without the surrounding quotes, for the PATH list.
func homePrefix(value, home string) string {
	if rest, ok := strings.CutPrefix(value, home+"/"); ok {
		return `$HOME/` + doubleQuoteSafe(rest)
	}
	if value == home {
		return `$HOME`
	}
	return doubleQuoteSafe(value)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// doubleQuoteSafe escapes what a double-quoted shell string reads specially, so
// a directory name cannot introduce a command or an expansion of its own.
func doubleQuoteSafe(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")
	return replacer.Replace(value)
}

// patchFile applies the block to one file: created when missing and allowed,
// replaced when a block is already there, appended otherwise.
func patchFile(path, block string, create bool, u toolinfo.User) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", err
		}
		if !create {
			return "skipped", nil
		}
		if err := writeAsUser(path, []byte(block), 0o644, u); err != nil {
			return "", err
		}
		return "created", nil
	}
	content := string(data)
	updated, action := applyBlock(content, block)
	if action == "unchanged" {
		return action, nil
	}
	if err := writeAsUser(path, []byte(updated), 0o644, u); err != nil {
		return "", err
	}
	return action, nil
}

// applyBlock replaces our block in content, or appends one. A file that already
// holds our block keeps every other line as it was.
func applyBlock(content, block string) (string, string) {
	begin := strings.Index(content, blockBegin)
	if begin < 0 {
		if !strings.HasSuffix(content, "\n") && content != "" {
			content += "\n"
		}
		return content + block, "appended"
	}
	endRel := strings.Index(content[begin:], blockEnd)
	if endRel < 0 {
		// A block without its end marker: leave it alone rather than guess where
		// our lines stop.
		return content, "unchanged"
	}
	end := begin + endRel + len(blockEnd)
	rest := content[end:]
	if !strings.HasPrefix(rest, "\n") {
		rest = "\n" + rest
	}
	existing := content[begin:end] + "\n"
	if existing == block {
		return content, "unchanged"
	}
	return content[:begin] + block + strings.TrimPrefix(rest, "\n"), "replaced"
}

// writeAsUser writes a file as the account that owns it, so a root-owned rc file
// is never left behind in a user's home.
func writeAsUser(path string, data []byte, mode os.FileMode, u toolinfo.User) error {
	tmp := path + ".work.dev.tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if os.Getuid() == 0 {
		if err := os.Chown(tmp, u.UID, u.GID); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
