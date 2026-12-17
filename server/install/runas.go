package install

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// probeTimeout bounds one command run as a user: a broken rc file must not hang
// the install.
const probeTimeout = 5 * time.Second

// runAs runs one command as the account, in the account's home and with its own
// login environment. argv only: nothing is handed to a shell but the command we
// build ourselves.
func runAs(acc account, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = acc.Home
	cmd.Env = []string{
		"HOME=" + acc.Home,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"USER=" + acc.Name,
		"LOGNAME=" + acc.Name,
		"LANG=C",
	}
	if acc.Name != "" {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: uint32(acc.UID), Gid: uint32(acc.GID)},
			Setsid:     true,
		}
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &bytes.Buffer{} // a login shell of a bare account complains; not an error
	err := cmd.Run()
	return out.String(), err
}

// shellQuote quotes one argv word for the tiny shell-command we build ourselves
// (a fixed `command -v <name>`).
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
