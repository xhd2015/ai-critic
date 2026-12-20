package systemservices

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/xhd2015/ai-critic/server/services"
	"github.com/xhd2015/ai-critic/server/zerotier"
)

// zeroTierController adapts the local ZeroTier One daemon to the system-service
// contract. Status is read without privilege; every mutating daemon action
// needs sudo and is driven from the web UI password dialog instead of a
// background helper.
type zeroTierController struct{}

var errZeroTierSudoUI = errors.New("ZeroTier daemon actions need sudo; use Services → ZeroTier in the web UI")

func (zeroTierController) SystemStatus() services.SystemRuntime {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, err := zerotier.DefaultManager().Status(ctx)
	rt := services.SystemRuntime{}
	auto := st.Daemon.AutoStart
	rt.AutoStart = &auto
	if err != nil {
		rt.Detail = err.Error()
		return rt
	}
	rt.Running = st.Installed && st.Daemon.Running
	switch {
	case !st.Installed:
		rt.Detail = "not installed"
	case st.Access == zerotier.AccessLocked:
		rt.Detail = "token locked"
	case len(st.Networks) > 0 && len(st.Networks[0].Assignments) > 0:
		rt.Detail = fmt.Sprintf("%s · %s", st.Networks[0].Assignments[0], shortNetworkID(st.Networks[0].ID))
	case len(st.Networks) > 0:
		rt.Detail = fmt.Sprintf("%s · %s", shortNetworkID(st.Networks[0].ID), st.Networks[0].Status)
	case !st.Daemon.Running:
		rt.Detail = "daemon stopped"
	default:
		rt.Detail = "not joined"
	}
	return rt
}

func shortNetworkID(id string) string {
	if len(id) > 9 {
		return id[:8] + "…"
	}
	return id
}

func (zeroTierController) StartSystem() error { return errZeroTierSudoUI }

func (zeroTierController) StopSystem() error { return errZeroTierSudoUI }

func (zeroTierController) RestartSystem() error { return errZeroTierSudoUI }

func (zeroTierController) SetSystemAutoStart(bool) error { return errZeroTierSudoUI }
