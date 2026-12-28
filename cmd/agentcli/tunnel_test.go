package agentcli

import (
	"bytes"
	"strings"
	"testing"
)

func TestTunnelFlagConflicts(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		// --alias is not a conflict: it names the server whose Tunnel Service
		// the peer lives on. See TestAliasTunnelMustMatchTheFlags for the
		// alias + --tunnel cases.
		{"server", []string{"--tunnel", "work.dev", "--server", "https://x.example", "exec", "hostname"}, "--tunnel and --server cannot be used together"},
		{"token", []string{"--tunnel", "work.dev", "--token", "tok", "exec", "hostname"}, "--tunnel and --token cannot be used together"},
		{"local-only", []string{"--tunnel", "work.dev", "local"}, `--tunnel is only supported for commands that talk to the server (got "local")`},
		{"unwired", []string{"--tunnel", "work.dev", "event-bus", "listen"}, "--tunnel is not supported for the event-bus command yet"},
		{"tunnel and no-tunnel", []string{"--tunnel", "work.dev", "--no-tunnel", "ping"}, "--tunnel and --no-tunnel cannot be used together"},
	}
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		err := RunWithWriters(RemoteProfile(), tc.args, &out, &errOut)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestTunnelHelp(t *testing.T) {
	levels := [][]string{
		{"service", "--sys", "tunnel", "--help"},
		{"service", "--sys", "tunnel", "sign", "--help"},
		{"service", "--sys", "tunnel", "status", "--help"},
		{"service", "--sys", "tunnel", "revoke", "--help"},
		{"service", "--sys", "tunnel", "register", "--help"},
	}
	for _, args := range levels {
		var out, errOut bytes.Buffer
		if err := RunWithWriters(RemoteProfile(), args, &out, &errOut); err != nil {
			t.Errorf("%v: %v", args, err)
			continue
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Errorf("%v: no usage printed: %q", args, out.String())
		}
	}
}
