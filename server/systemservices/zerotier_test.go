package systemservices

import (
	"strings"
	"testing"

	"github.com/xhd2015/dot-pkgs/go-pkgs/service"
)

func TestZeroTierControllerNeedsPasswordDialogForLifecycle(t *testing.T) {
	ctrl := zeroTierController{}
	for name, err := range map[string]error{
		"start":     ctrl.StartSystem(),
		"stop":      ctrl.StopSystem(),
		"restart":   ctrl.RestartSystem(),
		"autostart": ctrl.SetSystemAutoStart(true),
	} {
		if err == nil || !strings.Contains(err.Error(), "Services → ZeroTier") {
			t.Fatalf("%s error = %v, want web UI password-dialog hint", name, err)
		}
	}
}

func TestZeroTierControllerAdvertisesLifecycleAndAutoStart(t *testing.T) {
	actions := service.SystemActions(zeroTierController{})
	for _, want := range []string{service.SystemActionStart, service.SystemActionStop, service.SystemActionRestart} {
		found := false
		for _, got := range actions {
			if got == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("actions = %v, missing %s", actions, want)
		}
	}
	var _ service.SystemAutoStarter = zeroTierController{}
}
