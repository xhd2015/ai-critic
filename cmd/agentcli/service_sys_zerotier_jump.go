package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/server/zerotier/jump"
	"github.com/xhd2015/less-gen/flags"
)

const serviceSysZeroTierJumpHelp = `Usage: remote-agent service --sys zerotier jump <subcommand> [args...]

Manage ZeroTier Jump: the in-process DoT DNS (:853) + SNI proxy (:443)
server that lets an iPhone resolve and reach the configured zones.

Subcommands:
  status [--json]
      Show running state, overlay IP, listeners, reasons, certificates and
      recent activity.

  zones [--add DOMAIN] [--remove DOMAIN] [--json]
      List zones, or add/remove suffixes. Updating zones restarts a running
      Jump service.

  profile [--mode all-in-one|ca|dot] [--output FILE]
      Download a .mobileconfig. all-in-one embeds the CA + DoT config; ca and
      dot are separate downloads.

  ca [--output FILE]
      Download the raw root CA certificate (zt-jump-ca.crt).

  doctor [--json]
      Run server-side checks: overlay IP, certificates, DoT probe, resolver.

  start | stop | restart
      Control the sys-zerotier-jump system service.
`

const serviceSysZeroTierJumpStatusHelp = `Usage: remote-agent service --sys zerotier jump status [--json]

Options:
  --json      Print the server response as JSON.
  -h, --help  Show this help message.
`

const serviceSysZeroTierJumpZonesHelp = `Usage: remote-agent service --sys zerotier jump zones [--add DOMAIN] [--remove DOMAIN] [--json]

Options:
  --add DOMAIN     Add a zone suffix. Repeatable.
  --remove DOMAIN  Remove a zone suffix. Repeatable.
  --json           Print the resulting config as JSON.
  -h, --help       Show this help message.
`

const serviceSysZeroTierJumpProfileHelp = `Usage: remote-agent service --sys zerotier jump profile [--mode all-in-one|ca|dot] [--output FILE]

Options:
  --mode MODE     all-in-one (default), ca, or dot.
  --output FILE   Output path (default zt-jump.mobileconfig / zt-jump-ca.mobileconfig / zt-jump-dot.mobileconfig).
  -h, --help      Show this help message.
`

const serviceSysZeroTierJumpCAHelp = `Usage: remote-agent service --sys zerotier jump ca [--output FILE]

Options:
  --output FILE   Output path (default zt-jump-ca.crt).
  -h, --help      Show this help message.
`

const serviceSysZeroTierJumpDoctorHelp = `Usage: remote-agent service --sys zerotier jump doctor [--json]

Options:
  --json      Print the server response as JSON.
  -h, --help  Show this help message.
`

func runServiceSysZeroTierJump(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 || wantsHelp(args) {
		fmt.Print(serviceSysZeroTierJumpHelp)
		return nil
	}
	switch args[0] {
	case "status":
		return runZeroTierJumpStatus(resolve, args[1:])
	case "zones":
		return runZeroTierJumpZones(resolve, args[1:])
	case "profile":
		return runZeroTierJumpProfile(resolve, args[1:])
	case "ca":
		return runZeroTierJumpCA(resolve, args[1:])
	case "doctor":
		return runZeroTierJumpDoctor(resolve, args[1:])
	case "start", "stop", "restart":
		action := args[0]
		if len(args) > 1 {
			return fmt.Errorf("zerotier jump %s takes no arguments, got %v", action, args[1:])
		}
		cli, err := resolve()
		if err != nil {
			return err
		}
		switch action {
		case "start":
			_, err = cli.StartService("sys-zerotier-jump")
		case "stop":
			err = cli.StopService("sys-zerotier-jump")
		case "restart":
			err = cli.RestartService("sys-zerotier-jump")
		}
		if err != nil {
			return err
		}
		fmt.Printf("ZeroTier Jump %s OK\n", action)
		return nil
	case "-h", "--help":
		fmt.Print(serviceSysZeroTierJumpHelp)
		return nil
	default:
		return fmt.Errorf("unknown zerotier jump subcommand: %s", args[0])
	}
}

func runZeroTierJumpStatus(resolve func() (*client.Client, error), args []string) error {
	var asJSON bool
	args, err := flags.
		Bool("--json", &asJSON).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierJumpStatusHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("zerotier jump status takes no positional arguments, got %v", args)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	st, err := cli.ZeroTierJumpStatus()
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(st)
	}
	state := "stopped"
	if st.Running {
		state = "running"
	}
	fmt.Printf("ZeroTier Jump  %s\n", state)
	fmt.Printf("Overlay IP     %s\n", displayOrDash(st.OverlayIP))
	fmt.Printf("DoT            %s\n", listenerWord(st.DoTAddr, st.Running))
	fmt.Printf("SNI proxy      %s\n", listenerWord(st.SNIAddr, st.Running))
	fmt.Printf("Resolver       %s\n", displayOrDash(st.Resolver))
	fmt.Printf("Zones          %d\n", len(st.Zones))
	fmt.Printf("ServerName     %s\n", displayOrDash(st.ServerName))
	if st.Certificates.RootExpires != "" {
		fmt.Printf("Root CA        %s\n", st.Certificates.RootExpires)
	}
	if st.Certificates.LeafExpires != "" {
		fmt.Printf("DoT leaf       %s\n", st.Certificates.LeafExpires)
	}
	if st.LastError != "" {
		fmt.Printf("Last error     %s\n", st.LastError)
	}
	if len(st.Activity) > 0 {
		fmt.Println("ACTIVITY")
		for _, a := range st.Activity {
			line := fmt.Sprintf("  %s %-4s %-24s %s", a.Time, a.Kind, a.Host, a.Detail)
			if !a.OK {
				line += " (ERROR)"
			}
			fmt.Println(line)
		}
	}
	return nil
}

