package toolinfo

import (
	"fmt"
	"time"

	"github.com/xhd2015/ai-critic/server/streaming/progress"
	dpgitp2p "github.com/xhd2015/dot-pkgs/go-pkgs/git/gitp2p"
)

// InfoDoc is everything `remote-agent info all` collects: one document, one
// request. Each part keeps its own schema so a consumer can read the aggregate
// or reuse the parser for a single part.
type InfoDoc struct {
	Schema      int                              `json:"schema"`
	Kind        string                           `json:"kind"`
	CollectedAt string                           `json:"collected_at"`
	DurationMS  int64                            `json:"duration_ms"`
	Summary     InfoSummary                      `json:"summary"`
	OS          *OSInfoDoc                       `json:"os,omitempty"`
	Tools       *CollectDoc                      `json:"tools,omitempty"`
	Repos       *dpgitp2p.ReposDocument          `json:"repos,omitempty"`
	Worktrees   *dpgitp2p.ReposWorktreesDocument `json:"worktrees,omitempty"`
	Errors      []InfoPartError                  `json:"errors,omitempty"`
}

// InfoSummary is what fits on one line: the counts a person checks first.
type InfoSummary struct {
	Users     int `json:"users"`
	Tools     int `json:"tools"`
	Missing   int `json:"missing"`
	Repos     int `json:"repos"`
	Worktrees int `json:"worktrees"`
	Stale     int `json:"stale"`
	Prunable  int `json:"prunable"`
}

// InfoPartError records a part that could not be collected. One broken part does
// not fail the run: the rest is still worth having.
type InfoPartError struct {
	Part  string `json:"part"`
	Error string `json:"error"`
}

// InfoOptions is what `info all` accepts: the union of the parts' options.
type InfoOptions struct {
	OSInfoOptions
	CollectOptions
}

// InfoStream collects every part in one request, streaming each section as it
// finishes, and closes with the aggregate: the client makes one call, and the
// parts are merged here rather than by a client stitching three responses.
func InfoStream(pw *progress.Writer, cacheRoot string, opts InfoOptions) error {
	start := time.Now()
	doc := InfoDoc{
		Schema: 1, Kind: "info", CollectedAt: start.Format(time.RFC3339),
	}
	addError := func(part string, err error) {
		if err == nil {
			return
		}
		doc.Errors = append(doc.Errors, InfoPartError{Part: part, Error: err.Error()})
		_ = emitWarn(pw, "%s: %v", part, err)
	}

	// --- os (static sections, then the sampling window) ---------------------
	if err := emit(pw, "part", "os"); err != nil {
		return err
	}
	osDoc, err := osInfoRun(pw, opts.OSInfoOptions, false)
	if err != nil {
		addError("os", err)
	} else {
		doc.OS = &osDoc
	}

	// --- tools -------------------------------------------------------------
	if err := emit(pw, "part", "tools"); err != nil {
		return err
	}
	toolDoc, err := collectRun(pw, opts.CollectOptions, false)
	if err != nil {
		addError("tools", err)
	} else {
		doc.Tools = &toolDoc
	}

	// --- repos and worktrees ----------------------------------------------
	reposDoc, err := dpgitp2p.BuildReposDocument(cacheRoot)
	if err != nil {
		addError("repos", err)
	} else {
		doc.Repos = &reposDoc
		children := make([]string, 0, len(reposDoc.Repos))
		for _, repo := range reposDoc.Repos {
			children = append(children, dpgitp2p.RepoLine(repo))
		}
		if err := emit(pw, "part", "repos"); err != nil {
			return err
		}
		if err := emitIndent(pw, "%s  %d repo(s)", reposDoc.CacheRoot, len(reposDoc.Repos)); err != nil {
			return err
		}
		for _, line := range dpgitp2p.Tree(reposDoc.CacheRoot, fmt.Sprintf("%d repo(s)", len(reposDoc.Repos)), children)[1:] {
			_ = emitIndent(pw, "%s", line)
		}
	}

	worktreesDoc, err := dpgitp2p.BuildWorktreesDocument(cacheRoot)
	if err != nil {
		addError("worktrees", err)
	} else {
		doc.Worktrees = &worktreesDoc
		if err := emit(pw, "part", "worktrees"); err != nil {
			return err
		}
		if err := emitIndent(pw, "%s  %d repo(s)", worktreesDoc.CacheRoot, len(worktreesDoc.Repos)); err != nil {
			return err
		}
		total, prunable := 0, 0
		for _, entry := range worktreesDoc.Repos {
			if entry.Error != "" {
				_ = emitIndent(pw, "%s  error: %s", entry.Name, entry.Error)
				continue
			}
			for _, wt := range entry.Worktrees {
				if !wt.Cache {
					total++
				}
				if wt.Prunable {
					prunable++
				}
			}
			_ = emitIndent(pw, "%-20s %d worktree(s)", entry.Name, len(entry.Worktrees))
		}
		_ = emitIndent(pw, "%d worktree(s) · %d prunable", total, prunable)
	}

	doc.Summary = summariseInfo(doc)
	doc.DurationMS = time.Since(start).Milliseconds()
	if err := emit(pw, "state", "info collected in %s · %d repos · %d worktrees · %d tools",
		durationText(time.Since(start)), doc.Summary.Repos, doc.Summary.Worktrees, doc.Summary.Tools); err != nil {
		return err
	}
	return pw.EmitDone(map[string]any{"document": doc})
}

// summariseInfo counts what the parts found, so a reader does not have to walk
// three documents to answer "how much is here".
func summariseInfo(doc InfoDoc) InfoSummary {
	var summary InfoSummary
	if doc.Tools != nil {
		summary.Users = len(doc.Tools.Scopes)
		for _, scope := range doc.Tools.Scopes {
			summary.Tools += len(scope.Tools)
			summary.Missing += len(scope.Missing)
		}
	}
	if doc.Repos != nil {
		summary.Repos = len(doc.Repos.Repos)
		for _, repo := range doc.Repos.Repos {
			if repo.Stale {
				summary.Stale++
			}
		}
	}
	if doc.Worktrees != nil {
		for _, entry := range doc.Worktrees.Repos {
			for _, wt := range entry.Worktrees {
				if !wt.Cache {
					summary.Worktrees++
				}
				if wt.Prunable {
					summary.Prunable++
				}
			}
		}
	}
	return summary
}
