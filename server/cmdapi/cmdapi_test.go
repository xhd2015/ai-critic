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
	oldLoad := loadRoots
	loadRoots = func() ([]string, error) { return []string{workspace}, nil }
	resetRootsCache()
	t.Cleanup(func() {
		loadRoots = oldLoad
		resetRootsCache()
	})

	scope, err := resolveDirScope(context.Background(), models.Target{Dir: workspace})
	if err != nil || scope.FixedDir != canonicalPath(workspace) {
		t.Fatalf("workspace: %+v %v", scope, err)
	}
	if _, err := resolveDirScope(context.Background(), models.Target{Dir: other}); err == nil {
		t.Fatal("unregistered directory accepted")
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
	oldLoad := loadRoots
	loadRoots = func() ([]string, error) { return []string{workspace}, nil }
	resetRootsCache()
	t.Cleanup(func() {
		config.DataDir = oldData
		loadRoots = oldLoad
		resetRootsCache()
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