func listenerWord(addr string, running bool) string {
	if !running {
		return "stopped"
	}
	if addr == "" {
		return "running"
	}
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return ":" + addr[i+1:] + " running"
	}
	return addr + " running"
}

func printJSON(v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}

func runZeroTierJumpZones(resolve func() (*client.Client, error), args []string) error {
	var add, remove []string
	var asJSON bool
	args, err := flags.
		StringSlice("--add", &add).
		StringSlice("--remove", &remove).
		Bool("--json", &asJSON).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierJumpZonesHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("zerotier jump zones takes no positional arguments, got %v", args)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	cfg, err := cli.ZeroTierJumpConfig()
	if err != nil {
		return err
	}
	changed := len(add) > 0 || len(remove) > 0
	if changed {
		zones := append([]string(nil), cfg.Zones...)
		for _, z := range add {
			z = strings.ToLower(strings.TrimSpace(z))
			if z != "" && !zeroTierContainsString(zones, z) {
				zones = append(zones, z)
			}
		}
		for _, z := range remove {
			z = strings.ToLower(strings.TrimSpace(z))
			zones = zeroTierRemoveString(zones, z)
		}
		cfg, err = cli.ZeroTierJumpUpdateZones(zones)
		if err != nil {
			return err
		}
	}
	if asJSON {
		return printJSON(cfg)
	}
	for _, z := range cfg.Zones {
		fmt.Println(z)
	}
	return nil
}

func zeroTierContainsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func zeroTierRemoveString(list []string, v string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s != v {
			out = append(out, s)
		}
	}
	return out
}

func runZeroTierJumpProfile(resolve func() (*client.Client, error), args []string) error {
	mode := "all-in-one"
	output := ""
	args, err := flags.
		String("--mode", &mode).
		String("--output", &output).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierJumpProfileHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("zerotier jump profile takes no positional arguments, got %v", args)
	}
	m := jump.ProfileMode(strings.ToLower(strings.TrimSpace(mode)))
	switch m {
	case jump.ProfileAllInOne, jump.ProfileCAOnly, jump.ProfileDoTOnly:
	default:
		return fmt.Errorf("invalid --mode %q (want all-in-one, ca or dot)", mode)
	}
	if output == "" {
		switch m {
		case jump.ProfileAllInOne:
			output = "zt-jump.mobileconfig"
		case jump.ProfileCAOnly:
			output = "zt-jump-ca.mobileconfig"
		case jump.ProfileDoTOnly:
			output = "zt-jump-dot.mobileconfig"
		}
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	data, err := cli.ZeroTierJumpProfile(m)
	if err != nil {
		return err
	}
	if err := os.WriteFile(output, data, 0600); err != nil {
		return err
	}
	fmt.Printf("wrote %s (%d bytes)\n", output, len(data))
	return nil
}

func runZeroTierJumpCA(resolve func() (*client.Client, error), args []string) error {
	output := "zt-jump-ca.crt"
	args, err := flags.
		String("--output", &output).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierJumpCAHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("zerotier jump ca takes no positional arguments, got %v", args)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	data, err := cli.ZeroTierJumpCA()
	if err != nil {
		return err
	}
	if err := os.WriteFile(output, data, 0600); err != nil {
		return err
	}
	fmt.Printf("wrote %s (%d bytes)\n", output, len(data))
	return nil
}

func runZeroTierJumpDoctor(resolve func() (*client.Client, error), args []string) error {
	var asJSON bool
	args, err := flags.
		Bool("--json", &asJSON).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysZeroTierJumpDoctorHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("zerotier jump doctor takes no positional arguments, got %v", args)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	res, err := cli.ZeroTierJumpCheck()
	if err != nil {
		return err
	}
	if asJSON {
		if err := printJSON(res); err != nil {
			return err
		}
		if !res.OK {
			return errors.New("ZeroTier Jump doctor found failures")
		}
		return nil
	}
	for _, c := range res.Checks {
		tag := "ok"
		if !c.OK {
			tag = "fail"
		}
		fmt.Printf("[%s] %-14s %s\n", tag, c.Name, c.Detail)
	}
	if !res.OK {
		return errors.New("ZeroTier Jump doctor found failures")
	}
	return nil
}
