//go:build linux

package toolinfo

import (
	"os/exec"
	"syscall"
)

// withUserCredential runs the probe as the user being inventoried. The server is
// root on the pod, so this needs no su and no shell in between.
func withUserCredential(cmd *exec.Cmd, u User) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uint32(u.UID), Gid: uint32(u.GID)},
	}
	return cmd
}
