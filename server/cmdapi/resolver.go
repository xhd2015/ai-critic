package cmdapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	cmd "github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd"
	"github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd/models"

	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/projects"
)

const (
	projectRootsCacheTTL  = 30 * time.Second
	worktreeRootsCacheTTL = 30 * time.Second
)

// Test seams: tests replace these to describe the project registry without
// touching the real machine or running git.
var (
	loadProjectRoots    = loadConfiguredProjectRoots
	projectRootsVersion = configuredProjectRootsVersion
	loadWorktrees       = projects.GetWorktreesForProject
	userHomeDir         = os.UserHomeDir
)

var projectRootsCache = &struct {
	sync.Mutex
	version string
	at      time.Time
	roots   []string
}{}

type worktreeCacheEntry struct {
	at    time.Time
	roots []string
}

var worktreesCache = &struct {
	sync.Mutex
	entries map[string]worktreeCacheEntry
}{entries: map[string]worktreeCacheEntry{}}

func resetRootsCache() {
	projectRootsCache.Lock()
	projectRootsCache.version = ""
	projectRootsCache.at = time.Time{}
	projectRootsCache.roots = nil
	projectRootsCache.Unlock()

	worktreesCache.Lock()
	worktreesCache.entries = map[string]worktreeCacheEntry{}
	worktreesCache.Unlock()
}

func configuredProjectRootsVersion() string {
	signature := "missing"
	if info, err := os.Stat(config.ProjectsFile); err == nil {
		signature = fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
	}
	legacy := ""
	if cfg := config.Get(); cfg != nil {
		legacy = strings.TrimSpace(cfg.Server.ProjectDir)
	}
	return signature + "|" + strings.TrimSpace(config.GetServerProjectDir()) + "|" + legacy
}

func loadConfiguredProjectRoots() ([]string, error) {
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
		add(project.Dir)
	}
	return roots, nil
}

// projectRoots returns only project/workspace roots. Worktrees are resolved
// lazily per project, and only when the target is not already inside a project
// root, so typing a command does not run `git worktree list` for every project
// on every cache refresh.
func projectRoots() ([]string, error) {
	version := projectRootsVersion()

	projectRootsCache.Lock()
	if projectRootsCache.version == version &&
		!projectRootsCache.at.IsZero() &&
		time.Since(projectRootsCache.at) < projectRootsCacheTTL {
		roots := append([]string(nil), projectRootsCache.roots...)
		projectRootsCache.Unlock()
		return roots, nil
	}
	previousVersion := projectRootsCache.version
	projectRootsCache.Unlock()

	roots, err := loadProjectRoots()
	if err != nil {
		return nil, err
	}

	projectRootsCache.Lock()
	projectRootsCache.version = version
	projectRootsCache.at = time.Now()
	projectRootsCache.roots = append([]string(nil), roots...)
	projectRootsCache.Unlock()

	if previousVersion != "" && previousVersion != version {
		worktreesCache.Lock()
		worktreesCache.entries = map[string]worktreeCacheEntry{}
		worktreesCache.Unlock()
	}
	return roots, nil
}

func worktreeRoots(projectDir string) ([]string, error) {
	key := canonicalPath(projectDir)

	worktreesCache.Lock()
	entry, ok := worktreesCache.entries[key]
	if ok && time.Since(entry.at) < worktreeRootsCacheTTL {
		roots := append([]string(nil), entry.roots...)
		worktreesCache.Unlock()
		return roots, nil
	}
	worktreesCache.Unlock()

	worktrees, err := loadWorktrees(projectDir)
	if err != nil {
		return nil, err
	}
	roots := make([]string, 0, len(worktrees))
	for _, wt := range worktrees {
		if path := strings.TrimSpace(wt.Path); path != "" {
			roots = append(roots, path)
		}
	}

	worktreesCache.Lock()
	worktreesCache.entries[key] = worktreeCacheEntry{at: time.Now(), roots: append([]string(nil), roots...)}
	worktreesCache.Unlock()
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

func scopeForDir(canon string) models.Scope {
	return models.Scope{
		Key:      cmd.DirKey(canon),
		FixedDir: canon,
		Target:   models.Target{Dir: canon},
	}
}

func scopeWithin(canon string, roots []string) (models.Scope, bool) {
	for _, root := range roots {
		if withinRoot(canon, canonicalPath(root)) {
			return scopeForDir(canon), true
		}
	}
	return models.Scope{}, false
}

func homeRoot() string {
	home, err := userHomeDir()
	if err != nil {
		return ""
	}
	home = strings.TrimSpace(home)
	if home == "" {
		return ""
	}
	home = canonicalPath(home)
	// Never turn a misconfigured root home into a whole-filesystem allowlist.
	if home == string(filepath.Separator) {
		return ""
	}
	return home
}

func resolveScopeForDir(dir string, roots []string) (models.Scope, error) {
	if scope, ok := scopeWithin(canonicalPath(dir), roots); ok {
		return scope, nil
	}
	return models.Scope{}, errors.New("directory is not a registered project or worktree")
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
	canon := canonicalPath(dir)
	if home := homeRoot(); home != "" && withinRoot(canon, home) {
		return scopeForDir(canon), nil
	}
	projectsList, err := projectRoots()
	if err != nil {
		return models.Scope{}, err
	}
	if scope, ok := scopeWithin(canon, projectsList); ok {
		return scope, nil
	}
	for _, projectDir := range projectsList {
		worktrees, err := worktreeRoots(projectDir)
		if err != nil {
			continue
		}
		if scope, ok := scopeWithin(canon, worktrees); ok {
			return scope, nil
		}
	}
	return models.Scope{}, errors.New("directory is not a registered project or worktree")
}
