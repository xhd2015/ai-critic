package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/cmd/agentcli/streamcmd"
	installpkg "github.com/xhd2015/ai-critic/server/install"
	podpkg "github.com/xhd2015/ai-critic/server/pod"
	"github.com/xhd2015/ai-critic/server/tools"
	"github.com/xhd2015/dot-pkgs/go-pkgs/gotool/mod/installplan"
	lessflags "github.com/xhd2015/less-flags"
)

const (
	podManifestVersion = 1
	podSpecKind        = "work.dev/spec"
	podStateKind       = "work.dev/state"
	podSpecFile        = "pod-spec.json"
	podStateFile       = "pod-state.json"
	podStateBackupBase = "pod-state"
)

func podHelp() string {
	name := active.Name
	if name == "" {
		name = "remote-agent"
	}
	return fmt.Sprintf(`Usage: %s pod <action> [options]

The desired state of this server: who may work on it, which toolchains and
packages each account has, which commands are built for it, and which checkouts
gitp2p mirrors into it. Two files under the server's data directory, one writer
each:

  spec   <data>/servers/<server-id>/pod-spec.json    you write it (commit it)
  state  <data>/servers/<server-id>/pod-state.json   'pod pull' refreshes it

A user block is the whole truth about one account: its groups, toolchains
(go/node, versioned), user-scoped packages (xgo, bun), the commands built from a
local checkout for it, its checkouts, and the env/PATH its login shell gets (the
toolchains derive GOROOT and the bin directories).

Actions:
  show     compare the spec with the state; --json prints both as one document
  pull     re-collect the state from the server; --backup keeps a timestamped copy
  apply    converge the server to the spec: server, users, toolchains, profile,
           tools, installs, checkouts, verify
  init     draft a spec from the state

Options:
  --spec PATH     use another spec file (show, apply)
  --out PATH      (init) write the draft here
  --force         (init) overwrite an existing spec
  --backup [DIR]  (pull) also keep a timestamped copy, pruned after --keep
  --keep DUR      retention for --backup (default 168h)
  --dry-run       (apply) print the plan, change nothing
  --json          one JSON document
  -h, --help      Show this help
`, name)
}

// podSpec is the part a person writes: what the server should be. Everything
// that belongs to one account — its toolchains, its packages, the commands built
// for it, the checkouts mirrored for it — lives inside that user's block, so a
// user block is the whole truth about one account.
type podSpec struct {
	Version int            `json:"version"`
	Kind    string         `json:"kind,omitempty"`
	Name    string         `json:"name,omitempty"`
	Server  *podSpecServer `json:"server,omitempty"`
	// Tools is the server's own tool set (the account the server runs as).
	Tools *podSpecTools `json:"tools,omitempty"`
	Users []podSpecUser `json:"users,omitempty"`
}

type podSpecServer struct {
	Source string `json:"source,omitempty"`
	Ref    string `json:"ref,omitempty"`
}

type podSpecUser struct {
	Name   string   `json:"name"`
	Groups []string `json:"groups,omitempty"`
	Shell  string   `json:"shell,omitempty"`
	// Toolchains are versioned runtimes installed under the user's toolchains
	// directory (go "1.19", node "24"); GOROOT and the PATH prefix are derived
	// from them.
	Toolchains map[string]string `json:"toolchains,omitempty"`
	// Packages are user-scoped tools from the server's catalog (xgo, bun).
	Packages []string `json:"packages,omitempty"`
	// Installs are commands built from a local checkout and placed in this
	// user's ~/.local/bin.
	Installs []podSpecInstall `json:"installs,omitempty"`
	// Checkouts are the local checkouts mirrored into this user's home.
	Checkouts []podSpecCheckout `json:"checkouts,omitempty"`
	// Env and Path are extra values for the login shell; "~" stands for this
	// user's own home. What toolchains derive is added first.
	Env  map[string]string `json:"env,omitempty"`
	Path []string          `json:"path,omitempty"`
}

// podSpecInstall is one command built from a local checkout for this user.
type podSpecInstall struct {
	Cmd   string `json:"cmd"`
	Local string `json:"local"`
}

// podSpecTools names the tools the server should have. There is no "run this
// command" escape: a tool comes from the server's catalog (common or extra), or
// from `install` with local Go source.
type podSpecTools struct {
	Common bool     `json:"common,omitempty"`
	Extra  []string `json:"extra,omitempty"`
}

type podSpecCheckout struct {
	Local    string `json:"local"`
	Remote   string `json:"remote,omitempty"`
	Children *bool  `json:"children,omitempty"`
}

func (c podSpecCheckout) mirrorChildren() bool {
	return c.Children == nil || *c.Children
}

// podState is the part the server reports: what it is now. It is collected, never
// edited by hand, and can be rebuilt at any time with 'pod pull'.
type podState struct {
	Version     int                `json:"version"`
	Kind        string             `json:"kind,omitempty"`
	CollectedAt string             `json:"collected_at"`
	DurationMS  int64              `json:"duration_ms,omitempty"`
	Server      podStateServer     `json:"server"`
	OS          json.RawMessage    `json:"os,omitempty"`
	Users       []podStateUser     `json:"users,omitempty"`
	Tools       podStateTools      `json:"tools"`
	Repos       json.RawMessage    `json:"repos,omitempty"`
	Worktrees   json.RawMessage    `json:"worktrees,omitempty"`
	Checkouts   []podStateCheckout `json:"checkouts,omitempty"`
	Cron        []podStateCron     `json:"cron,omitempty"`
	Summary     podStateSummary    `json:"summary"`
}

type podStateServer struct {
	ID  string `json:"id"`
	URL string `json:"url,omitempty"`
}

type podStateUser struct {
	Name       string              `json:"name"`
	UID        int                 `json:"uid,omitempty"`
	Home       string              `json:"home,omitempty"`
	Shell      string              `json:"shell,omitempty"`
	Env        map[string]string   `json:"env,omitempty"`
	Path       []string            `json:"path,omitempty"`
	Toolchains []podStateToolchain `json:"toolchains,omitempty"`
	Packages   []podStatePackage   `json:"packages,omitempty"`
	Installs   []podStateInstall   `json:"installs,omitempty"`
	Probed     string              `json:"probe_shell,omitempty"`
	Tools      []string            `json:"tools,omitempty"`
	Missing    []string            `json:"missing,omitempty"`
}

// podStateToolchain is one toolchain found under a user's toolchains directory.
type podStateToolchain struct {
	Tool     string `json:"tool"`
	Resolved string `json:"resolved,omitempty"`
	Dir      string `json:"dir"`
}

// podStatePackage is one user-scoped package the catalog names.
type podStatePackage struct {
	Name    string `json:"name"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	OK      bool   `json:"ok"`
}

// podStateInstall is one command built from a local checkout and placed in the
// user's ~/.local/bin.
type podStateInstall struct {
	Cmd     string `json:"cmd"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	OK      bool   `json:"ok"`
}

type podStateTools struct {
	Common podStateCommonTools `json:"common"`
}

