package agentcli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xhd2015/ai-critic/server/tools"
)

// fakePodServer fakes the three endpoints pod talks to: the info all stream, the
// tool catalog, and exec.
type fakePodServer struct {
	server *httptest.Server

	mu           sync.Mutex
	infoDoc      map[string]any
	tools        []tools.ToolInfo
	execCalls    [][]string
	execCode     int
	execStdout   string
	installCalls []string
	installFail  map[string]bool
	created      map[string]bool
	profiles     map[string]map[string]string
	toolchains   map[string]map[string]string
}

// handleUsers answers the account endpoint: it records what was asked and marks
// the accounts as present, the way the server would after useradd.
func (f *fakePodServer) handleUsers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun bool `json:"dry_run"`
		Users  []struct {
			Name   string   `json:"name"`
			Groups []string `json:"groups"`
			Shell  string   `json:"shell"`
		} `json:"users"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	type result struct {
		Name    string   `json:"name"`
		Existed bool     `json:"existed"`
		Created bool     `json:"created"`
		OK      bool     `json:"ok"`
		Groups  []string `json:"groups_added,omitempty"`
	}
	var results []result
	for _, u := range req.Users {
		f.mu.Lock()
		already := f.created[u.Name]
		if !req.DryRun && !already {
			if f.created == nil {
				f.created = map[string]bool{}
			}
			f.created[u.Name] = true
			f.addScope(u.Name)
		}
		f.mu.Unlock()
		if req.DryRun {
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"log","message":"user      would create `+u.Name+`","verbatim":true}`)
			results = append(results, result{Name: u.Name, OK: true})
			continue
		}
		if already {
			fmt.Fprintf(w, "data: %s\n\n", `{"type":"log","message":"user      `+u.Name+` already exists","verbatim":true}`)
			results = append(results, result{Name: u.Name, Existed: true, OK: true})
			continue
		}
		fmt.Fprintf(w, "data: %s\n\n", `{"type":"log","message":"user      created `+u.Name+`","verbatim":true}`)
		results = append(results, result{Name: u.Name, Created: true, OK: true, Groups: u.Groups})
	}
	flusher.Flush()
	done, _ := json.Marshal(map[string]any{"type": "done", "document": map[string]any{"users": results, "dry_run": req.DryRun}})
	fmt.Fprintf(w, "data: %s\n\n", done)
	flusher.Flush()
}

