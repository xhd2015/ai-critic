package cmdapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd/models"
)

func newCmdAPITestMux(t *testing.T, workspace string) *http.ServeMux {
	t.Helper()
	oldData := config.DataDir
	config.DataDir = t.TempDir()
	t.Cleanup(func() { config.DataDir = oldData })
	setTestRoots(t, []string{workspace}, "test-cwd-missing-"+t.Name())

	mux := http.NewServeMux()
	RegisterAPI(mux)
	return mux
}

func TestCommandsReportsMissingCwd(t *testing.T) {
	workspace := t.TempDir()
	gone := filepath.Join(workspace, "gone")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	mux := newCmdAPITestMux(t, workspace)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cmd/commands?dir="+url.QueryEscape(workspace)+"&cwd="+url.QueryEscape(gone)+"&tab=cmd:1", nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("commands=%d %s", rec.Code, rec.Body.String())
	}
	var catalog models.Catalog
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.Cwd == nil || filepath.Clean(catalog.Cwd.Cwd) != filepath.Clean(gone) || catalog.Cwd.Available {
		t.Fatalf("catalog cwd = %+v; want missing %q", catalog.Cwd, gone)
	}
}

func TestRunRefusesMissingCwd(t *testing.T) {
	workspace := t.TempDir()
	gone := filepath.Join(workspace, "gone")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	mux := newCmdAPITestMux(t, workspace)

	body, err := json.Marshal(models.StartRunRequest{
		Dir:     workspace,
		Command: "ls",
		Cwd:     gone,
		Tab:     "cmd:1",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/cmd/run", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), gone) {
		t.Fatalf("run in missing cwd = %d %s; want 400 naming %q", rec.Code, rec.Body.String(), gone)
	}
}

func TestAbsolutePutCwdRecoversFromMissingBase(t *testing.T) {
	workspace := t.TempDir()
	gone := filepath.Join(workspace, "gone")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	mux := newCmdAPITestMux(t, workspace)

	body, err := json.Marshal(models.SetCwdRequest{
		Path: workspace,
		Cwd:  gone,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut,
		"/api/cmd/cwd?dir="+url.QueryEscape(workspace), strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("put cwd=%d %s", rec.Code, rec.Body.String())
	}
	var view models.CwdView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if canonicalPath(view.Cwd) != canonicalPath(workspace) || !view.Available {
		t.Fatalf("view after recovery = %+v; want available workspace", view)
	}
}

func TestGetCwdKeepsMissingPinnedPath(t *testing.T) {
	workspace := t.TempDir()
	gone := filepath.Join(workspace, "gone")
	if err := os.Mkdir(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	mux := newCmdAPITestMux(t, workspace)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cmd/cwd?dir="+url.QueryEscape(workspace)+"&cwd="+url.QueryEscape(gone), nil)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get cwd=%d %s", rec.Code, rec.Body.String())
	}
	var view models.CwdView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(view.Cwd) != filepath.Clean(gone) || view.Available {
		t.Fatalf("view = %+v; want missing %q", view, gone)
	}
}