type podStateCommonTools struct {
	Installed int      `json:"installed"`
	Missing   []string `json:"missing,omitempty"`
}

type podStateCheckout struct {
	Local      string `json:"local"`
	User       string `json:"user,omitempty"`
	Remote     string `json:"remote"`
	Repo       string `json:"repo,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Head       string `json:"head,omitempty"`
	Nested     bool   `json:"nested,omitempty"`
	Parent     string `json:"parent,omitempty"`
	Host       string `json:"host,omitempty"`
	RecordedAt string `json:"recorded_at,omitempty"`
}

type podStateCron struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule,omitempty"`
	Enabled  bool   `json:"enabled"`
}

type podStateSummary struct {
	Users        int `json:"users"`
	Repos        int `json:"repos"`
	Worktrees    int `json:"worktrees"`
	Checkouts    int `json:"checkouts"`
	CheckoutsTop int `json:"checkouts_top_level"`
	Common       int `json:"common_tools"`
	Missing      int `json:"missing_tools"`
}

// ---- paths ------------------------------------------------------------------

// podDir answers the directory a server's pod documents live in: the same
// <data>/servers/<server-id> that info --save uses, under whichever data dir the
// host named (~/.ai-critic for remote-agent, ~/.devnet for devnet).
func podDir(cli *client.Client) (string, error) {
	dataDir := infoDataDir()
	if dataDir == "" {
		return "", fmt.Errorf("cannot resolve the data directory (set HOME)")
	}
	id := infoServerID(cli.Server)
	if id == "" {
		return "", fmt.Errorf("cannot derive a server id from %q", cli.Server)
	}
	return filepath.Join(dataDir, "servers", id), nil
}

func podSpecPath(dir, override string) string {
	if override != "" {
		return expandHome(override)
	}
	return filepath.Join(dir, podSpecFile)
}

func loadPodSpec(path string) (*podSpec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no spec at %s; run '%s pod init' to draft one from the server, or write it by hand", path, active.Name)
		}
		return nil, fmt.Errorf("read spec %s: %w", path, err)
	}
	var spec podSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("parse spec %s: %w", path, err)
	}
	if spec.Version != podManifestVersion {
		return nil, fmt.Errorf("%s: unsupported spec version %d (want %d)", path, spec.Version, podManifestVersion)
	}
	if spec.Kind != "" && spec.Kind != podSpecKind {
		return nil, fmt.Errorf("%s: kind = %q, want %q", path, spec.Kind, podSpecKind)
	}
	if err := validatePodSpec(&spec); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &spec, nil
}

// podVersionRe is what a spec may ask a toolchain for: "19", "1.19", "1.19.13".
var podVersionRe = regexp.MustCompile(`^\d+(\.\d+){0,2}$`)

// validatePodSpec checks the shape of a user block before anything runs: user
// names are unique, toolchains are known tools with plausible versions, packages
// come from the server's catalog, and every install and checkout names a path.
func validatePodSpec(spec *podSpec) error {
	seen := map[string]bool{}
	for _, u := range spec.Users {
		if strings.TrimSpace(u.Name) == "" {
			return fmt.Errorf("a user has no name")
		}
		if seen[u.Name] {
			return fmt.Errorf("user %q appears twice", u.Name)
		}
		seen[u.Name] = true
		for tool, version := range u.Toolchains {
			if tool != "go" && tool != "node" {
				return fmt.Errorf("user %q: unknown toolchain %q (want go or node)", u.Name, tool)
			}
			if !podVersionRe.MatchString(version) {
				return fmt.Errorf("user %q: invalid %s version %q", u.Name, tool, version)
			}
		}
		for _, pkg := range u.Packages {
			if _, ok := tools.LookupUserPackage(pkg); !ok {
				return fmt.Errorf("user %q: %q is not a per-user package", u.Name, pkg)
			}
		}
		for _, inst := range u.Installs {
			if strings.TrimSpace(inst.Cmd) == "" || strings.TrimSpace(inst.Local) == "" {
				return fmt.Errorf("user %q: an install needs a cmd and a local path", u.Name)
			}
		}
		for _, c := range u.Checkouts {
			if strings.TrimSpace(c.Local) == "" {
				return fmt.Errorf("user %q: a checkout needs a local path", u.Name)
			}
		}
	}
	return nil
}

func loadPodState(path string) (*podState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("no state at %s; run '%s pod pull' to collect it", path, active.Name)
		}
		return nil, fmt.Errorf("read state %s: %w", path, err)
	}
	var st podState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if st.Version != podManifestVersion {
		return nil, fmt.Errorf("%s: unsupported state version %d (want %d)", path, st.Version, podManifestVersion)
	}
	if st.Kind != "" && st.Kind != podStateKind {
		return nil, fmt.Errorf("%s: kind = %q, want %q", path, st.Kind, podStateKind)
	}
	return &st, nil
}

func writePodJSON(path string, v any) ([]byte, error) {
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	encoded = append(encoded, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(path, encoded); err != nil {
		return nil, err
	}
	return encoded, nil
}

// ---- collecting the state ---------------------------------------------------

// podInfoAllDoc is the shape of the info all document, narrowed to what the state
// needs; the untouched parts (os, repos, worktrees) travel as raw JSON.
type podInfoAllDoc struct {
	CollectedAt string          `json:"collected_at"`
	DurationMS  int64           `json:"duration_ms"`
	OS          json.RawMessage `json:"os"`
	Repos       json.RawMessage `json:"repos"`
	Worktrees   json.RawMessage `json:"worktrees"`
	Tools       json.RawMessage `json:"tools"`
}

type podInfoWorktrees struct {
	Repos []podInfoWorktreeRepo `json:"repos"`
}

type podInfoWorktreeRepo struct {
	Name      string            `json:"name"`
	Origin    string            `json:"origin,omitempty"`
	Path      string            `json:"path,omitempty"`
	CreatedAt string            `json:"created_at,omitempty"`
	Worktrees []podInfoWorktree `json:"worktrees"`
}

type podInfoWorktree struct {
	Path   string        `json:"path"`
	Bare   bool          `json:"bare,omitempty"`
	Branch string        `json:"branch,omitempty"`
	Head   string        `json:"head,omitempty"`
	Owner  *podInfoOwner `json:"owner,omitempty"`
}

type podInfoOwner struct {
	Source     string `json:"source,omitempty"`
	Host       string `json:"host,omitempty"`
	User       string `json:"user,omitempty"`
	RecordedAt string `json:"recorded_at,omitempty"`
}

type podInfoTools struct {
	Scopes []podInfoToolScope `json:"scopes"`
}

type podInfoToolScope struct {
	User    string            `json:"user"`
	UID     int               `json:"uid"`
	Home    string            `json:"home"`
	Shell   string            `json:"shell"`
	Tools   []podInfoUserTool `json:"tools"`
	Missing []string          `json:"missing"`
}

type podInfoUserTool struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Path    string `json:"path,omitempty"`
}

