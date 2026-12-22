package cmdapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/projects"
	"github.com/xhd2015/ai-critic/server/terminal"
	"github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd/models"
)

func TestResolveScopeForDir(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()

	scope, err := resolveScopeForDir(root, []string{root})
	if err != nil || scope.FixedDir != canonicalPath(root) {
		t.Fatalf("root: %+v %v", scope, err)
	}
	if scope.Key == "" || scope.Key[:4] != "dir-" {
		t.Fatalf("root key = %q", scope.Key)
	}
	if _, err := resolveScopeForDir(sub, []string{root}); err != nil {
		t.Fatalf("subdir: %v", err)
	}
	if _, err := resolveScopeForDir(outside, []string{root}); err == nil {
		t.Fatal("outside directory accepted")
	}

	// A symlink inside the project that resolves outside must be rejected.
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err == nil {
		if _, err := resolveScopeForDir(link, []string{root}); err == nil {
			t.Fatal("symlink escape accepted")
		}
	}

	if _, err := resolveDirScope(context.Background(), models.Target{SessionID: 7}); err == nil {
		t.Fatal("session target accepted")
	}
}

func TestResolveDirScopeUsesRoots(t *testing.T) {
	workspace := t.TempDir()
	other := t.TempDir()
	setTestRoots(t, []string{workspace}, "test-roots")

	scope, err := resolveDirScope(context.Background(), models.Target{Dir: workspace})
	if err != nil || scope.FixedDir != canonicalPath(workspace) {
		t.Fatalf("workspace: %+v %v", scope, err)
	}
	if _, err := resolveDirScope(context.Background(), models.Target{Dir: other}); err == nil {
		t.Fatal("unregistered directory accepted")
	}
}

func TestResolveDirScopeAllowsHome(t *testing.T) {
	home := t.TempDir()
	sub := filepath.Join(home, "workspace")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	setTestRoots(t, nil, "test-home-scope")
	stubHome(t, home)

	for _, dir := range []string{home, sub} {
		scope, err := resolveDirScope(context.Background(), models.Target{Dir: dir})
		if err != nil || scope.FixedDir != canonicalPath(dir) {
			t.Fatalf("home scope %q: %+v %v", dir, scope, err)
		}
	}
	if _, err := resolveDirScope(context.Background(), models.Target{Dir: outside}); err == nil {
		t.Fatal("directory outside home accepted without a project")
	}
}

func TestWorktreeRootsCached(t *testing.T) {
	projectRoot := t.TempDir()
	worktree := t.TempDir()
	calls := 0
	stubHome(t, t.TempDir())

	oldLoad := loadProjectRoots
	oldVersion := projectRootsVersion
	oldWorktrees := loadWorktrees
	loadProjectRoots = func() ([]string, error) { return []string{projectRoot}, nil }
	projectRootsVersion = func() string { return "test-worktree-cache" }
	loadWorktrees = func(string) ([]projects.WorktreeInfo, error) {
		calls++
		return []projects.WorktreeInfo{{Path: worktree}}, nil
	}
	resetRootsCache()
	t.Cleanup(func() {
		loadProjectRoots = oldLoad
		projectRootsVersion = oldVersion
		loadWorktrees = oldWorktrees
		resetRootsCache()
	})

	for i := 0; i < 2; i++ {
		if _, err := resolveDirScope(context.Background(), models.Target{Dir: worktree}); err != nil {
			t.Fatalf("worktree resolve %d: %v", i, err)
		}
	}
	if calls != 1 {
		t.Fatalf("worktree loader calls = %d, want 1", calls)
	}

	if _, err := resolveDirScope(context.Background(), models.Target{Dir: projectRoot}); err != nil {
		t.Fatalf("project root resolve: %v", err)
	}
	if calls != 1 {
		t.Fatalf("project root resolve called worktree loader: calls=%d", calls)
	}
}

func TestProjectRootsRefreshOnVersionChange(t *testing.T) {
	rootOne := t.TempDir()
	rootTwo := t.TempDir()
	version := "v1"
	stubHome(t, t.TempDir())

	oldLoad := loadProjectRoots
	oldVersion := projectRootsVersion
	oldWorktrees := loadWorktrees
	loadProjectRoots = func() ([]string, error) {
		if version == "v1" {
			return []string{rootOne}, nil
		}
		return []string{rootOne, rootTwo}, nil
	}
	projectRootsVersion = func() string { return version }
	loadWorktrees = func(string) ([]projects.WorktreeInfo, error) { return nil, nil }
	resetRootsCache()
	t.Cleanup(func() {
		loadProjectRoots = oldLoad
		projectRootsVersion = oldVersion
		loadWorktrees = oldWorktrees
		resetRootsCache()
	})

	if _, err := resolveDirScope(context.Background(), models.Target{Dir: rootTwo}); err == nil {
		t.Fatal("rootTwo accepted before it was registered")
	}
	version = "v2"
	if _, err := resolveDirScope(context.Background(), models.Target{Dir: rootTwo}); err != nil {
		t.Fatalf("rootTwo after version change: %v", err)
	}
}

