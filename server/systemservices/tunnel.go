package systemservices

import (
	"fmt"

	"github.com/xhd2015/ai-critic/server/services"
	tunnelpkg "github.com/xhd2015/ai-critic/server/tunnel"
)

// tunnelController adapts the Tunnel Service manager to the system-service
// contract. The listener lives in-process for the server's lifetime; Start and
// Stop toggle whether it accepts registrations (Stop also drops live peers).
type tunnelController struct{}

func (tunnelController) SystemStatus() services.SystemRuntime {
	m := tunnelpkg.DefaultManager()
	runtime := services.SystemRuntime{
		Running: m.Enabled(),
		Detail:  tunnelDetail(m),
	}
	auto := m.Store().AutoStart()
	runtime.AutoStart = &auto
	return runtime
}

func tunnelDetail(m *tunnelpkg.Manager) string {
	peers := m.PeerCount()
	tokens, err := m.Store().List()
	tokenCount := 0
	if err == nil {
		tokenCount = len(tokens)
	}
	return fmt.Sprintf("%d peer(s) connected · %d signed URL(s)", peers, tokenCount)
}

func (tunnelController) StartSystem() error { return tunnelpkg.DefaultManager().Start() }

func (tunnelController) StopSystem() error { return tunnelpkg.DefaultManager().Stop() }

func (tunnelController) RestartSystem() error { return tunnelpkg.DefaultManager().Start() }

func (tunnelController) SetSystemAutoStart(enabled bool) error {
	return tunnelpkg.DefaultManager().Store().SetAutoStart(enabled)
}
