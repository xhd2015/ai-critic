package toolinfo

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
)

// CollectOptions is what `remote-agent tools collect` can ask for.
type CollectOptions struct {
	AllUsers bool
	Users    []string
}

// Scope is one user's inventory.
type Scope struct {
	User       string    `json:"user"`
	UID        int       `json:"uid"`
	Home       string    `json:"home"`
	Shell      string    `json:"shell"`
	PathDirs   []PathDir `json:"path_dirs"`
	Tools      []Tool    `json:"tools"`
	Missing    []string  `json:"missing,omitempty"`
	Toolchains []string  `json:"toolchains,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// CollectDoc is the document `tools collect --json` prints: a versioned
// inventory a later `tools restore` can read.
type CollectDoc struct {
	Schema      int            `json:"schema"`
	Kind        string         `json:"kind"`
	CollectedAt string         `json:"collected_at"`
	Collector   CollectCollect `json:"collector"`
	Host        CollectHost    `json:"host"`
	Scopes      []Scope        `json:"scopes"`
}

// CollectCollect says who collected and how long it took.
type CollectCollect struct {
	UID        int   `json:"uid"`
	GID        int   `json:"gid"`
	AllUsers   bool  `json:"all_users"`
	DurationMS int64 `json:"duration_ms"`
}

// CollectHost is the machine-level context of an inventory row.
type CollectHost struct {
	Hostname string `json:"hostname"`
	OS       string `json:"os,omitempty"`
	Kernel   string `json:"kernel,omitempty"`
	Arch     string `json:"arch,omitempty"`
}

// CollectStream inventories the tools of every requested user, streaming one
// section per user and one line per tool.
func CollectStream(pw *progress.Writer, opts CollectOptions) error {
	doc, err := collectRun(pw, opts, true)
	if err != nil {
		return err
	}
	return pw.EmitDone(map[string]any{"document": doc})
}

// collectRun does the work and leaves the closing frame to its caller, because
// `info all` streams several parts and closes once.
func collectRun(pw *progress.Writer, opts CollectOptions, emitState bool) (CollectDoc, error) {
	start := time.Now()
	ctx := context.Background()

	doc := CollectDoc{
		Schema: 1, Kind: "tools.collect", CollectedAt: start.Format(time.RFC3339),
		Collector: CollectCollect{UID: os.Getuid(), GID: os.Getgid(), AllUsers: opts.AllUsers},
	}
	doc.Host = hostFacts(ctx)

	summary := []string{doc.Host.OS, doc.Host.Kernel, doc.Host.Arch}
	if err := emit(pw, "host", "%s · %s · %s",
		firstNonEmpty(doc.Host.OS, "unknown os"), firstNonEmpty(doc.Host.Kernel, "unknown kernel"),
		firstNonEmpty(doc.Host.Arch, "unknown arch")); err != nil {
		return doc, err
	}
	_ = summary

	users, err := resolveUsers(opts.AllUsers, opts.Users)
	if err != nil {
		return doc, err
	}

	// A non-root server can only see itself; saying so is better than printing a
	// short list that looks complete.
	if opts.AllUsers && os.Getuid() != 0 {
		if err := emitWarn(pw, "not root: only %s's tools are visible; --all-users needs a root server user",
			users[0].Name); err != nil {
			return doc, err
		}
	}

	totalTools, totalMissing := 0, 0
	for _, u := range users {
		scope := collectScope(ctx, pw, u)
		totalTools += len(scope.Tools)
		totalMissing += len(scope.Missing)
		doc.Scopes = append(doc.Scopes, scope)
	}

	doc.Collector.DurationMS = time.Since(start).Milliseconds()
	if emitState {
		if err := emit(pw, "state", "collected %d scope(s), %d tool(s), %d missing in %s",
			len(doc.Scopes), totalTools, totalMissing, durationText(time.Since(start))); err != nil {
			return doc, err
		}
	}
	return doc, nil
}

// collectScope inventories one user, streaming as it goes.
func collectScope(ctx context.Context, pw *progress.Writer, u User) Scope {
	scope := Scope{User: u.Name, UID: u.UID, Home: u.Home, Shell: u.Shell}
	dirs := buildPath(u.Home)
	scope.PathDirs = dirs
	env := probeEnv(u, dirs)

	if err := emit(pw, "scope", "%s  %s", u.Name, firstNonEmpty(u.Home, "-")); err != nil {
		scope.Error = err.Error()
		return scope
	}

	for _, spec := range toolSpecs {
		tool := probeTool(ctx, u, dirs, env, spec)
		if tool.Path == "" {
			scope.Missing = append(scope.Missing, spec.name)
			continue
		}
		scope.Tools = append(scope.Tools, tool)
		_ = emitIndent(pw, "%s", formatTool(tool))
	}
	if len(scope.Toolchains) == 0 {
		scope.Toolchains = toolchainDirs(u.Home)
	}
	if len(scope.Missing) > 0 {
		_ = emit(pw, "missing", "%s", strings.Join(scope.Missing, " "))
	}
	if len(scope.Toolchains) > 0 {
		_ = emitIndent(pw, "toolchains %s", strings.Join(scope.Toolchains, " "))
	}
	return scope
}

// formatTool renders one inventory line: name, version, path, then the details
// that matter for restoring it.
func formatTool(t Tool) string {
	line := fmt.Sprintf("%-14s %-12s %s", t.Name, firstNonEmpty(t.Version, "?"), t.Path)
	var extra []string
	if t.Manager != "" {
		owner := t.Manager
		if t.Package != "" {
			owner += " " + t.Package
		}
		extra = append(extra, owner)
	}
	if len(t.Duplicates) > 0 {
		var dups []string
		for _, d := range t.Duplicates {
			text := d.Path
			if d.Version != "" {
				text += " " + d.Version
			}
			if d.Package != "" {
				text += " (" + d.Package + ")"
			}
			dups = append(dups, text)
		}
		extra = append(extra, "also "+strings.Join(dups, ", "))
	}
	if t.GOROOT != "" {
		extra = append(extra, "GOROOT="+t.GOROOT)
	}
	if t.GOPATH != "" {
		extra = append(extra, "GOPATH="+t.GOPATH)
	}
	if t.Error != "" {
		extra = append(extra, "error: "+t.Error)
	}
	if len(extra) > 0 {
		line += "   " + strings.Join(extra, " · ")
	}
	return line
}

// toolchainDirs lists the per-user toolchain roots, which a rebuilt pod loses
// first and which no PATH entry necessarily mentions.
func toolchainDirs(home string) []string {
	if home == "" {
		return nil
	}
	matches, _ := filepath.Glob(filepath.Join(home, "toolchains", "*"))
	var out []string
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil && fi.IsDir() {
			out = append(out, "~/toolchains/"+filepath.Base(m))
		}
	}
	sort.Strings(out)
	return out
}

func durationText(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