func TestAppendExtraPathsAndShell(t *testing.T) {
	env := appendExtraPaths([]string{"PATH=/usr/bin", "HOME=/tmp"}, []string{"/opt/bin", "/usr/local/bin"})
	if got := envValue(env, "PATH"); !strings.HasPrefix(got, "/opt/bin"+string(os.PathListSeparator)+"/usr/local/bin") {
		t.Fatalf("PATH = %q", got)
	}
	if got := setEnv(env, "SHELL", "/bin/bash"); envValue(got, "SHELL") != "/bin/bash" {
		t.Fatalf("SHELL not set: %v", got)
	}
	prev := config.DataDir
	config.DataDir = t.TempDir()
	terminal.SetConfigFile(filepath.Join(config.DataDir, "terminal-config.json"))
	t.Cleanup(func() {
		config.DataDir = prev
		terminal.SetConfigFile(config.TerminalConfFile)
	})
	if err := os.WriteFile(filepath.Join(config.DataDir, "terminal-config.json"), []byte(`{"extra_paths":["/opt/x"],"shell":"bash"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env = cmdEnv()
	if !strings.Contains(envValue(env, "PATH"), "/opt/x") {
		t.Fatalf("extra path missing from %q", envValue(env, "PATH"))
	}
	if envValue(env, "SHELL") == "" {
		t.Fatalf("configured shell missing from env")
	}
}

func TestCmdAPIRoutes(t *testing.T) {
	workspace := t.TempDir()
	other := t.TempDir()
	oldData := config.DataDir
	config.DataDir = t.TempDir()
	setTestRoots(t, []string{workspace}, "test-api-routes")
	t.Cleanup(func() {
		config.DataDir = oldData
	})

	mux := http.NewServeMux()
	RegisterAPI(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cmd/commands?dir="+url.QueryEscape(workspace), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("commands = %d %s", rec.Code, rec.Body.String())
	}
	var catalog models.Catalog
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.Cwd == nil || catalog.Cwd.Cwd != canonicalPath(workspace) {
		t.Fatalf("catalog cwd = %+v", catalog.Cwd)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cmd/commands?dir="+url.QueryEscape(other), nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unregistered dir = %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/cmd/run", strings.NewReader(`{"dir":"`+workspace+`","command":""}`))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty command = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCmdAPIRoutesWithHomeDir(t *testing.T) {
	home := t.TempDir()
	oldData := config.DataDir
	config.DataDir = t.TempDir()
	setTestRoots(t, nil, "test-home-api")
	stubHome(t, home)
	t.Cleanup(func() { config.DataDir = oldData })

	mux := http.NewServeMux()
	RegisterAPI(mux)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cmd/commands?dir="+url.QueryEscape(home), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("home commands = %d %s", rec.Code, rec.Body.String())
	}
	var catalog models.Catalog
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.Cwd == nil || catalog.Cwd.Cwd != canonicalPath(home) {
		t.Fatalf("home catalog cwd = %+v", catalog.Cwd)
	}
}

func setTestRoots(t *testing.T, roots []string, version string) {
	t.Helper()
	stubHome(t, t.TempDir())
	oldLoad := loadProjectRoots
	oldVersion := projectRootsVersion
	oldWorktrees := loadWorktrees
	loadProjectRoots = func() ([]string, error) {
		return append([]string(nil), roots...), nil
	}
	projectRootsVersion = func() string { return version }
	loadWorktrees = func(string) ([]projects.WorktreeInfo, error) { return nil, nil }
	resetRootsCache()
	t.Cleanup(func() {
		loadProjectRoots = oldLoad
		projectRootsVersion = oldVersion
		loadWorktrees = oldWorktrees
		resetRootsCache()
	})
}

func stubHome(t *testing.T, home string) {
	t.Helper()
	oldHome := userHomeDir
	userHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHomeDir = oldHome })
}