// handleProfile answers the login-environment endpoint from the state this fake
// keeps, so a test can pretend a profile took effect.
func (f *fakePodServer) handleProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Apply  bool `json:"apply"`
		DryRun bool `json:"dry_run"`
		Users  []struct {
			Name string            `json:"name"`
			Env  map[string]string `json:"env"`
			Path []string          `json:"path"`
		} `json:"users"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	type profile struct {
		Name         string            `json:"name"`
		Home         string            `json:"home"`
		ProbeShell   string            `json:"probe_shell,omitempty"`
		Env          map[string]string `json:"env,omitempty"`
		Path         []string          `json:"path,omitempty"`
		StillMissing []string          `json:"still_missing,omitempty"`
		Effective    bool              `json:"effective"`
		Patched      []string          `json:"patched,omitempty"`
	}
	var out []profile
	for _, u := range req.Users {
		p := profile{Name: u.Name, Home: "/work/users/" + u.Name, Effective: true, ProbeShell: "bash"}
		f.mu.Lock()
		observed := f.profiles[u.Name]
		if observed == nil && !req.DryRun && req.Apply {
			observed = map[string]string{}
			f.profiles[u.Name] = observed
		}
		f.mu.Unlock()
		for k, v := range observed {
			if p.Env == nil {
				p.Env = map[string]string{}
			}
			p.Env[k] = v
		}
		for k := range u.Env {
			if _, ok := observed[k]; !ok && !req.DryRun {
				p.StillMissing = append(p.StillMissing, "env "+k)
				p.Effective = false
			}
		}
		if !req.DryRun && req.Apply {
			p.Patched = []string{"/work/users/" + u.Name + "/.bash_profile"}
		}
		out = append(out, p)
	}
	flusher.Flush()
	done, _ := json.Marshal(map[string]any{"type": "done", "document": map[string]any{"users": out}})
	fmt.Fprintf(w, "data: %s\n\n", done)
	flusher.Flush()
}

// handleToolchains answers the toolchain endpoint from what this fake holds.
func (f *fakePodServer) handleToolchains(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Apply  bool `json:"apply"`
		DryRun bool `json:"dry_run"`
		Users  []struct {
			Name       string            `json:"name"`
			Toolchains map[string]string `json:"toolchains"`
			Packages   []string          `json:"packages"`
		} `json:"users"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	type tc struct {
		Tool      string `json:"tool"`
		Requested string `json:"requested,omitempty"`
		Resolved  string `json:"resolved,omitempty"`
		Dir       string `json:"dir"`
		OK        bool   `json:"ok"`
	}
	type pkg struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	}
	type user struct {
		Name       string `json:"name"`
		Home       string `json:"home"`
		Toolchains []tc   `json:"toolchains,omitempty"`
		Packages   []pkg  `json:"packages,omitempty"`
	}
	var out []user
	for _, u := range req.Users {
		cu := user{Name: u.Name, Home: "/work/users/" + u.Name}
		if !req.Apply {
			// Observe: what the fake says the user has.
			f.mu.Lock()
			for tool, version := range f.toolchains[u.Name] {
				cu.Toolchains = append(cu.Toolchains, tc{Tool: tool, Resolved: version, Dir: "/work/users/" + u.Name + "/toolchains/" + tool, OK: true})
			}
			f.mu.Unlock()
			out = append(out, cu)
			continue
		}
		for tool, want := range u.Toolchains {
			resolved := want
			if want == "1.19" {
				resolved = "1.19.13"
			}
			if want == "24" {
				resolved = "24.22.3"
			}
			ok := true
			if !req.DryRun {
				f.mu.Lock()
				if f.toolchains == nil {
					f.toolchains = map[string]map[string]string{}
				}
				if f.toolchains[u.Name] == nil {
					f.toolchains[u.Name] = map[string]string{}
				}
				f.toolchains[u.Name][tool] = resolved
				f.mu.Unlock()
			}
			cu.Toolchains = append(cu.Toolchains, tc{Tool: tool, Requested: want, Resolved: resolved, Dir: "/work/users/" + u.Name + "/toolchains/" + tool, OK: ok})
		}
		for _, name := range u.Packages {
			cu.Packages = append(cu.Packages, pkg{Name: name, OK: true})
		}
		out = append(out, cu)
	}
	flusher.Flush()
	done, _ := json.Marshal(map[string]any{"type": "done", "document": map[string]any{"users": out, "dry_run": req.DryRun}})
	fmt.Fprintf(w, "data: %s\n\n", done)
	flusher.Flush()
}

// addScope makes a created user visible in the next info all document, the way
// the real server would report them. The caller holds f.mu.
func (f *fakePodServer) addScope(name string) {
	scopes, _ := f.infoDoc["tools"].(map[string]any)["scopes"].([]any)
	f.infoDoc["tools"].(map[string]any)["scopes"] = append(scopes, map[string]any{
		"user": name, "uid": 1002, "home": "/work/users/" + name, "shell": "/bin/bash",
		"tools": []any{}, "missing": []any{},
	})
}