// podCollectInfoAll streams the info all document and returns it as JSON. It
// prints nothing: the state is data, not a report.
func podCollectInfoAll(cli *client.Client) ([]byte, error) {
	var doc []byte
	err := streamcmd.Run(func() (*client.Client, error) { return cli, nil }, streamcmd.Spec{
		Method: http.MethodPost,
		Path:   "/api/remote-agent/info/all/stream",
		// all_users: the state lists every pod user, not only the server's; the
		// spec's users are checked against it.
		Body: map[string]any{"all_users": true},
		After: func(done map[string]any) error {
			encoded, err := json.Marshal(infoDocument(done))
			if err != nil {
				return err
			}
			doc = encoded
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	if len(doc) == 0 {
		return nil, fmt.Errorf("info all returned no document")
	}
	return doc, nil
}

// podCollectState builds the state document: the info all parts plus the common
// tools, the cron tasks, and the checkouts derived from the worktree owners.
func podCollectState(cli *client.Client) (*podState, error) {
	started := time.Now()
	raw, err := podCollectInfoAll(cli)
	if err != nil {
		return nil, err
	}
	var doc podInfoAllDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse info all: %w", err)
	}
	st := &podState{
		Version:     podManifestVersion,
		Kind:        podStateKind,
		CollectedAt: time.Now().Format(time.RFC3339),
		Server:      podStateServer{ID: infoServerID(cli.Server), URL: cli.Server},
		OS:          doc.OS,
		Repos:       doc.Repos,
		Worktrees:   doc.Worktrees,
	}

	var toolsDoc podInfoTools
	if len(doc.Tools) > 0 {
		_ = json.Unmarshal(doc.Tools, &toolsDoc)
	}
	for _, scope := range toolsDoc.Scopes {
		u := podStateUser{Name: scope.User, UID: scope.UID, Home: scope.Home, Shell: scope.Shell, Missing: scope.Missing}
		u.Tools = make([]string, 0, len(scope.Tools))
		for _, t := range scope.Tools {
			u.Tools = append(u.Tools, t.Name)
		}
		st.Users = append(st.Users, u)
	}

	// The login environment of every user: the server probes it (a login shell is
	// the only honest answer) and reports it here.
	podFillUserProfiles(cli, st)
	podFillUserToolchains(cli, st)

	if resp, err := cli.GetTools(); err == nil {
		st.Tools.Common = podCommonToolsFrom(resp.Tools)
	}

	if tasks, err := cli.ListCronTasks(); err == nil {
		for _, t := range tasks {
			schedule := t.Interval
			if schedule == "" {
				schedule = t.CronExpr
			}
			st.Cron = append(st.Cron, podStateCron{Name: t.Name, Schedule: schedule, Enabled: t.Enabled})
		}
	}

	var wts podInfoWorktrees
	if len(doc.Worktrees) > 0 {
		_ = json.Unmarshal(doc.Worktrees, &wts)
	}
	st.Checkouts = podCheckoutsFrom(wts)

	st.Summary = podSummaryOf(st)
	st.DurationMS = time.Since(started).Milliseconds()
	return st, nil
}

// podFillUserProfiles adds each user's login env and PATH to the state. A probe
// that fails leaves that user without env/path: the rest of the state is still
// worth having.
func podFillUserProfiles(cli *client.Client, st *podState) {
	var reqs []podpkg.ProfileUserReq
	var idx []int
	for i, u := range st.Users {
		if u.Name == "" {
			continue
		}
		reqs = append(reqs, podpkg.ProfileUserReq{Name: u.Name})
		idx = append(idx, i)
	}
	if len(reqs) == 0 {
		return
	}
	results, err := cli.PodProfile(podpkg.ProfileRequest{Users: reqs}, func(client.ServerStreamEvent) {})
	if err != nil {
		return
	}
	for i, res := range results {
		if i >= len(idx) {
			break
		}
		u := &st.Users[idx[i]]
		u.Env = res.Env
		u.Path = res.Path
		u.Probed = res.ProbeShell
		for _, name := range res.LocalBin {
			u.Installs = append(u.Installs, podStateInstall{Cmd: name, Path: "~/.local/bin/" + name, OK: true})
		}
	}
}

// podFillUserToolchains asks the server what toolchains and user-scoped packages
// each account has. Read-only: nothing is installed.
func podFillUserToolchains(cli *client.Client, st *podState) {
	var reqs []podpkg.ToolchainUserReq
	var idx []int
	for i, u := range st.Users {
		if u.Name == "" {
			continue
		}
		reqs = append(reqs, podpkg.ToolchainUserReq{Name: u.Name})
		idx = append(idx, i)
	}
	if len(reqs) == 0 {
		return
	}
	results, _, err := cli.PodToolchains(podpkg.ToolchainRequest{Users: reqs}, func(client.ServerStreamEvent) {})
	if err != nil {
		return
	}
	for i, res := range results {
		if i >= len(idx) {
			break
		}
		u := &st.Users[idx[i]]
		for _, tc := range res.Toolchains {
			u.Toolchains = append(u.Toolchains, podStateToolchain{Tool: tc.Tool, Resolved: tc.Resolved, Dir: tc.Dir})
		}
		for _, pkg := range res.Packages {
			u.Packages = append(u.Packages, podStatePackage{Name: pkg.Name, Path: pkg.Path, Version: pkg.Version, OK: pkg.OK})
		}
	}
}

// podCommonToolsFrom counts the common tools of the server's tool catalog and
// names the missing ones.
func podCommonToolsFrom(list []tools.ToolInfo) podStateCommonTools {
	var out podStateCommonTools
	for _, t := range list {
		if !tools.IsCommonTool(t.Name) {
			continue
		}
		if t.Installed {
			out.Installed++
			continue
		}
		out.Missing = append(out.Missing, t.Name)
	}
	sort.Strings(out.Missing)
	return out
}

// podCheckoutsFrom pairs each owned worktree with the Mac checkout that owns it
// (owner.source), and marks the ones that live inside another checkout.
func podCheckoutsFrom(wts podInfoWorktrees) []podStateCheckout {
	var raw []podStateCheckout
	for _, repo := range wts.Repos {
		for _, wt := range repo.Worktrees {
			if wt.Bare || wt.Owner == nil || wt.Owner.Source == "" {
				continue
			}
			user := wt.Owner.User
			if user == "" {
				user = podUserFromPath(wt.Path)
			}
			raw = append(raw, podStateCheckout{
				Local:      wt.Owner.Source,
				User:       user,
				Remote:     wt.Path,
				Repo:       repo.Name,
				Branch:     wt.Branch,
				Head:       wt.Head,
				Host:       wt.Owner.Host,
				RecordedAt: wt.Owner.RecordedAt,
			})
		}
	}
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].Local != raw[j].Local {
			return raw[i].Local < raw[j].Local
		}
		return raw[i].Remote < raw[j].Remote
	})
	for i := range raw {
		best := -1
		for j := range raw {
			if i == j {
				continue
			}
			parentDir := strings.TrimSuffix(raw[j].Remote, "/") + "/"
			if strings.HasPrefix(raw[i].Remote, parentDir) {
				if best < 0 || len(raw[j].Remote) > len(raw[best].Remote) {
					best = j
				}
			}
		}
		if best >= 0 {
			raw[i].Nested = true
			raw[i].Parent = raw[best].Local
		}
	}
	return raw
}

