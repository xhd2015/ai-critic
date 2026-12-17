package agentcli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/xhd2015/ai-critic/server/tools"
)

// fakeToolsServer answers /api/tools from a mutable state, and records every
// /api/tools/install call. Installing a tool can also install others (node
// brings npm), and a tool can be told to fail.
type fakeToolsServer struct {
	server *httptest.Server

	mu        sync.Mutex
	order     []tools.ToolInfo
	installed map[string]bool
	effects   map[string][]string
	fail      map[string]string
	calls     []string
}

func newFakeToolsServer(t *testing.T, installed []string, missing []string) *fakeToolsServer {
	t.Helper()
	f := &fakeToolsServer{installed: map[string]bool{}, effects: map[string][]string{}, fail: map[string]string{}}
	for _, n := range installed {
		f.installed[n] = true
	}
	for _, n := range missing {
		f.installed[n] = false
	}
	// The fake catalog: the common names the tests exercise, in catalog order,
	// plus two tools that are not common to prove they are filtered out.
	for _, spec := range []struct{ name, category string }{
		{"git", tools.CategoryFoundation}, {"go", tools.CategoryLanguage},
		{"node", tools.CategoryLanguage}, {"npm", tools.CategoryLanguage},
		{"kool", tools.CategoryCoding}, {"chromium", tools.CategoryTesting},
		{"docker", tools.CategoryVirtualization}, {"claude", tools.CategoryCoding},
	} {
		f.order = append(f.order, tools.ToolInfo{
			Name: spec.name, Category: spec.category,
			AutoInstallCmd: "install " + spec.name,
			InstallLinux:   "install " + spec.name,
			Version:        spec.name + "-1.0",
			Path:           "/usr/bin/" + spec.name,
		})
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeToolsServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/tools":
		f.mu.Lock()
		resp := tools.ToolsResponse{OS: "linux"}
		for _, t := range f.order {
			t.Installed = f.installed[t.Name]
			resp.Tools = append(resp.Tools, t)
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	case "/api/tools/install":
		name := r.URL.Query().Get("name")
		f.mu.Lock()
		f.calls = append(f.calls, name)
		failMsg := f.fail[name]
		var effects []string
		if failMsg == "" {
			f.installed[name] = true
			effects = f.effects[name]
			for _, e := range effects {
				f.installed[e] = true
			}
		}
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if failMsg != "" {
			_, _ = w.Write([]byte("data: {\"type\":\"error\",\"message\":\"" + failMsg + "\"}\n\n"))
			flusher.Flush()
			return
		}
		_, _ = w.Write([]byte("data: {\"type\":\"log\",\"message\":\"installing " + name + "\"}\n\n"))
		flusher.Flush()
		_, _ = w.Write([]byte("data: {\"type\":\"done\"}\n\n"))
		flusher.Flush()
	default:
		http.NotFound(w, r)
	}
}

func runToolsCLI(t *testing.T, srvURL string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut strings.Builder
	full := append([]string{"--server", srvURL, "--token", "tok", "tools"}, args...)
	err = RunWithWriters(RemoteProfile(), full, &out, &errOut)
	return out.String(), errOut.String(), err
}

// TestToolsCommonList: the list is the common set only, with installed state,
// and the non-common entries (docker, claude) stay out.
func TestToolsCommonList(t *testing.T) {
	f := newFakeToolsServer(t, []string{"git", "go", "docker"}, []string{"node", "npm", "kool", "chromium", "claude"})
	stdout, _, err := runToolsCLI(t, f.server.URL, "common", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "common   6 tools on linux") {
		t.Fatalf("header = %q", stdout)
	}
	for _, want := range []string{"git        foundation   installed", "kool       coding       missing"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("list missing %q:\n%s", want, stdout)
		}
	}
	for _, banned := range []string{"docker", "claude"} {
		if strings.Contains(stdout, banned) {
			t.Fatalf("the list shows %s, which is not common:\n%s", banned, stdout)
		}
	}
	if !strings.Contains(stdout, "installed 2, missing 4 (of 6)") {
		t.Fatalf("summary = %q", stdout)
	}
	if !strings.Contains(stdout, "tools common install") {
		t.Fatalf("missing hint = %q", stdout)
	}
}