func newFakePodServer(t *testing.T) *fakePodServer {
	t.Helper()
	f := &fakePodServer{
		infoDoc: map[string]any{
			"collected_at": "2026-12-17T12:00:00+08:00",
			"duration_ms":  3421,
			"os":           map[string]any{"os": map[string]any{"id": "debian", "version_id": "11"}},
			"repos":        map[string]any{"repos": []any{map[string]any{"name": "demo", "path": "/work/repos/demo"}}},
			"worktrees": map[string]any{"repos": []any{
				map[string]any{
					"name": "demo", "path": "/work/repos/demo",
					"worktrees": []any{
						map[string]any{"path": "/work/users/u/proj/demo", "branch": "master", "head": "aaaa",
							"owner": map[string]any{"source": "/Users/me/proj/demo", "user": "u", "host": "mac", "recorded_at": "2026-12-16T10:00:00+08:00"}},
						map[string]any{"path": "/work/users/u/proj/demo/sub/lib", "branch": "master", "head": "bbbb",
							"owner": map[string]any{"source": "/Users/me/proj/demo/sub/lib", "user": "u", "host": "mac"}},
					},
				},
			}},
			"tools": map[string]any{"scopes": []any{
				map[string]any{"user": "u", "uid": 1001, "home": "/work/users/u", "shell": "/bin/bash",
					"tools":   []any{map[string]any{"name": "git", "path": "/usr/bin/git"}, map[string]any{"name": "go", "path": "/usr/local/bin/go"}},
					"missing": []any{"jq"}},
			}},
		},
		tools: []tools.ToolInfo{
			{Name: "git", Category: tools.CategoryFoundation, Installed: true},
			{Name: "go", Category: tools.CategoryLanguage, Installed: true},
			{Name: "jq", Category: tools.CategoryFoundation, AutoInstallCmd: "install jq"},
			{Name: "kool", Category: tools.CategoryCoding, Installed: true},
			{Name: "chromium", Category: tools.CategoryTesting, Installed: true},
			{Name: "docker", Category: tools.CategoryVirtualization, AutoInstallCmd: "install docker"},
		},
		installFail: map[string]bool{},
		profiles:    map[string]map[string]string{},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakePodServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/remote-agent/pod/toolchains/stream":
		f.handleToolchains(w, r)
	case "/api/remote-agent/pod/users/stream":
		f.handleUsers(w, r)
	case "/api/remote-agent/pod/profile/stream":
		f.handleProfile(w, r)
	case "/ping":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("pong"))
	case "/api/remote-agent/info/all/stream":
		f.mu.Lock()
		doc := f.infoDoc
		f.mu.Unlock()
		payload, _ := json.Marshal(map[string]any{"type": "done", "document": doc})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", payload)
	case "/api/tools":
		f.mu.Lock()
		list := append([]tools.ToolInfo(nil), f.tools...)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tools.ToolsResponse{OS: "linux", Tools: list})
	case "/api/tools/install":
		name := r.URL.Query().Get("name")
		f.mu.Lock()
		f.installCalls = append(f.installCalls, name)
		fail := f.installFail[name]
		for i := range f.tools {
			if f.tools[i].Name == name && !fail {
				f.tools[i].Installed = true
			}
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if fail {
			fmt.Fprint(w, "data: {\"type\":\"error\",\"message\":\"boom\"}\n\n")
			return
		}
		fmt.Fprintf(w, "data: {\"type\":\"log\",\"message\":\"installing %s\"}\n\n", name)
		fmt.Fprint(w, "data: {\"type\":\"done\"}\n\n")
	case "/api/exec":
		var req struct {
			Argv []string `json:"argv"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		joined := strings.Join(req.Argv, " ")
		f.mu.Lock()
		f.execCalls = append(f.execCalls, req.Argv)
		code := f.execCode
		stdout := f.execStdout
		switch {
		case strings.Contains(joined, "id -u 'new-user'"):
			if f.created["new-user"] {
				code = 0
			} else {
				code = 1
			}
		case strings.Contains(joined, "useradd") && strings.Contains(joined, "new-user"):
			if f.created == nil {
				f.created = map[string]bool{}
			}
			f.created["new-user"] = true
			code = 0
			f.addScope("new-user")
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		if stdout != "" {
			payload, _ := json.Marshal(map[string]any{"type": "stdout", "data": stdout})
			fmt.Fprintf(w, "%s\n", payload)
		}
		payload, _ := json.Marshal(map[string]any{"type": "exit", "code": code})
		fmt.Fprintf(w, "%s\n", payload)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakePodServer) execArgs() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.execCalls))
	copy(out, f.execCalls)
	return out
}

// podEnv pins HOME for one test: the data dir is <home>/.ai-critic, so every
// command of the test must see the same home.
func podEnv(t *testing.T, f *fakePodServer) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func runPodCLI(t *testing.T, srvURL string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut strings.Builder
	full := append([]string{"--server", srvURL, "--token", "tok", "pod"}, args...)
	err = RunWithWriters(RemoteProfile(), full, &out, &errOut)
	return out.String(), errOut.String(), err
}

func podDirForTest(t *testing.T, srvURL string) string {
	t.Helper()
	home := os.Getenv("HOME")
	return filepath.Join(home, ".ai-critic", "servers", sanitizeServerID(srvURL))
}

// TestPodPullWritesStateAndBackup: pull writes the state under the data dir and,
// with --backup, keeps a timestamped copy; the spec side is untouched.
func TestPodPullWritesStateAndBackup(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	stdout, _, err := runPodCLI(t, f.server.URL, "pull", "--backup")
	if err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	data, err := os.ReadFile(filepath.Join(dir, "pod-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st podState
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	if st.Kind != podStateKind || st.Server.ID != sanitizeServerID(f.server.URL) {
		t.Fatalf("state = %+v", st)
	}
	if len(st.Users) != 1 || st.Users[0].Name != "u" || len(st.Checkouts) != 2 {
		t.Fatalf("users=%+v checkouts=%+v", st.Users, st.Checkouts)
	}
	top, nested := st.Checkouts[0], st.Checkouts[1]
	if top.Local != "/Users/me/proj/demo" || top.Nested {
		t.Fatalf("top = %+v", top)
	}
	if !nested.Nested || nested.Parent != top.Local {
		t.Fatalf("nested = %+v", nested)
	}
	if st.Tools.Common.Missing[0] != "jq" {
		t.Fatalf("common = %+v", st.Tools.Common)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	backups := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "pod-state-") && strings.HasSuffix(e.Name(), ".json") {
			backups++
		}
	}
	if backups != 1 {
		t.Fatalf("backups = %d, want 1\n%s", backups, stdout)
	}
	if !strings.Contains(stdout, "collected") || !strings.Contains(stdout, "backup     ") {
		t.Fatalf("stdout = %q", stdout)
	}
}

// TestPodInitDraftsSpec: init writes a spec from the state; a second init refuses
// to overwrite without --force.
func TestPodInitDraftsSpec(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runPodCLI(t, f.server.URL, "init")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "wrote") || !strings.Contains(stdout, "1 checkouts") {
		t.Fatalf("stdout = %q", stdout)
	}
	dir := podDirForTest(t, f.server.URL)
	spec, err := loadPodSpec(filepath.Join(dir, "pod-spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Tools == nil || !spec.Tools.Common {
		t.Fatalf("spec tools = %+v", spec.Tools)
	}
	if len(spec.Users) != 1 || spec.Users[0].Name != "u" || len(spec.Users[0].Groups) == 0 {
		t.Fatalf("spec users = %+v", spec.Users)
	}
	// The nested checkout is covered by its parent and left out of the draft.
	if got := podSpecCheckoutCount(spec); got != 1 {
		t.Fatalf("spec checkouts = %+v", spec.Users)
	}
	if len(spec.Users[0].Checkouts) != 1 || spec.Users[0].Checkouts[0].Local != "/Users/me/proj/demo" {
		t.Fatalf("user checkouts = %+v", spec.Users[0].Checkouts)
	}

	if _, _, err := runPodCLI(t, f.server.URL, "init"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second init err = %v", err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init", "--force"); err != nil {
		t.Fatalf("--force init: %v", err)
	}
}

// TestPodShowComparesSpecAndState: show names the drift; --json carries both
// halves of the document.
func TestPodShowComparesSpecAndState(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init"); err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	specPath := filepath.Join(dir, "pod-spec.json")
	spec, _ := loadPodSpec(specPath)
	spec.Users = append(spec.Users, podSpecUser{Name: "missing-user", Groups: []string{"dev"}})
	spec.Tools.Extra = []string{"docker"}
	spec.Users[0].Checkouts = append(spec.Users[0].Checkouts, podSpecCheckout{Local: "/Users/me/other"})
	if _, err := writePodJSON(specPath, spec); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := runPodCLI(t, f.server.URL, "show")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`user "missing-user" is missing`,
		`common tool "jq" is not installed`,
		`extra tool "docker" is not installed`,
		`checkout "/Users/me/other" (user u) is not mirrored`,
		"drift    4 finding(s)",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("show missing %q:\n%s", want, stdout)
		}
	}

	jsonOut, _, err := runPodCLI(t, f.server.URL, "show", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &doc); err != nil {
		t.Fatalf("json: %v\n%s", err, jsonOut)
	}
	if doc["spec"] == nil || doc["observed"] == nil {
		t.Fatalf("doc = %+v", doc)
	}
	if drift, _ := doc["drift"].([]any); len(drift) != 4 {
		t.Fatalf("drift = %v", doc["drift"])
	}
}

// TestPodShowClean: a spec that matches the state says so.
func TestPodShowClean(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init"); err != nil {
		t.Fatal(err)
	}
	// The draft names the common set as a whole; make the fake's common set
	// complete so the draft is honest.
	f.mu.Lock()
	f.tools = append(f.tools, tools.ToolInfo{Name: "chromium", Category: tools.CategoryTesting, Installed: true})
	f.mu.Unlock()
	// The draft's common=true asks for the whole 18; only state's missing list
	// matters here, and the fake's common names are not all installed.
	dir := podDirForTest(t, f.server.URL)
	specPath := filepath.Join(dir, "pod-spec.json")
	spec, _ := loadPodSpec(specPath)
	spec.Tools = nil // only the users and checkouts, which the fake matches
	if _, err := writePodJSON(specPath, spec); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := runPodCLI(t, f.server.URL, "show")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "drift    none") {
		t.Fatalf("stdout = %q", stdout)
	}
}

// TestPodApplyDryRun: nothing is created and nothing installed; the plan names it.
func TestPodApplyDryRun(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init"); err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	specPath := filepath.Join(dir, "pod-spec.json")
	spec, _ := loadPodSpec(specPath)
	spec.Users = append(spec.Users, podSpecUser{Name: "new-user", Groups: []string{"dev"}})
	spec.Tools = &podSpecTools{Extra: []string{"docker"}}
	spec.Users[0].Checkouts = nil
	if _, err := writePodJSON(specPath, spec); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := runPodCLI(t, f.server.URL, "apply", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[1/8] server",
		"would create new-user",
		"would install",
		"skipped (dry run)",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("apply output missing %q:\n%s", want, stdout)
		}
	}
	for _, argv := range f.execArgs() {
		joined := strings.Join(argv, " ")
		if strings.Contains(joined, "useradd") || strings.Contains(joined, "usermod") {
			t.Fatalf("dry run changed the server: %v", argv)
		}
	}
	if len(f.installCalls) != 0 {
		t.Fatalf("dry run installed: %v", f.installCalls)
	}
}

// TestPodApplyCreatesUserAndInstallsExtra: apply converges users and the extra
// tools, then verifies.
func TestPodApplyCreatesUserAndInstallsExtra(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init"); err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	specPath := filepath.Join(dir, "pod-spec.json")
	spec, _ := loadPodSpec(specPath)
	spec.Users = append(spec.Users, podSpecUser{Name: "new-user", Groups: []string{"dev"}})
	spec.Tools = &podSpecTools{Extra: []string{"docker"}}
	spec.Users[0].Checkouts = nil
	f.mu.Lock()
	f.infoDoc["worktrees"] = map[string]any{"repos": []any{}}
	f.mu.Unlock()
	if _, err := writePodJSON(specPath, spec); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := runPodCLI(t, f.server.URL, "apply")
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, stdout)
	}
	if !strings.Contains(stdout, "created new-user") {
		t.Fatalf("stdout = %q", stdout)
	}
	if len(f.installCalls) != 1 || f.installCalls[0] != "docker" {
		t.Fatalf("install calls = %v", f.installCalls)
	}
	if !strings.Contains(stdout, "converged") {
		t.Fatalf("stdout = %q", stdout)
	}
}

// TestPodApplyReportsFailure: a tool that cannot be installed fails the command,
// and the other steps still run.
func TestPodApplyReportsFailure(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init"); err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	specPath := filepath.Join(dir, "pod-spec.json")
	spec, _ := loadPodSpec(specPath)
	spec.Users = nil
	spec.Tools = &podSpecTools{Extra: []string{"docker", "jq"}}
	for i := range spec.Users {
		spec.Users[i].Checkouts = nil
	}
	if _, err := writePodJSON(specPath, spec); err != nil {
		t.Fatal(err)
	}
	f.installFail["docker"] = true

	_, _, err := runPodCLI(t, f.server.URL, "apply")
	if err == nil || !strings.Contains(err.Error(), "docker") {
		t.Fatalf("err = %v", err)
	}
	if len(f.installCalls) != 2 {
		t.Fatalf("install calls = %v (the rest must still be tried)", f.installCalls)
	}
}

// TestPodUnknownAction: a wrong action names the ones that exist.
func TestPodUnknownAction(t *testing.T) {
	f := newFakePodServer(t)
	if _, _, err := runPodCLI(t, f.server.URL, "frobnicate"); err == nil || !strings.Contains(err.Error(), `unknown pod action "frobnicate"`) {
		t.Fatalf("err = %v", err)
	}
}

// TestPodHelp: the help names the files, the actions and the flags.
func TestPodHelp(t *testing.T) {
	var stdout, stderr strings.Builder
	if err := RunWithWriters(RemoteProfile(), []string{"pod", "--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	got := stdout.String()
	for _, want := range []string{"pod <action>", "pod-spec.json", "pod-state.json", "show", "pull", "apply", "init", "--backup", "--dry-run"} {
		if !strings.Contains(got, want) {
			t.Fatalf("help missing %q:\n%s", want, got)
		}
	}
}

// TestPodSpecValidation: a wrong version or kind is refused, and a missing spec
// says how to get one.
func TestPodSpecValidation(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "pod-spec.json")
	if _, err := loadPodSpec(missing); err == nil || !strings.Contains(err.Error(), "pod init") {
		t.Fatalf("missing spec err = %v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"version": 7, "users": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPodSpec(bad); err == nil || !strings.Contains(err.Error(), "unsupported spec version") {
		t.Fatalf("bad version err = %v", err)
	}
	if err := os.WriteFile(bad, []byte(`{"version": 1, "kind": "other"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPodSpec(bad); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("bad kind err = %v", err)
	}
}

// TestPodPullCollectsUserProfiles: the login environment the server probes lands
// in the state's users, so `pod show` can compare it with the spec.
func TestPodPullCollectsUserProfiles(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	f.mu.Lock()
	f.profiles["u"] = map[string]string{"GOROOT": "/work/users/u/tc/go1.19"}
	f.mu.Unlock()

	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	st, err := loadPodState(filepath.Join(dir, "pod-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Users) != 1 {
		t.Fatalf("users = %+v", st.Users)
	}
	if st.Users[0].Env["GOROOT"] != "/work/users/u/tc/go1.19" {
		t.Fatalf("env = %+v", st.Users[0].Env)
	}
	if st.Users[0].Probed != "bash" {
		t.Fatalf("probe shell = %q", st.Users[0].Probed)
	}
}

// TestPodInitFoldsTheProbedProfile: the draft keeps the toolchain variables,
// folds the home directory to "~", and leaves the system PATH out.
func TestPodInitFoldsTheProbedProfile(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	f.mu.Lock()
	f.profiles["u"] = map[string]string{"GOROOT": "/work/users/u/tc/go1.19"}
	f.mu.Unlock()
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init"); err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	spec, err := loadPodSpec(filepath.Join(dir, "pod-spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Users) != 1 {
		t.Fatalf("users = %+v", spec.Users)
	}
	if got := spec.Users[0].Env["GOROOT"]; got != "~/tc/go1.19" {
		t.Fatalf("env GOROOT = %q, want the home folded to ~", got)
	}
}

// TestPodEffectiveProfile: the toolchains a user block names derive GOROOT and
// the toolchain bin directories; the block's own path/env follow (and override).
func TestPodEffectiveProfile(t *testing.T) {
	u := podSpecUser{
		Name:       "modern-go",
		Toolchains: map[string]string{"go": "1.25", "node": "24"},
		Path:       []string{"~/.local/bin", "~/go/bin", "~/toolchains/go1.25/bin"},
	}
	env, path := podEffectiveProfile(u, nil)
	if env["GOROOT"] != "~/toolchains/go1.25" {
		t.Fatalf("env = %v", env)
	}
	want := []string{"~/toolchains/go1.25/bin", "~/toolchains/node-24/bin", "~/.local/bin", "~/go/bin"}
	if fmt.Sprint(path) != fmt.Sprint(want) {
		t.Fatalf("path = %v, want %v", path, want)
	}
	// A spec env key of the same name wins over the derived value.
	u.Env = map[string]string{"GOROOT": "~/custom/go"}
	env, _ = podEffectiveProfile(u, nil)
	if env["GOROOT"] != "~/custom/go" {
		t.Fatalf("env override = %v", env)
	}
	// No toolchains: only what the block names.
	env, path = podEffectiveProfile(podSpecUser{Name: "codelens-dev", Path: []string{"~/.local/bin"}}, nil)
	if len(env) != 0 || fmt.Sprint(path) != "[~/.local/bin]" {
		t.Fatalf("env=%v path=%v", env, path)
	}
}

// TestPodSpecValidate: toolchain names and versions, package names and the
// required paths are all checked before anything runs.
func TestPodSpecValidate(t *testing.T) {
	ok := &podSpec{Version: 1, Users: []podSpecUser{
		{Name: "u", Toolchains: map[string]string{"go": "1.19", "node": "24.22.3"},
			Packages:  []string{"xgo", "bun"},
			Installs:  []podSpecInstall{{Cmd: "marcus", Local: "~/spl-cli"}},
			Checkouts: []podSpecCheckout{{Local: "~/proj"}}},
	}}
	if err := validatePodSpec(ok); err != nil {
		t.Fatalf("valid spec refused: %v", err)
	}
	cases := []*podSpec{
		{Users: []podSpecUser{{Name: "u"}, {Name: "u"}}},
		{Users: []podSpecUser{{Toolchains: map[string]string{"go": "1.19"}}}},
		{Users: []podSpecUser{{Name: "u", Toolchains: map[string]string{"java": "17"}}}},
		{Users: []podSpecUser{{Name: "u", Toolchains: map[string]string{"go": "1.19.13.x"}}}},
		{Users: []podSpecUser{{Name: "u", Packages: []string{"not-a-package"}}}},
		{Users: []podSpecUser{{Name: "u", Installs: []podSpecInstall{{Cmd: "marcus"}}}}},
	}
	for i, bad := range cases {
		if err := validatePodSpec(bad); err == nil {
			t.Fatalf("case %d must be refused: %+v", i, bad)
		}
	}
}

// TestPodApplyToolchainsStep: apply asks the server for the toolchains and
// packages of each user block, and reports the ones that are not there.
func TestPodApplyToolchainsStep(t *testing.T) {
	f := newFakePodServer(t)
	podEnv(t, f)
	if _, _, err := runPodCLI(t, f.server.URL, "pull"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runPodCLI(t, f.server.URL, "init"); err != nil {
		t.Fatal(err)
	}
	dir := podDirForTest(t, f.server.URL)
	specPath := filepath.Join(dir, "pod-spec.json")
	spec, _ := loadPodSpec(specPath)
	spec.Users[0].Toolchains = map[string]string{"go": "1.19"}
	spec.Users[0].Packages = []string{"xgo"}
	for i := range spec.Users {
		spec.Users[i].Checkouts = nil
	}
	spec.Tools = nil
	if _, err := writePodJSON(specPath, spec); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := runPodCLI(t, f.server.URL, "apply", "--dry-run")
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, stdout)
	}
	if !strings.Contains(stdout, "[3/8] toolchains") {
		t.Fatalf("the toolchain step is missing:\n%s", stdout)
	}

	// A real apply installs them: the server resolved the series to a release.
	_, _, _ = runPodCLI(t, f.server.URL, "apply")
	if got := f.toolchains["u"]; got["go"] != "1.19.13" {
		t.Fatalf("toolchains = %v", f.toolchains)
	}
}