// podUserFromPath reads the user out of /work/users/<user>/...; "" otherwise.
func podUserFromPath(p string) string {
	const prefix = "/work/users/"
	if !strings.HasPrefix(p, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(p, prefix)
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[:i]
	}
	return rest
}

func podSummaryOf(st *podState) podStateSummary {
	summary := podStateSummary{
		Users:     len(st.Users),
		Checkouts: len(st.Checkouts),
		Common:    st.Tools.Common.Installed,
		Missing:   len(st.Tools.Common.Missing),
	}
	for _, c := range st.Checkouts {
		if c.Nested {
			continue
		}
		summary.CheckoutsTop = summary.CheckoutsTop + 1
	}
	var wts podInfoWorktrees
	if len(st.Worktrees) > 0 {
		_ = json.Unmarshal(st.Worktrees, &wts)
	}
	summary.Repos = len(wts.Repos)
	for _, repo := range wts.Repos {
		for _, wt := range repo.Worktrees {
			if !wt.Bare {
				summary.Worktrees++
			}
		}
	}
	return summary
}

// ---- comparing spec and state ----------------------------------------------

// podFindings is what the spec asks for and the server does not have, grouped the
// way the apply steps run.
type podFindings struct {
	Users     []string
	Tools     []string
	Checkouts []string
}

func (f podFindings) all() []string {
	var out []string
	out = append(out, f.Users...)
	out = append(out, f.Tools...)
	out = append(out, f.Checkouts...)
	return out
}

func podCompare(cli *client.Client, spec *podSpec, st *podState) (podFindings, error) {
	var f podFindings
	stateUsers := map[string]bool{}
	for _, u := range st.Users {
		stateUsers[u.Name] = true
	}
	specUsers := map[string]bool{}
	for _, u := range spec.Users {
		if u.Name == "root" {
			continue // root is always there; naming it is not a requirement
		}
		specUsers[u.Name] = true
		if !stateUsers[u.Name] {
			f.Users = append(f.Users, fmt.Sprintf("user %q is missing", u.Name))
		}
	}
	for _, u := range st.Users {
		if u.Name == "root" || specUsers[u.Name] {
			continue
		}
		f.Users = append(f.Users, fmt.Sprintf("user %q is not in the spec", u.Name))
	}

	// Each user's login environment: the spec's ~ values expanded to that user's
	// home, compared with what the server probed.
	stateUsersByName := map[string]podStateUser{}
	for _, u := range st.Users {
		stateUsersByName[u.Name] = u
	}
	for _, u := range spec.Users {
		if u.Name == "" {
			continue
		}
		got, known := stateUsersByName[u.Name]
		if !known {
			continue // the missing user is already reported
		}
		obsDirs := map[string]string{}
		for _, tc := range got.Toolchains {
			if tc.Dir != "" {
				obsDirs[tc.Tool] = tc.Dir
			}
		}
		env, path := podEffectiveProfile(u, obsDirs)
		for _, key := range sortedStringKeys(env) {
			want := podExpandHome(env[key], got.Home)
			if want == "" {
				continue
			}
			if got.Env[key] != want {
				f.Users = append(f.Users, fmt.Sprintf("user %q: %s is %q, the spec says %q",
					u.Name, key, got.Env[key], want))
			}
		}
		present := map[string]bool{}
		for _, dir := range got.Path {
			present[dir] = true
		}
		for _, dir := range path {
			expanded := podExpandHome(dir, got.Home)
			if expanded == "" || present[expanded] {
				continue
			}
			f.Users = append(f.Users, fmt.Sprintf("user %q: %s is not on the login PATH", u.Name, dir))
		}

		// Toolchains: the spec asks for a series ("1.19", "24"); any installed
		// release in that series counts.
		for _, tool := range []string{"go", "node"} {
			want, ok := u.Toolchains[tool]
			if !ok || want == "" {
				continue
			}
			found := false
			for _, tc := range got.Toolchains {
				if tc.Tool == tool && podVersionMatches(tc.Resolved, want) {
					found = true
					break
				}
			}
			if !found {
				f.Users = append(f.Users, fmt.Sprintf("user %q: toolchain %s %s is not installed", u.Name, tool, want))
			}
		}

		// User-scoped packages, by name.
		for _, name := range u.Packages {
			ok := false
			for _, pkg := range got.Packages {
				if pkg.Name == name && pkg.OK {
					ok = true
					break
				}
			}
			if !ok {
				f.Users = append(f.Users, fmt.Sprintf("user %q: package %q is not installed", u.Name, name))
			}
		}

		// Commands built from a local checkout: the binary is in ~/.local/bin.
		for _, inst := range u.Installs {
			ok := false
			for _, got := range got.Installs {
				if got.Cmd == inst.Cmd && got.OK {
					ok = true
					break
				}
			}
			if !ok {
				f.Users = append(f.Users, fmt.Sprintf("user %q: install %q is missing", u.Name, inst.Cmd))
			}
		}
	}

	if spec.Tools != nil {
		if spec.Tools.Common {
			for _, name := range st.Tools.Common.Missing {
				f.Tools = append(f.Tools, fmt.Sprintf("common tool %q is not installed", name))
			}
		}
		live, err := podLiveToolsByName(cli)
		if err != nil {
			return f, err
		}
		for _, name := range spec.Tools.Extra {
			t, known := live[name]
			if !known {
				f.Tools = append(f.Tools, fmt.Sprintf("extra tool %q is not in the server's tool catalog", name))
				continue
			}
			if !t.Installed {
				f.Tools = append(f.Tools, fmt.Sprintf("extra tool %q is not installed", name))
			}
		}
	}

	f.Checkouts = podCompareCheckouts(spec, st)
	return f, nil
}

func podLiveToolsByName(cli *client.Client) (map[string]tools.ToolInfo, error) {
	resp, err := cli.GetTools()
	if err != nil {
		return nil, err
	}
	out := make(map[string]tools.ToolInfo, len(resp.Tools))
	for _, t := range resp.Tools {
		out[t.Name] = t
	}
	return out, nil
}

// podCompareCheckouts lines the spec's checkouts up with the state's. Nested
// state checkouts are covered by their parent's "children" (the default); a
// parent with children:false is compared on its own.
func podCompareCheckouts(spec *podSpec, st *podState) []string {
	var out []string
	byLocal := map[string]podStateCheckout{}
	for _, c := range st.Checkouts {
		if c.Nested {
			continue
		}
		byLocal[c.Local] = c
	}
	specLocal := map[string]bool{}
	for _, u := range spec.Users {
		for _, c := range u.Checkouts {
			local := expandHome(c.Local)
			specLocal[local] = true
			got, ok := byLocal[local]
			if !ok {
				out = append(out, fmt.Sprintf("checkout %q (user %s) is not mirrored", c.Local, u.Name))
				continue
			}
			if got.User != "" && got.User != u.Name {
				out = append(out, fmt.Sprintf("checkout %q is owned by %q, the spec says %q", c.Local, got.User, u.Name))
			}
		}
	}
	for local := range byLocal {
		if !specLocal[local] {
			out = append(out, fmt.Sprintf("checkout %q is not in the spec", local))
		}
	}
	sort.Strings(out)
	return out
}

