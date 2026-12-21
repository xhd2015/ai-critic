package cmdapi

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cmd "github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd"
	"github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd/models"

	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/projects"
)

const rootsCacheTTL = 3 * time.Second

// loadRoots is a variable so tests can replace the project/worktree source.
var loadRoots = loadConfiguredRoots

var rootsCache = &struct {
	sync.Mutex
	at    time.Time
	roots []string
}{}

func resetRootsCache() {
	rootsCache.Lock()
	rootsCache.at = time.Time{}
	rootsCache.roots = nil
	rootsCache.Unlock()
}

func loadConfiguredRoots() ([]string, error) {
	roots := make([]string, 0, 8)
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path != "" {
			roots = append(roots, path)
		}
	}
	if dir := config.GetServerProjectDir(); dir != "" {
		add(dir)
	}
	if cfg := config.Get(); cfg != nil && strings.TrimSpace(cfg.Server.ProjectDir) != "" {
		add(cfg.Server.ProjectDir)
	}
	list, err := projects.List()
	if err != nil {
		return nil, err
	}
	for _, project := range list {
		dir := strings.TrimSpace(project.Dir)
		if dir == "" {
			continue
		}
		add(dir)
		if worktrees, err := projects.GetWorktreesForProject(dir); err == nil {
			for _, wt := range worktrees {
				add(wt.Path)
			}
		}
	}
	return roots, nil
}

func allowedRoots() ([]string, error) {
	rootsCache.Lock()
	defer rootsCache.Unlock()
	if !rootsCache.at.IsZero() && time.Since(rootsCache.at) < rootsCacheTTL {
		return append([]string(nil), rootsCache.roots...), nil
	}
	roots, err := loadRoots()
	if err != nil {
		return nil, err
	}
	rootsCache.roots = append([]string(nil), roots...)
	rootsCache.at = time.Now()
	return roots, nil
}

func canonicalPath(path string) string {
	clean := filepath.Clean(strings.TrimSpace(path))
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	return clean
}

func withinRoot(path, root string) bool {
	if path == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(path, root)
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

func resolveDirScope(_ context.Context, target models.Target) (models.Scope, error) {
	if target.SessionID > 0 {
		return models.Scope{}, errors.New("session scope is not supported; pass a project directory")
	}
	if strings.TrimSpace(target.Dir) == "" {
		return models.Scope{}, errors.New("a project directory is required")
	}
	dir, err := cmd.ResolveDir(target.Dir)
	if err != nil {
		return models.Scope{}, err
	}
	roots, err := allowedRoots()
	if err != nil {
		return models.Scope{}, err
	}
	return resolveScopeForDir(dir, roots)
}

func resolveScopeForDir(dir string, roots []string) (models.Scope, error) {
	canon := canonicalPath(dir)
	for _, root := range roots {
		if withinRoot(canon, canonicalPath(root)) {
			return models.Scope{
				Key:      cmd.DirKey(canon),
				FixedDir: canon,
				Target:   models.Target{Dir: canon},
			}, nil
		}
	}
	return models.Scope{}, errors.New("directory is not a registered project or worktree")
}
