package cmdapi

import (
	"errors"
	"net/http"
	"strings"
	"sync"

	cmd "github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd"
	cmdhttp "github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd/http"
	"github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd/models"
	cmdtypes "github.com/xhd2015/dot-pkgs/go-pkgs/terminal/cmd/types"

	"github.com/xhd2015/ai-critic/server/config"
	"github.com/xhd2015/ai-critic/server/projects"
)

var (
	engineOnce sync.Once
	engineInst *cmd.Engine
)

func engine() *cmd.Engine {
	engineOnce.Do(func() {
		engineInst = cmd.New(cmd.Options{
			DataDir:      cmdDataDir,
			Resolve:      resolveDirScope,
			BaseEnv:      cmdEnv,
			HistoryFiles: cmd.DefaultHistoryFiles,
			OnFinish:     onCmdFinish,
		})
	})
	return engineInst
}

// newEngine is used by tests that need an isolated instance/options.
func newEngine(opts cmd.Options) *cmd.Engine {
	if opts.DataDir == nil {
		opts.DataDir = cmdDataDir
	}
	if opts.Resolve == nil {
		opts.Resolve = resolveDirScope
	}
	if opts.BaseEnv == nil {
		opts.BaseEnv = cmdEnv
	}
	if opts.HistoryFiles == nil {
		opts.HistoryFiles = cmd.DefaultHistoryFiles
	}
	if opts.OnFinish == nil {
		opts.OnFinish = onCmdFinish
	}
	return cmd.New(opts)
}

// RegisterAPI mounts the shared Cmd HTTP/WS adapter on the ai-critic mux.
func RegisterAPI(mux *http.ServeMux) {
	cmdhttp.Register(mux, engine(), cmdhttp.DefaultRoutes())
}

func cmdDataDir() (string, error) {
	dir := strings.TrimSpace(config.DataDir)
	if dir == "" {
		return "", errors.New("ai-critic data dir is not configured")
	}
	return dir, nil
}

func onCmdFinish(_ models.Scope, meta models.RunMeta) {
	if meta.Status == cmdtypes.RunStatusExited && meta.ExitCode == 0 {
		projects.InvalidateGitStatus(meta.Cwd)
	}
}
