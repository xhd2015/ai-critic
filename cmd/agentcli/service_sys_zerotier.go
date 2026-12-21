package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/cmd/agentcli/streamcmd"
	"github.com/xhd2015/less-gen/flags"
)

const serviceSysZeroTierHelp = `Usage: remote-agent service --sys zerotier <subcommand> [args...]

Operate the ZeroTier system service on the server host. The local ZeroTier
token must be unlocked from the web UI first:

  Services → ZeroTier → Unlock token

Subcommands:
  status [--json]
      Show daemon, token, joined networks and peers. If the token is locked,
      return an error pointing at the web UI.

  join <network-id> [--wait DURATION]
      Join a 16-hex network. IP-only: allowDNS=false. Streams progress as the
      daemon requests configuration and reports the managed IP.

  leave <network-id>
      Leave a joined network.

  jump <status|zones|profile|ca|doctor|start|stop|restart> [...]
      Manage ZeroTier Jump (iPhone DoT DNS + SNI proxy). Run
      'service --sys zerotier jump --help' for details.
`

const serviceSysZeroTierStatusHelp = `Usage: remote-agent service --sys zerotier status [--json]

Options:
  --json      Print the server response as JSON.
  -h, --help  Show this help message.
`

const serviceSysZeroTierJoinHelp = `Usage: remote-agent service --sys zerotier join <network-id> [--wait DURATION]

Options:
  --wait DURATION   How long to wait for an assignment, e.g. 30s.
  -h, --help        Show this help message.
`

const serviceSysZeroTierLeaveHelp = `Usage: remote-agent service --sys zerotier leave <network-id>

Options:
  -h, --help  Show this help message.
`

func runServiceSysZeroTier(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 {
		fmt.Print(serviceSysZeroTierHelp)
		return nil
	}
	switch args[0] {
	case "status":
		return runZeroTierStatus(resolve, args[1:])
	case "join":
		return runZeroTierJoin(resolve, args[1:])
	case "leave":
		return runZeroTierLeave(resolve, args[1:])
	case "jump":
		return runServiceSysZeroTierJump(resolve, args[1:])
	case "-h", "--help":
		fmt.Print(serviceSysZeroTierHelp)
		return nil
	default:
		return fmt.Errorf("unknown zerotier subcommand: %s", args[0])
	}
}

func zeroTierAccessError(access string) error {
	if access == "locked" {
		return errors.New("ZeroTier token is locked; unlock it in the web UI: Services → ZeroTier → Unlock token")
	}
	return nil
}

func runZeroTierStatus(resolve func() (*client.Client, error), args []string) error {
	var asJSON bool
	args, err := flags.
		Bool("--json", &asJSON).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierStatusHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("zerotier status takes no positional arguments, got %v", args)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	status, err := cli.ZeroTierStatus()
	if err != nil {
		return err
	}
	if status.Installed {
		if err := zeroTierAccessError(status.Access); err != nil {
			return err
		}
	}
	if asJSON {
		data, err := json.MarshalIndent(status, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}
	if !status.Installed {
		fmt.Println("ZeroTier is not installed on this host.")
		return nil
	}
	state := "stopped"
	if status.Daemon.Running {
		state = "running"
	}
	version := status.Daemon.Version
	if version == "" {
		version = "-"
	}
	node := status.Daemon.NodeID
	if node == "" {
		node = "-"
	}
	auto := "off"
	if status.Daemon.AutoStart {
		auto = "on"
	}
	fmt.Printf("ZeroTier %s  node %s  daemon %s  auto-start %s\n", version, node, state, auto)
	if status.TokenMasked != "" {
		fmt.Printf("Token    %s (memory only)\n", status.TokenMasked)
	}
	if status.LastError != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", status.LastError)
	}
	if len(status.Networks) == 0 {
		fmt.Println("Networks none joined")
	} else {
		fmt.Println("NETWORK           STATUS  MANAGED IP          INTERFACE  PEERS")
		for _, nw := range status.Networks {
			ip := ""
			if len(nw.Assignments) > 0 {
				ip = nw.Assignments[0]
			}
			iface := nw.Interface
			if iface == "" {
				iface = "-"
			}
			fmt.Printf("%-16s  %-6s  %-18s  %-9s  %d\n", nw.ID, nw.Status, ip, iface, nw.PeerCount)
			for _, dns := range nw.DNSServers {
				fmt.Fprintf(os.Stderr, "warning: network %s advertises DNS server %s; phase 1 ignores it and does not generate an iPhone DNS profile\n", nw.ID, dns)
			}
		}
	}
	if len(status.Peers) > 0 {
		fmt.Println("PEERS")
		fmt.Printf("  %-12s %-7s %-7s %s\n", "ID", "ROLE", "PATH", "LATENCY")
		for _, p := range status.Peers {
			fmt.Printf("  %-12s %-7s %-7s %d ms\n", p.ID, p.Role, p.Path, p.LatencyMs)
		}
	}
	return nil
}

func runZeroTierJoin(resolve func() (*client.Client, error), args []string) error {
	var waitStr string
	args, err := flags.
		String("--wait", &waitStr).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierJoinHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("zerotier join requires exactly one network id")
	}
	networkID := strings.ToLower(strings.TrimSpace(args[0]))
	if !isZeroTierNetworkID(networkID) {
		return fmt.Errorf("network id must be 16 hexadecimal characters, got %q", args[0])
	}
	waitSeconds := 0
	if waitStr != "" {
		d, err := parseWaitDuration(waitStr)
		if err != nil {
			return err
		}
		waitSeconds = d
	}
	return streamcmd.Run(resolve, streamcmd.Spec{
		Method: "POST",
		Path:   "/api/zerotier/join/stream",
		Body: map[string]any{
			"networkId":   networkID,
			"waitSeconds": waitSeconds,
		},
		Print: streamcmd.Sections | streamcmd.ProgressChecks,
		After: func(done map[string]any) error {
			status, _ := done["status"].(string)
			ip, _ := done["ip"].(string)
			if status == "OK" && ip != "" {
				fmt.Printf("joined %s (%s · allowDNS=false)\n", networkID, ip)
				return nil
			}
			if status == "ACCESS_DENIED" {
				fmt.Fprintf(os.Stderr, "warning: joined %s but node is not authorized yet; authorize it in ZeroTier Central\n", networkID)
				return nil
			}
			state := status
			if state == "" {
				state = "not ready"
			}
			fmt.Fprintf(os.Stderr, "warning: joined %s but status is %s; re-run status after authorizing in ZeroTier Central\n", networkID, state)
			return nil
		},
	})
}

func runZeroTierLeave(resolve func() (*client.Client, error), args []string) error {
	args, err := flags.
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierLeaveHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("zerotier leave requires exactly one network id")
	}
	networkID := strings.ToLower(strings.TrimSpace(args[0]))
	if !isZeroTierNetworkID(networkID) {
		return fmt.Errorf("network id must be 16 hexadecimal characters, got %q", args[0])
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	if err := cli.ZeroTierLeave(networkID); err != nil {
		return err
	}
	fmt.Printf("left %s\n", networkID)
	return nil
}

func isZeroTierNetworkID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, r := range id {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func parseWaitDuration(s string) (int, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid --wait %q: %w", s, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("invalid --wait %q: must be positive", s)
	}
	return int(d.Seconds()), nil
}
