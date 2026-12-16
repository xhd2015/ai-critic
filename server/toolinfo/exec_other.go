//go:build !linux

package toolinfo

import (
	"os/exec"
)

// withUserCredential is a no-op off Linux: those platforms are where the client
// runs, not where the inventory is collected, and switching credentials there
// has no equivalent.
func withUserCredential(cmd *exec.Cmd, u User) *exec.Cmd {
	return cmd
}
