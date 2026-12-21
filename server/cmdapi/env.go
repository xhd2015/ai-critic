package cmdapi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/xhd2015/ai-critic/server/terminal"
)

func cmdEnv() []string {
	env := append([]string(nil), os.Environ()...)
	cfg, err := terminal.LoadConfig()
	if err != nil || cfg == nil {
		return env
	}
	if len(cfg.ExtraPaths) > 0 {
		env = appendExtraPaths(env, cfg.ExtraPaths)
	}
	if shell := resolveConfiguredShell(cfg.Shell); shell != "" {
		env = setEnv(env, "SHELL", shell)
	}
	return env
}

func resolveConfiguredShell(configured string) string {
	raw := strings.TrimSpace(configured)
	if raw == "" {
		return ""
	}
	if filepath.IsAbs(raw) {
		return raw
	}
	if path, err := exec.LookPath(raw); err == nil {
		return path
	}
	return ""
}

func appendExtraPaths(env []string, extra []string) []string {
	cleaned := make([]string, 0, len(extra))
	for _, item := range extra {
		item = strings.TrimSpace(item)
		if item != "" {
			cleaned = append(cleaned, item)
		}
	}
	if len(cleaned) == 0 {
		return env
	}
	current := envValue(env, "PATH")
	parts := make([]string, 0, len(cleaned)+1)
	parts = append(parts, cleaned...)
	if current != "" {
		parts = append(parts, current)
	}
	return setEnv(env, "PATH", strings.Join(parts, string(os.PathListSeparator)))
}

func envValue(env []string, key string) string {
	prefix := key + "="
	value := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			value = entry[len(prefix):]
		}
	}
	return value
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}