// TestToolsCommonListJSON: the machine-readable form carries the same selection.
func TestToolsCommonListJSON(t *testing.T) {
	f := newFakeToolsServer(t, []string{"git"}, []string{"node", "npm", "kool", "chromium", "go", "docker", "claude"})
	stdout, _, err := runToolsCLI(t, f.server.URL, "common", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got toolsListJSON
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
	if got.OS != "linux" || got.Installed != 1 || len(got.Common) != 6 {
		t.Fatalf("json = %+v", got)
	}
	for _, tool := range got.Common {
		if tool.Name == "docker" || tool.Name == "claude" {
			t.Fatalf("a non-common tool in the JSON: %+v", tool)
		}
	}
	if strings.Join(got.Missing, ",") != "go,node,npm,kool,chromium" {
		t.Fatalf("missing = %v", got.Missing)
	}
}

// TestToolsCommonInstall: only the missing common tools are installed, in
// catalog order; npm arrives with node and is not installed on its own.
func TestToolsCommonInstall(t *testing.T) {
	f := newFakeToolsServer(t, []string{"git"}, []string{"node", "npm", "kool", "chromium", "go", "docker", "claude"})
	f.effects["node"] = []string{"npm"}

	stdout, stderr, err := runToolsCLI(t, f.server.URL, "common", "install")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "go,node,kool,chromium" {
		t.Fatalf("install calls = %q", got)
	}
	if strings.Contains(strings.Join(f.calls, ","), "docker") || strings.Contains(strings.Join(f.calls, ","), "claude") {
		t.Fatalf("installed a non-common tool: %v", f.calls)
	}
	if !strings.Contains(stdout, "installing\n  node       $ install node") {
		t.Fatalf("missing the install line:\n%s", stdout)
	}
	if !strings.Contains(stdout, "satisfied   (installed with another tool)") {
		t.Fatalf("npm should be satisfied by node:\n%s", stdout)
	}
	if !strings.Contains(stdout, "installed 4, satisfied 1, failed 0, skipped 0 (of 5 missing)") {
		t.Fatalf("summary = %q", stdout)
	}
	if stderr != "" {
		t.Fatalf("stderr = %q", stderr)
	}
}

// TestToolsCommonInstallFailure: a failed install is named, reported, and the
// run still tries the rest; the command fails because a promised tool is absent.
func TestToolsCommonInstallFailure(t *testing.T) {
	f := newFakeToolsServer(t, []string{"git", "go", "node", "npm"}, []string{"kool", "chromium"})
	f.fail["kool"] = "exit status 1: go: command not found"

	stdout, _, err := runToolsCLI(t, f.server.URL, "common", "install")
	if err == nil || !strings.Contains(err.Error(), "1 of 2 common tools were not installed: kool") {
		t.Fatalf("err = %v", err)
	}
	if strings.Join(f.calls, ",") != "kool,chromium" {
		t.Fatalf("install calls = %v (the rest must still be tried)", f.calls)
	}
	if !strings.Contains(stdout, "failed      exit status 1: go: command not found") {
		t.Fatalf("missing the failure line:\n%s", stdout)
	}
	if !strings.Contains(stdout, "installed 1, satisfied 0, failed 1, skipped 0 (of 2 missing)") {
		t.Fatalf("summary = %q", stdout)
	}
}

// TestToolsCommonInstallNotAutoInstallable: a tool with no install command is
// skipped with a warning and makes the command fail (it was promised).
func TestToolsCommonInstallNotAutoInstallable(t *testing.T) {
	f := newFakeToolsServer(t, []string{"git", "go", "node", "npm", "kool"}, []string{"chromium"})
	// Give chromium no install command.
	for i := range f.order {
		if f.order[i].Name == "chromium" {
			f.order[i].AutoInstallCmd = ""
			f.order[i].InstallLinux = "Download from https://example.test/chromium"
		}
	}
	stdout, stderr, err := runToolsCLI(t, f.server.URL, "common", "install")
	if err == nil || !strings.Contains(err.Error(), "chromium") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("installed something: %v", f.calls)
	}
	if !strings.Contains(stderr, "warning: chromium cannot be installed automatically") {
		t.Fatalf("warning = %q", stderr)
	}
	if !strings.Contains(stdout, "installed 0, satisfied 0, failed 0, skipped 1 (of 1 missing)") {
		t.Fatalf("summary = %q", stdout)
	}
}

// TestToolsCommonInstallDryRun: the plan names what would be installed and how,
// and nothing is installed.
func TestToolsCommonInstallDryRun(t *testing.T) {
	f := newFakeToolsServer(t, []string{"git"}, []string{"go", "node", "npm", "kool", "chromium"})
	stdout, _, err := runToolsCLI(t, f.server.URL, "common", "install", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("dry run installed %v", f.calls)
	}
	for _, want := range []string{"would install 5 of 6: go, node, npm, kool, chromium", "  kool       $ install kool"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("plan missing %q:\n%s", want, stdout)
		}
	}
}

// TestToolsCommonNothingToInstall: a complete server says so and exits clean.
func TestToolsCommonNothingToInstall(t *testing.T) {
	f := newFakeToolsServer(t, []string{"git", "go", "node", "npm", "kool", "chromium"}, nil)
	stdout, _, err := runToolsCLI(t, f.server.URL, "common", "install")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout, "common   0 missing of 6 — nothing to install") {
		t.Fatalf("stdout = %q", stdout)
	}
}

// TestToolsErrors: an unknown group or action is a message, not a usage dump.
func TestToolsErrors(t *testing.T) {
	f := newFakeToolsServer(t, nil, nil)
	if _, _, err := runToolsCLI(t, f.server.URL, "other", "list"); err == nil || !strings.Contains(err.Error(), `unknown tools group "other"`) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := runToolsCLI(t, f.server.URL, "common", "install", "extra"); err == nil || !strings.Contains(err.Error(), "takes one action") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := runToolsCLI(t, f.server.URL, "common", "list", "--dry-run"); err == nil || !strings.Contains(err.Error(), "--dry-run is for install only") {
		t.Fatalf("err = %v", err)
	}
}

// TestToolsHelp: the help names the group, the two actions and what --dry-run
// does.
func TestToolsHelp(t *testing.T) {
	var stdout, stderr strings.Builder
	err := RunWithWriters(RemoteProfile(), []string{"tools", "--help"}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	got := stdout.String()
	for _, want := range []string{"tools <group> [action]", "common", "list", "install", "--dry-run", "foundation and language"} {
		if !strings.Contains(got, want) {
			t.Fatalf("help missing %q:\n%s", want, got)
		}
	}
}
