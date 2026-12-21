package systemservices

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/xhd2015/agent-pro/agent/streaming/sse"
	"github.com/xhd2015/ai-critic/server/services"
	"github.com/xhd2015/ai-critic/server/zerotier/jump"
)

// zeroTierJumpController adapts the in-process DoT + SNI proxy subsystem to
// the system-service contract. It needs no sudo: it listens on the ZeroTier
// overlay IP and stores certificates/config under the ai-critic data dir.
type zeroTierJumpController struct{}

func (zeroTierJumpController) SystemStatus() services.SystemRuntime {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st := jump.DefaultManager().Status(ctx)
	auto := st.AutoStart
	rt := services.SystemRuntime{Running: st.Running, AutoStart: &auto}
	if st.Running {
		rt.Detail = fmt.Sprintf("DoT %s · SNI %s · %d zones", st.DoTAddr, st.SNIAddr, len(st.Zones))
		return rt
	}
	if st.LastError != "" {
		rt.Detail = st.LastError
		rt.Status = "error"
		return rt
	}
	if st.OverlayIP == "" {
		rt.Detail = "overlay IP not available"
		return rt
	}
	rt.Detail = fmt.Sprintf("stopped · %s · %d zones", st.OverlayIP, len(st.Zones))
	return rt
}

func (zeroTierJumpController) StartSystem() error   { return jump.DefaultManager().Start() }
func (zeroTierJumpController) StopSystem() error    { return jump.DefaultManager().Stop() }
func (zeroTierJumpController) RestartSystem() error { return jump.DefaultManager().Restart() }
func (zeroTierJumpController) SetSystemAutoStart(enabled bool) error {
	return jump.DefaultManager().SetAutoStart(enabled)
}

func (zeroTierJumpController) StreamSystemOperation(w http.ResponseWriter, action string) error {
	sw := sse.NewWriter(w)
	if sw == nil {
		return fmt.Errorf("streaming unsupported")
	}
	sw.SendLog("ZeroTier Jump " + action + "…")
	var err error
	m := jump.DefaultManager()
	switch action {
	case services.SystemActionStart:
		err = m.Start()
	case services.SystemActionStop:
		err = m.Stop()
	case services.SystemActionRestart:
		err = m.Restart()
	default:
		err = fmt.Errorf("unsupported action %q", action)
	}
	if err != nil {
		sw.SendError(err.Error())
		sw.SendDone(map[string]string{"status": "error", "action": action})
		return nil
	}
	sw.SendLog("ZeroTier Jump " + action + " completed")
	sw.SendDone(map[string]string{"status": "ok", "action": action})
	return nil
}

var (
	_ services.SystemController        = zeroTierJumpController{}
	_ services.SystemLifecycle         = zeroTierJumpController{}
	_ services.SystemRestarter         = zeroTierJumpController{}
	_ services.SystemAutoStarter       = zeroTierJumpController{}
	_ services.SystemOperationStreamer = zeroTierJumpController{}
)