// ---- commands ----------------------------------------------------------------

func runPod(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 {
		fmt.Print(podHelp())
		return nil
	}
	action := args[0]
	switch action {
	case "-h", "--help", "help":
		fmt.Print(podHelp())
		return nil
	}
	rest := args[1:]
	switch action {
	case "show":
		return runPodShow(resolve, rest)
	case "pull":
		return runPodPull(resolve, rest)
	case "apply":
		return runPodApply(resolve, rest)
	case "init":
		return runPodInit(resolve, rest)
	default:
		return fmt.Errorf("unknown pod action %q (want show, pull, apply or init); see '%s pod -h'", action, active.Name)
	}
}

func runPodShow(resolve func() (*client.Client, error), args []string) error {
	var jsonOut bool
	var specFlag string
	rest, err := lessflags.
		Bool("--json", &jsonOut).
		String("--spec", &specFlag).
		HelpFunc("-h,--help", func() { fmt.Print(podHelp()) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("pod show takes no positional arguments, got %v; see '%s pod -h'", rest, active.Name)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	dir, err := podDir(cli)
	if err != nil {
		return err
	}
	specFile := podSpecPath(dir, specFlag)
	stateFile := filepath.Join(dir, podStateFile)
	spec, err := loadPodSpec(specFile)
	if err != nil {
		return err
	}
	st, err := loadPodState(stateFile)
	if err != nil {
		return err
	}
	findings, err := podCompare(cli, spec, st)
	if err != nil {
		return err
	}
	if jsonOut {
		drift := findings.all()
		if drift == nil {
			drift = []string{}
		}
		return printJSONValue(map[string]any{
			"version":  podManifestVersion,
			"spec":     spec,
			"observed": st,
			"drift":    drift,
		})
	}
	fmt.Printf("spec     %s (%d users, %d checkouts)\n", specFile, len(spec.Users), podSpecCheckoutCount(spec))
	fmt.Printf("state    %s (collected %s, server %s)\n", stateFile, st.CollectedAt, st.Server.ID)
	podPrintGroup(stdoutWriter(), "users", findings.Users)
	podPrintGroup(stdoutWriter(), "tools", findings.Tools)
	podPrintGroup(stdoutWriter(), "checkouts", findings.Checkouts)
	all := findings.all()
	if len(all) == 0 {
		fmt.Println("drift    none")
		return nil
	}
	fmt.Printf("drift    %d finding(s)\n", len(all))
	for _, line := range all {
		fmt.Printf("  %s\n", line)
	}
	return nil
}

func stdoutWriter() io.Writer { return os.Stdout }

func podPrintGroup(w io.Writer, label string, findings []string) {
	if len(findings) == 0 {
		fmt.Fprintf(w, "%-8s ok\n", label)
		return
	}
	fmt.Fprintf(w, "%-8s %d finding(s)\n", label, len(findings))
}

func runPodPull(resolve func() (*client.Client, error), args []string) error {
	var jsonOut bool
	var backup *[]string
	var keep string
	rest, err := lessflags.
		Bool("--json", &jsonOut).
		Varargs("--backup", &backup).
		String("--keep", &keep).
		HelpFunc("-h,--help", func() { fmt.Print(podHelp()) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("pod pull takes no positional arguments, got %v; see '%s pod -h'", rest, active.Name)
	}
	if len(infoSavePaths(backup)) > 1 {
		return fmt.Errorf("--backup takes at most one directory (got %d)", len(infoSavePaths(backup)))
	}
	keepDur, err := infoKeepDuration(keep, backup != nil)
	if err != nil {
		return err
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	dir, err := podDir(cli)
	if err != nil {
		return err
	}
	started := time.Now()
	st, err := podCollectState(cli)
	if err != nil {
		return err
	}
	stateFile := filepath.Join(dir, podStateFile)
	encoded, size, err := podWriteState(stateFile, st)
	if err != nil {
		return err
	}
	if !jsonOut {
		fmt.Printf("collected  %s in %s  %s\n", humanBytes(int64(size)), time.Since(started).Round(time.Millisecond), stateFile)
	}
	if backup != nil {
		now := infoNow()
		backupDir := dir
		if paths := infoSavePaths(backup); len(paths) == 1 {
			backupDir = expandHome(paths[0])
		}
		path := filepath.Join(backupDir, podStateBackupBase+"-"+now.Format("2006-01-02-15-04-05")+".json")
		if err := os.MkdirAll(backupDir, 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(path, encoded); err != nil {
			return fmt.Errorf("backup %s: %w", path, err)
		}
		kept, pruned, err := pruneBackups(backupDir, podStateBackupBase, keepDur, now)
		if err != nil {
			return fmt.Errorf("prune %s: %w", backupDir, err)
		}
		if !jsonOut {
			fmt.Printf("backup     %s  (kept %d, pruned %d)\n", path, kept, pruned)
		}
	}
	if jsonOut {
		fmt.Println(string(encoded))
	}
	return nil
}

// podWriteState writes the state document atomically and answers the bytes so a
// backup copy is the exact same content.
func podWriteState(path string, st *podState) (encoded []byte, size int, err error) {
	encoded, err = json.MarshalIndent(st, "", "  ")
	if err != nil {
		return nil, 0, err
	}
	encoded = append(encoded, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, 0, err
	}
	if err := writeFileAtomic(path, encoded); err != nil {
		return nil, 0, fmt.Errorf("write %s: %w", path, err)
	}
	return encoded, len(encoded), nil
}

func runPodInit(resolve func() (*client.Client, error), args []string) error {
	var outFlag string
	var force bool
	rest, err := lessflags.
		String("--out", &outFlag).
		Bool("--force", &force).
		HelpFunc("-h,--help", func() { fmt.Print(podHelp()) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("pod init takes no positional arguments, got %v; see '%s pod -h'", rest, active.Name)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	dir, err := podDir(cli)
	if err != nil {
		return err
	}
	st, err := loadPodState(filepath.Join(dir, podStateFile))
	if err != nil {
		return err
	}
	out := filepath.Join(dir, podSpecFile)
	if outFlag != "" {
		out = expandHome(outFlag)
	}
	if _, statErr := os.Stat(out); statErr == nil && !force {
		return fmt.Errorf("%s already exists; pass --out PATH or --force to write the draft elsewhere", out)
	}
	spec := podSpecFromState(st)
	if _, err := writePodJSON(out, spec); err != nil {
		return err
	}
	fmt.Printf("wrote %s: %d users, %d common tools, %d checkouts\n", out, len(spec.Users), len(tools.CommonToolNames()), podSpecCheckoutCount(spec))
	return nil
}

// podSpecFromState drafts a spec from what the server has: the users it has, the
// common tool set, and the checkouts its worktrees are owned by (nested ones are
// covered by their parent and left out).
func podSpecFromState(st *podState) *podSpec {
	spec := &podSpec{
		Version: podManifestVersion,
		Kind:    podSpecKind,
		Name:    "work.dev",
		Tools:   &podSpecTools{Common: true},
	}
	for _, u := range st.Users {
		if u.Name == "" || u.Name == "root" {
			continue
		}
		user := podSpecUser{
			Name: u.Name, Groups: []string{"dev"},
			Env:  podFoldEnv(u.Env, u.Home),
			Path: podFoldPath(u.Path, u.Home),
		}
		for _, tc := range u.Toolchains {
			if user.Toolchains == nil {
				user.Toolchains = map[string]string{}
			}
			user.Toolchains[tc.Tool] = tc.Resolved
		}
		for _, pkg := range u.Packages {
			if pkg.OK {
				user.Packages = append(user.Packages, pkg.Name)
			}
		}
		for _, inst := range u.Installs {
			// The local checkout a command was built from is not something the
			// server can know: leave it out and let the person name it.
			_ = inst
		}
		for _, c := range st.Checkouts {
			if c.Nested || c.Local == "" || (u.Name != "" && c.User != "" && c.User != u.Name) {
				continue
			}
			user.Checkouts = append(user.Checkouts, podSpecCheckout{Local: c.Local})
		}
		spec.Users = append(spec.Users, user)
	}
	return spec
}

// podSpecCheckoutCount counts the checkouts every user block asks for.
func podSpecCheckoutCount(spec *podSpec) int {
	total := 0
	for _, u := range spec.Users {
		total += len(u.Checkouts)
	}
	return total
}

// podSpecInstallCount counts the local builds every user block asks for.
func podSpecInstallCount(spec *podSpec) int {
	total := 0
	for _, u := range spec.Users {
		total += len(u.Installs)
	}
	return total
}

func runPodApply(resolve func() (*client.Client, error), args []string) error {
	var dryRun bool
	var specFlag string
	rest, err := lessflags.
		Bool("--dry-run", &dryRun).
		String("--spec", &specFlag).
		HelpFunc("-h,--help", func() { fmt.Print(podHelp()) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, lessflags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("pod apply takes no positional arguments, got %v; see '%s pod -h'", rest, active.Name)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	dir, err := podDir(cli)
	if err != nil {
		return err
	}
	spec, err := loadPodSpec(podSpecPath(dir, specFlag))
	if err != nil {
		return err
	}
	const steps = 8
	var failures []error

	fmt.Printf("[1/%d] server     ", steps)
	if _, err := cli.Ping(); err != nil {
		fmt.Println("unreachable")
		return fmt.Errorf("server unreachable: %w", err)
	}
	fmt.Printf("reachable (%s)\n", cli.Server)

	fmt.Printf("[2/%d] users      ", steps)
	if msgs, errs := podApplyUsers(cli, spec.Users, dryRun); len(msgs) == 0 && len(errs) == 0 {
		fmt.Printf("%d present\n", len(spec.Users))
	} else {
		fmt.Println()
		for _, m := range msgs {
			fmt.Println("  " + m)
		}
		failures = append(failures, errs...)
	}

	fmt.Printf("[3/%d] toolchains ", steps)
	toolchainDirs := map[string]map[string]string{}
	if !podSpecHasToolchains(spec) {
		fmt.Println("not specified")
	} else {
		fmt.Println()
		var errs []error
		toolchainDirs, errs = podApplyToolchains(cli, spec.Users, dryRun)
		failures = append(failures, errs...)
	}

	fmt.Printf("[4/%d] profile    ", steps)
	if !podSpecHasProfiles(spec) {
		fmt.Println("not specified")
	} else {
		fmt.Println()
		failures = append(failures, podApplyProfiles(cli, spec.Users, toolchainDirs, dryRun)...)
	}

	fmt.Printf("[5/%d] tools      ", steps)
	if spec.Tools == nil {
		fmt.Println("not specified")
	} else {
		fmt.Println()
		failures = append(failures, podApplyTools(cli, spec.Tools, dryRun)...)
	}

	fmt.Printf("[6/%d] installs   ", steps)
	if podSpecInstallCount(spec) == 0 {
		fmt.Println("not specified")
	} else {
		fmt.Println()
		failures = append(failures, podApplyInstalls(cli, spec, dryRun)...)
	}

	fmt.Printf("[7/%d] checkouts  ", steps)
	if podSpecCheckoutCount(spec) == 0 {
		fmt.Println("not specified")
	} else {
		fmt.Println()
		failures = append(failures, podApplyCheckouts(cli, spec, dryRun)...)
	}

	fmt.Printf("[8/%d] verify     ", steps)
	if dryRun {
		fmt.Println("skipped (dry run)")
	} else {
		st, err := podCollectState(cli)
		if err != nil {
			fmt.Println("failed")
			return err
		}
		if _, _, err := podWriteState(filepath.Join(dir, podStateFile), st); err != nil {
			return err
		}
		findings, err := podCompare(cli, spec, st)
		if err != nil {
			return err
		}
		if remaining := findings.all(); len(remaining) > 0 {
			fmt.Printf("%d finding(s) remain\n", len(remaining))
			for _, line := range remaining {
				fmt.Println("  " + line)
			}
			failures = append(failures, fmt.Errorf("%d finding(s) remain after apply", len(remaining)))
		} else {
			fmt.Println("converged")
		}
	}

	if len(failures) > 0 {
		msgs := make([]string, len(failures))
		for i, err := range failures {
			msgs[i] = err.Error()
		}
		return fmt.Errorf("%d step(s) failed: %s", len(failures), strings.Join(msgs, "; "))
	}
	return nil
}

// podApplyUsers asks the server to prepare the accounts the spec names: the
// endpoint owns how a user is created, so nothing here builds a command.
func podApplyUsers(cli *client.Client, users []podSpecUser, dryRun bool) (messages []string, errs []error) {
	var reqs []podpkg.UserRequest
	for _, u := range users {
		name := strings.TrimSpace(u.Name)
		if name == "" {
			continue
		}
		reqs = append(reqs, podpkg.UserRequest{Name: name, Groups: u.Groups, Shell: u.Shell})
	}
	if len(reqs) == 0 {
		return nil, nil
	}
	results, err := cli.PodUsers(dryRun, reqs, func(ev client.ServerStreamEvent) {
		if ev.Type == "log" && ev.Message != "" {
			fmt.Println("  " + ev.Message)
		}
	})
	if err != nil {
		return nil, []error{fmt.Errorf("users: %w", err)}
	}
	for _, res := range results {
		switch {
		case res.Created:
			messages = append(messages, fmt.Sprintf("created user %s", res.Name))
		case res.Existed:
			messages = append(messages, fmt.Sprintf("user %s exists", res.Name))
		}
	}
	return messages, nil
}

// podVersionMatches reports whether an installed release satisfies a spec
// version: a series ("1.19", "24") matches any release in it.
func podVersionMatches(installed, want string) bool {
	if installed == "" {
		return false
	}
	return installed == want || strings.HasPrefix(installed, want+".")
}

// podExpandHome turns "~/x" into <home>/x; the spec's values are portable that
// way, and a comparison has to expand them first.
func podExpandHome(value, home string) string {
	value = strings.TrimSpace(value)
	if value == "~" {
		return home
	}
	if strings.HasPrefix(value, "~/") {
		return path.Join(home, value[2:])
	}
	return value
}

// sortedStringKeys is a stable iteration order for a spec's env map.
func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// podFoldPath keeps the PATH entries that are this user's own: the system base
// directories are what every account starts with, and copying them into a spec
// would only make it machine-specific.
func podFoldPath(dirs []string, home string) []string {
	var out []string
	for _, dir := range dirs {
		if !strings.HasPrefix(dir, home+"/") && dir != home {
			continue
		}
		out = append(out, podFoldHome(dir, home))
	}
	return out
}

// podFoldEnv copies the variables a login shell set, folding the home directory
// back to "~" so the spec stays portable.
func podFoldEnv(env map[string]string, home string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for key, value := range env {
		out[key] = podFoldHome(value, home)
	}
	return out
}

// podFoldHome replaces a leading home directory with "~".
func podFoldHome(value, home string) string {
	if home == "" {
		return value
	}
	if value == home {
		return "~"
	}
	if strings.HasPrefix(value, home+"/") {
		return "~/" + strings.TrimPrefix(value, home+"/")
	}
	return value
}

// podSpecHasProfiles reports whether any user in the spec asks for env or PATH.
func podSpecHasProfiles(spec *podSpec) bool {
	for _, u := range spec.Users {
		env, path := podEffectiveProfile(u, nil)
		if len(env) > 0 || len(path) > 0 {
			return true
		}
	}
	return false
}

// podApplyProfiles asks the server to make each user's login shell produce the
// env and PATH the spec names: the server probes, patches its own block, probes
// again, and reports what is still missing.
func podApplyProfiles(cli *client.Client, users []podSpecUser, dirs map[string]map[string]string, dryRun bool) []error {
	var reqs []podpkg.ProfileUserReq
	for _, u := range users {
		env, path := podEffectiveProfile(u, dirs[u.Name])
		if strings.TrimSpace(u.Name) == "" || (len(env) == 0 && len(path) == 0) {
			continue
		}
		reqs = append(reqs, podpkg.ProfileUserReq{Name: u.Name, Env: env, Path: path})
	}
	if len(reqs) == 0 {
		return nil
	}
	results, err := cli.PodProfile(podpkg.ProfileRequest{Apply: true, DryRun: dryRun, Users: reqs},
		func(ev client.ServerStreamEvent) {
			if ev.Type == "log" && ev.Message != "" {
				fmt.Println("  " + ev.Message)
			}
		})
	if err != nil {
		return []error{fmt.Errorf("profile: %w", err)}
	}
	var errs []error
	for _, res := range results {
		if res.ProbeError != "" {
			errs = append(errs, fmt.Errorf("user %s: %s", res.Name, res.ProbeError))
			continue
		}
		if len(res.StillMissing) > 0 {
			fmt.Printf("  %-12s still missing  %s\n", res.Name, strings.Join(res.StillMissing, ", "))
			errs = append(errs, fmt.Errorf("user %s: the login shell still misses %s",
				res.Name, strings.Join(res.StillMissing, ", ")))
			continue
		}
		if len(res.Patched) > 0 {
			fmt.Printf("  %-12s patched  %s\n", res.Name, strings.Join(res.Patched, ", "))
		}
	}
	return errs
}

// podApplyTools installs what the spec's tools section asks for: the common set,
// the extra catalog tools, and the custom ones (check first, install when the
// check fails).
func podApplyTools(cli *client.Client, spec *podSpecTools, dryRun bool) []error {
	var errs []error
	if spec.Common {
		if err := runToolsCommonInstall(cli, false, dryRun); err != nil {
			errs = append(errs, err)
		}
	}
	if len(spec.Extra) > 0 {
		live, err := podLiveToolsByName(cli)
		if err != nil {
			return append(errs, err)
		}
		for _, name := range spec.Extra {
			t, known := live[name]
			if !known {
				fmt.Fprintf(os.Stderr, "warning: %q is not in the server's tool catalog\n", name)
				errs = append(errs, fmt.Errorf("unknown tool %q", name))
				continue
			}
			if t.Installed {
				fmt.Printf("  %-12s installed\n", name)
				continue
			}
			if dryRun {
				fmt.Printf("  %-12s would install  %s\n", name, firstLineOf(t.AutoInstallCmd))
				continue
			}
			if t.AutoInstallCmd == "" {
				fmt.Fprintf(os.Stderr, "warning: %s cannot be installed automatically on this server\n", name)
				errs = append(errs, fmt.Errorf("cannot auto-install %s", name))
				continue
			}
			fmt.Printf("  %-12s installing\n", name)
			if err := cli.InstallTool(name, func(ev client.ServerStreamEvent) {
				if ev.Type == "log" && ev.Message != "" {
					fmt.Printf("      %s\n", ev.Message)
				}
			}); err != nil {
				fmt.Printf("  %-12s failed  %s\n", name, firstLineOf(err.Error()))
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
				continue
			}
			fmt.Printf("  %-12s installed\n", name)
		}
	}
	return errs
}

// podBuildLocalCommand builds one command from a local checkout for the server's
// platform and answers the staged binary path. It is the local half of `install`.
func podBuildLocalCommand(cmd, local, goos, goarch string) (string, error) {
	plan, err := installplan.DiscoverFromWorkDir(local, false)
	if err != nil {
		return "", fmt.Errorf("install %s: %w", cmd, err)
	}
	plan, err = installplan.Lookup(plan, []string{cmd})
	if err != nil {
		return "", fmt.Errorf("install %s: %s", cmd, err.Error())
	}
	mod, item := plan.Modules[0], plan.Modules[0].Items[0]
	stageDir, err := os.MkdirTemp("", "pod-install-*")
	if err != nil {
		return "", err
	}
	name := installBinFileName(cmd, goos)
	if err := runInstallBuild(mod.ModuleRoot, item, goos, goarch, stageDir, io.Discard, io.Discard, 1, 1); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", fmt.Errorf("install %s: %w", cmd, err)
	}
	built, _, err := collectStagingBinary(stageDir, name)
	if err != nil {
		_ = os.RemoveAll(stageDir)
		return "", fmt.Errorf("install %s: %w", cmd, err)
	}
	return built, nil
}

// podUploadLocalCommand asks the server to place a built binary for one user:
// the destination, the write and the PATH checker are all the server's.
func podUploadLocalCommand(cli *client.Client, cmd, built, user string) error {
	meta := installpkg.Meta{Cmd: filepath.Base(built), User: user}
	res, err := cli.InstallOnServer(meta, built, func(ev client.ServerStreamEvent) {
		if ev.Type == "log" && ev.Message != "" {
			fmt.Println("  " + ev.Message)
		}
	})
	if err != nil {
		return err
	}
	_ = res
	_ = cmd
	return nil
}

// podApplyCheckouts mirrors every checkout of every user block, with the same
// gitp2p mirror the command line uses: the user block gives the target user.
func podApplyCheckouts(cli *client.Client, spec *podSpec, dryRun bool) []error {
	var errs []error
	resolve := func() (*client.Client, error) { return cli, nil }
	for _, u := range spec.Users {
		for _, c := range u.Checkouts {
			if strings.TrimSpace(c.Local) == "" {
				errs = append(errs, fmt.Errorf("checkout for user %s has no local path", u.Name))
				continue
			}
			args := []string{"--local", expandHome(c.Local), "--user", u.Name}
			if c.Remote != "" {
				args = append(args, "--remote", c.Remote)
			}
			if !c.mirrorChildren() {
				args = append(args, "--no-children")
			}
			if dryRun {
				args = append(args, "--dry-run")
			}
			args = append(args, "mirror")
			if err := runGitP2P(resolve, tunnelChoice{}, "", args); err != nil {
				errs = append(errs, fmt.Errorf("checkout %s: %w", c.Local, err))
			}
		}
	}
	return errs
}

// podEffectiveProfile merges what the user block's toolchains derive with the
// env/path the block names: GOROOT and the toolchain bin directories come first
// (spec env overrides a derived value of the same name).
//
// dirs maps a tool to the directory the server actually resolved it to (a node
// series "24" lands in node-v24.22.3-linux-x64): when known it is used, so the
// derived PATH matches the disk.
func podEffectiveProfile(u podSpecUser, dirs map[string]string) (env map[string]string, path []string) {
	env = map[string]string{}
	for _, tool := range []string{"go", "node"} {
		version, ok := u.Toolchains[tool]
		if !ok || version == "" {
			continue
		}
		dir := ""
		if dirs != nil {
			dir = dirs[tool]
		}
		if dir == "" {
			dir = podToolchainDir(u.Name, tool, version)
		}
		if tool == "go" {
			env["GOROOT"] = podFoldHome(dir, u.Name)
			path = append(path, dir+"/bin")
			continue
		}
		path = append(path, dir+"/bin")
	}
	for _, dir := range u.Path {
		path = appendUniqueString(path, dir)
	}
	for key, value := range u.Env {
		env[key] = value
	}
	return env, path
}

// podGoSeries is the directory name a go version maps to: go1.19 holds 1.19.x.
func podGoSeries(version string) string {
	parts := strings.Split(version, ".")
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return version
}

// podToolchainDir is the ~/toolchains entry for a toolchain (the node directory
// carries the full release, which only the server resolves; the derived PATH
// entry uses the series the spec named).
func podToolchainDir(home, tool, version string) string {
	_ = home
	if tool == "go" {
		return "~/toolchains/go" + podGoSeries(version)
	}
	return "~/toolchains/node-" + version
}

func appendUniqueString(list []string, value string) []string {
	for _, existing := range list {
		if existing == value {
			return list
		}
	}
	return append(list, value)
}

// podSpecHasToolchains reports whether any user block names a toolchain or a
// user-scoped package.
func podSpecHasToolchains(spec *podSpec) bool {
	for _, u := range spec.Users {
		if len(u.Toolchains) > 0 || len(u.Packages) > 0 {
			return true
		}
	}
	return false
}

// podApplyToolchains asks the server to install each user's toolchains and
// user-scoped packages. The request names tools and versions; the server
// resolves them and downloads as that user.
func podApplyToolchains(cli *client.Client, users []podSpecUser, dryRun bool) (map[string]map[string]string, []error) {
	var reqs []podpkg.ToolchainUserReq
	for _, u := range users {
		if len(u.Toolchains) == 0 && len(u.Packages) == 0 {
			continue
		}
		reqs = append(reqs, podpkg.ToolchainUserReq{Name: u.Name, Toolchains: u.Toolchains, Packages: u.Packages})
	}
	if len(reqs) == 0 {
		return nil, nil
	}
	results, failed, err := cli.PodToolchains(podpkg.ToolchainRequest{Apply: true, DryRun: dryRun, Users: reqs},
		func(ev client.ServerStreamEvent) {
			if ev.Type == "log" && ev.Message != "" {
				fmt.Println("  " + ev.Message)
			}
		})
	if err != nil {
		return nil, []error{fmt.Errorf("toolchains: %w", err)}
	}
	dirs := map[string]map[string]string{}
	var errs []error
	for _, u := range results {
		for _, tc := range u.Toolchains {
			if tc.Dir != "" {
				if dirs[u.Name] == nil {
					dirs[u.Name] = map[string]string{}
				}
				dirs[u.Name][tc.Tool] = tc.Dir
			}
			if !tc.OK {
				errs = append(errs, fmt.Errorf("user %s: toolchain %s %s is not installed", u.Name, tc.Tool, tc.Requested))
			}
		}
		for _, p := range u.Packages {
			if !p.OK {
				errs = append(errs, fmt.Errorf("user %s: package %s is not installed", u.Name, p.Name))
			}
		}
	}
	if failed > 0 && len(errs) == 0 {
		errs = append(errs, fmt.Errorf("%d toolchain item(s) failed", failed))
	}
	return dirs, errs
}

// podApplyInstalls builds each `{cmd, local}` once and uploads it to every user
// block that asks for it: the same source builds one binary for all of them.
func podApplyInstalls(cli *client.Client, spec *podSpec, dryRun bool) []error {
	type target struct {
		user string
		cmd  string
	}
	bySource := map[string][]target{}
	var sources []string
	for _, u := range spec.Users {
		for _, inst := range u.Installs {
			local := expandHome(inst.Local)
			if _, seen := bySource[local+"|"+inst.Cmd]; !seen {
				key := local + "|" + inst.Cmd
				if _, known := bySource[key]; !known {
					sources = append(sources, key)
				}
			}
			key := local + "|" + inst.Cmd
			bySource[key] = append(bySource[key], target{user: u.Name, cmd: inst.Cmd})
		}
	}
	var errs []error
	for _, key := range sources {
		parts := strings.SplitN(key, "|", 2)
		local, cmd := parts[0], parts[1]
		if info, err := os.Stat(local); err != nil || !info.IsDir() {
			errs = append(errs, fmt.Errorf("install %s: %s is not a local checkout", cmd, local))
			continue
		}
		if dryRun {
			for _, t := range bySource[key] {
				fmt.Printf("  %-12s would build %s and install it for %s\n", cmd, local, t.user)
			}
			continue
		}
		args := []string{cmd, "--dir", local}
		// One build, then one upload per user: the same binary is placed in each
		// user's ~/.local/bin.
		if len(bySource[key]) == 1 {
			args = append(args, "--user", bySource[key][0].user)
		}
		goos, goarch, _, _ := resolveInstallTarget(cli, "", "")
		built, err := podBuildLocalCommand(cmd, local, goos, goarch)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, t := range bySource[key] {
			if err := podUploadLocalCommand(cli, cmd, built, t.user); err != nil {
				errs = append(errs, fmt.Errorf("install %s for %s: %w", cmd, t.user, err))
			}
		}
	}
	return errs
}
