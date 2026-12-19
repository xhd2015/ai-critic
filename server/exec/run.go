package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/xhd2015/agent-pro/agent/exec/tool_exec"
	"github.com/xhd2015/ai-critic/server/tmpcred"
	"github.com/xhd2015/dot-pkgs/go-pkgs/proc"
)

// Event is one streamed execution record. It mirrors the NDJSON records
// emitted by POST /api/exec so callers can reuse their printer.
type Event struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// Run executes req locally and forwards every record to emit. It is the
// subprocess half of /api/exec, reused by the tunnel peer (work.dev) where no
// HTTP response exists. The returned exit code is the child's exit code; a
// non-zero code is not a Go error. Credentials in req are installed and
// removed around the run.
func Run(ctx context.Context, req ExecRequest, emit func(Event) error) (int, error) {
	if len(req.Argv) == 0 {
		return 0, fmt.Errorf("argv must contain at least the binary name")
	}
	if len(req.Stdin) > maxExecStdinBytes {
		return 0, fmt.Errorf("stdin is %d bytes, above the %d byte limit", len(req.Stdin), maxExecStdinBytes)
	}
	prepared, err := tool_exec.New(req.Argv[0], req.Argv[1:], nil)
	if err != nil {
		return 0, fmt.Errorf("failed to resolve command: %w", err)
	}

	installed, err := tmpcred.Store.Install(req.User, req.TmpCredentials)
	if err != nil {
		return 0, err
	}
	defer tmpcred.Store.Remove(installed)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ctxCmd := exec.CommandContext(ctx, prepared.Path, prepared.Args[1:]...)
	ctxCmd.Env = prepared.Env
	ctxCmd.Dir = prepared.Dir
	if req.Stdin != nil {
		ctxCmd.Stdin = bytes.NewReader(req.Stdin)
	}
	proc.SetProcessGroup(ctxCmd)

	stdoutPipe, err := ctxCmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := ctxCmd.StderrPipe()
	if err != nil {
		return 0, fmt.Errorf("stderr pipe: %w", err)
	}

	if err := ctxCmd.Start(); err != nil {
		return 0, fmt.Errorf("failed to start: %w", err)
	}
	stopGroupKill := killGroupOnCancel(ctx, ctxCmd, stdoutPipe, stderrPipe)
	defer stopGroupKill()

	var emitErr error
	emitMu := make(chan struct{}, 1)
	emitMu <- struct{}{}
	emitOne := func(ev Event) {
		<-emitMu
		defer func() { emitMu <- struct{}{} }()
		if emitErr != nil || emit == nil {
			return
		}
		emitErr = emit(ev)
	}
	pump := func(pipe interface{ Read([]byte) (int, error) }, kind string) {
		buf := make([]byte, 32*1024)
		for {
			n, rerr := pipe.Read(buf)
			if n > 0 {
				emitOne(Event{Type: kind, Data: safeString(buf[:n])})
			}
			if rerr != nil {
				return
			}
		}
	}
	var wgDone = make(chan struct{}, 2)
	go func() { pump(stdoutPipe, "stdout"); wgDone <- struct{}{} }()
	go func() { pump(stderrPipe, "stderr"); wgDone <- struct{}{} }()
	<-wgDone
	<-wgDone

	exitCode := 0
	waitErr := ctxCmd.Wait()
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return 0, fmt.Errorf("wait: %w", waitErr)
		}
	}
	if emitErr != nil {
		return exitCode, emitErr
	}
	if emit != nil {
		if err := emit(Event{Type: "exit", Code: exitCode}); err != nil {
			return exitCode, err
		}
	}
	return exitCode, nil
}
