package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/ai-critic/client"
	serverexec "github.com/xhd2015/ai-critic/server/exec"
	"github.com/xhd2015/ai-critic/server/tunnel"
	"github.com/xhd2015/ai-critic/server/tunnelauth"
	"github.com/xhd2015/less-gen/flags"
)

const serviceSysHelp = `Usage: remote-agent service --sys <subsystem> <subcommand> [args...]

Operate server-owned system services.

Subsystems:
  tunnel      Signed-URL WebSocket tunnel peers and tokens.
              Run 'service --sys tunnel --help' for details.
  zerotier    Local ZeroTier One daemon, network membership and peers.
              Run 'service --sys zerotier --help' for details.
`

const serviceSysTunnelHelp = `Usage: remote-agent service --sys tunnel <subcommand> [args...]

Operate the server-owned Tunnel Service (system service "Tunnel Service").

Subcommands:
  sign [--name NAME] [--ttl DURATION] [--base-url URL] [--keep]
      Mint a signed register URL and save the token in the server's data file.
      Re-signing rotates the URL unless --keep is passed.

  status [--json]
      Show the signed URL(s) and connected peers.

  revoke [--id ID]
      Revoke one token by id; with no --id revokes every signed token.

  register --name NAME <url>
      Connect this machine to a Tunnel Service as peer NAME. Runs in the
      foreground, keeps a WebSocket open, reconnects after network drops, and
      executes the commands the Tunnel Service forwards. Auth rejections
      (403/401) exit immediately.
`

const serviceSysTunnelSignHelp = `Usage: remote-agent service --sys tunnel sign [options...]

Options:
  --name NAME       Bind the token to one peer name (optional).
  --ttl DURATION   Token lifetime, e.g. 24h. Default: never expires.
  --base-url URL   Public base URL of this server (default: discovered).
  --keep           Keep existing tokens instead of rotating them.
  -h, --help       Show this help message.
`

const serviceSysTunnelStatusHelp = `Usage: remote-agent service --sys tunnel status [--json]

Options:
  --json      Print the server response as JSON.
  -h, --help  Show this help message.
`

const serviceSysTunnelRevokeHelp = `Usage: remote-agent service --sys tunnel revoke [--id ID]

With no --id, every signed token is revoked.

Options:
  --id ID     Revoke only this token id.
  -h, --help  Show this help message.
`

const serviceSysTunnelRegisterHelp = `Usage: remote-agent service --sys tunnel register --name NAME <url> [options]

Connect this machine as peer NAME using the signed register URL from the
Tunnel Service owner (for example the macmini's ai-critic server).

Options:
  --name NAME                Peer name to register as (required).
  --forward ADDR             Where a dialled stream connects to on this machine:
                             "local" (the ai-critic server this machine runs,
                             http://127.0.0.1:23712) or http://host:port.
                             Default: local.
  --forward-token-file PATH  Where the credential for that server is read from
                             (default: $AI_CRITIC_HOME/server-credentials, else
                             $HOME/.ai-critic/server-credentials). The peer
                             attaches it to every forwarded request; the
                             owner's token never reaches this host's server.
  -h, --help                 Show this help message.
`

// runServiceSys dispatches `service --sys <subsystem> ...`.
func runServiceSys(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 || wantsHelp(args) {
		fmt.Print(serviceSysHelp)
		return nil
	}
	switch args[0] {
	case "tunnel":
		return runServiceSysTunnel(resolve, args[1:])
	case "zerotier":
		return runServiceSysZeroTier(resolve, args[1:])
	default:
		return fmt.Errorf("unknown --sys subsystem: %s (supported: tunnel, zerotier)", args[0])
	}
}

func runServiceSysTunnel(resolve func() (*client.Client, error), args []string) error {
	if len(args) == 0 {
		fmt.Print(serviceSysTunnelHelp)
		return nil
	}
	switch args[0] {
	case "sign":
		return runTunnelSign(resolve, args[1:])
	case "status":
		return runTunnelStatus(resolve, args[1:])
	case "revoke":
		return runTunnelRevoke(resolve, args[1:])
	case "register":
		return runTunnelRegister(args[1:])
	case "-h", "--help":
		fmt.Print(serviceSysTunnelHelp)
		return nil
	default:
		return fmt.Errorf("unknown tunnel subcommand: %s", args[0])
	}
}

func runTunnelSign(resolve func() (*client.Client, error), args []string) error {
	var name, ttlStr, baseURL string
	var keep bool
	args, err := flags.
		String("--name", &name).
		String("--ttl", &ttlStr).
		String("--base-url", &baseURL).
		Bool("--keep", &keep).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysTunnelSignHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("tunnel sign takes no positional arguments, got %v", args)
	}
	var ttlSeconds int64
	if ttlStr != "" {
		d, err := time.ParseDuration(ttlStr)
		if err != nil {
			return fmt.Errorf("invalid --ttl %q: %w", ttlStr, err)
		}
		if d > 0 {
			ttlSeconds = int64(d / time.Second)
		}
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	res, err := cli.TunnelSign(tunnel.SignRequest{
		Name:       name,
		TTLSeconds: ttlSeconds,
		BaseURL:    baseURL,
		Keep:       keep,
	})
	if err != nil {
		return err
	}
	expires := "never"
	if res.ExpiresAt != "" {
		expires = res.ExpiresAt
	}
	fmt.Printf("token    %s\n", res.Token)
	fmt.Printf("url      %s\n", res.URL)
	fmt.Printf("expires  %s\n", expires)
	return nil
}

func runTunnelStatus(resolve func() (*client.Client, error), args []string) error {
	var asJSON bool
	args, err := flags.
		Bool("--json", &asJSON).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysTunnelStatusHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("tunnel status takes no positional arguments, got %v", args)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	status, err := cli.TunnelStatus()
	if err != nil {
		return err
	}
	if asJSON {
		data, err := json.MarshalIndent(status, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}
	state := "stopped"
	if status.Running {
		state = "running"
	}
	fmt.Printf("Tunnel Service  %s\n", state)
	if len(status.Tokens) == 0 {
		fmt.Printf("Signed URL      (none — run 'service --sys tunnel sign')\n")
	} else {
		for _, tok := range status.Tokens {
			expires := "never expires"
			if tok.ExpiresAt != "" {
				expires = "expires " + tok.ExpiresAt
			}
			fmt.Printf("Signed URL      %s (%s)\n", tok.URL, expires)
		}
	}
	if len(status.Peers) == 0 {
		fmt.Println("Peers           none connected")
		return nil
	}
	fmt.Println("PEERS")
	fmt.Printf("  %-12s %-10s %-10s %s\n", "NAME", "STATE", "SINCE", "REMOTE")
	for _, p := range status.Peers {
		since := p.ConnectedAt
		if len(since) >= 19 {
			since = since[11:19] + "Z"
		}
		remote := p.Host
		if remote == "" {
			remote = p.RemoteAddr
		}
		fmt.Printf("  %-12s %-10s %-10s %s\n", p.Name, p.State, since, remote)
	}
	return nil
}

func runTunnelRevoke(resolve func() (*client.Client, error), args []string) error {
	var id string
	args, err := flags.
		String("--id", &id).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysTunnelRevokeHelp) }).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) > 0 {
		return fmt.Errorf("tunnel revoke takes no positional arguments, got %v", args)
	}
	cli, err := resolve()
	if err != nil {
		return err
	}
	if err := cli.TunnelRevoke(id); err != nil {
		return err
	}
	if id == "" {
		fmt.Println("revoked all signed tokens")
	} else {
		fmt.Printf("revoked token %s\n", id)
	}
	return nil
}

// runTunnelRegister is the standalone peer side: no ai-critic server is
// required on this machine. It dials the signed URL outbound, keeps the
// WebSocket open, reconnects on network errors, and executes forwarded
// commands locally.
// parseTunnelRegisterFlags parses the register command's flags and leaves the
// positional <url> in rest. It is separate from the reconnect loop so tests can
// drive the flag surface (notably `--forward local`) without opening a tunnel.
func parseTunnelRegisterFlags(args []string) (name, forwardTarget, forwardTokenFile string, rest []string, err error) {
	rest, err = flags.
		String("--name", &name).
		String("--forward", &forwardTarget).
		String("--forward-token-file", &forwardTokenFile).
		HelpFunc("-h,--help", func() { fmt.Print(serviceSysTunnelRegisterHelp) }).
		HelpNoExit().
		Parse(args)
	return name, forwardTarget, forwardTokenFile, rest, err
}

func runTunnelRegister(args []string) error {
	name, forwardTarget, forwardTokenFile, rest, err := parseTunnelRegisterFlags(args)
	args = rest
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if name == "" {
		return fmt.Errorf("tunnel register requires --name NAME")
	}
	if !tunnelauth.ValidName(name) {
		return fmt.Errorf("invalid tunnel name %q", name)
	}
	if len(args) != 1 {
		return fmt.Errorf("tunnel register requires exactly one <url> argument")
	}
	rawURL := strings.TrimSpace(args[0])
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("invalid tunnel url %q", rawURL)
	}
	if u.Query().Get(tunnelauth.TokenQuery) == "" {
		return fmt.Errorf("tunnel url must carry the signed %s parameter", tunnelauth.TokenQuery)
	}
	q := u.Query()
	q.Set(tunnelauth.NameQuery, name)
	u.RawQuery = q.Encode()
	dialURL := u.String()

	forward, err := newPeerForward(forwardTarget, forwardTokenFile)
	if err != nil {
		return err
	}
	if warn := forward.Warn(); warn != "" {
		fmt.Fprintf(os.Stderr, "warning: %s; dialled streams will be refused until it is readable\n", warn)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	displayURL := *u
	dq := displayURL.Query()
	dq.Del(tunnelauth.TokenQuery)
	displayURL.RawQuery = dq.Encode()

	backoff := time.Second
	const maxBackoff = 30 * time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		conn, resp, err := dialTunnel(ctx, dialURL)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if resp != nil {
				if terminal := classifyTunnelRejection(resp); terminal != nil {
					return terminal
				}
			}
			fmt.Fprintf(os.Stderr, "warning: connect failed: %v; retrying in %s\n", err, backoff)
			if !sleepTunnelBackoff(ctx, backoff) {
				return nil
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}
		backoff = time.Second
		_ = conn.SetReadDeadline(time.Time{})

		// Announce ourselves; the server keeps name as its registry key and
		// uses host/version for display.
		hostname, _ := os.Hostname()
		var wmu sync.Mutex
		writeFrame := func(f tunnel.Frame) error {
			wmu.Lock()
			defer wmu.Unlock()
			return conn.WriteJSON(f)
		}
		_ = writeFrame(tunnel.Frame{Type: tunnel.FrameHello, Name: name, Host: hostname, Version: versionString(), Caps: []string{tunnel.CapDial}})

		fmt.Printf("connected  %s → %s\n", name, displayURL.String())
		fmt.Println("waiting for commands; Ctrl-C to disconnect")

		readErr := serveTunnelPeer(ctx, conn, writeFrame, forward)
		_ = conn.Close()
		if ctx.Err() != nil {
			fmt.Println("disconnected")
			return nil
		}
		fmt.Fprintf(os.Stderr, "warning: tunnel disconnected: %v; reconnecting in %s\n", readErr, backoff)
		if !sleepTunnelBackoff(ctx, backoff) {
			return nil
		}
	}
}

func versionString() string {
	return "remote-agent"
}

func dialTunnel(ctx context.Context, rawURL string) (*websocket.Conn, *http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid tunnel url %q: %w", rawURL, err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	}
	dialURL := u.String()
	fp, err := tunnelauth.New(time.Now(), nil)
	if err != nil {
		return nil, nil, err
	}
	enc, err := tunnelauth.Encode(fp)
	if err != nil {
		return nil, nil, err
	}
	header := http.Header{}
	header.Set(tunnelauth.HeaderName, enc)
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, dialURL, header)
	if err != nil && resp == nil {
		return nil, nil, err
	}
	return conn, resp, err
}

func classifyTunnelRejection(resp *http.Response) error {
	if resp == nil || resp.StatusCode < 400 || resp.StatusCode >= 500 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	_ = resp.Body.Close()
	reason := strings.TrimSpace(string(body))
	switch resp.StatusCode {
	case http.StatusForbidden:
		return fmt.Errorf("register rejected: %s (client fingerprint rejected)", resp.Status)
	case http.StatusUnauthorized:
		return fmt.Errorf("register rejected: %s (signed token rejected)", resp.Status)
	default:
		if reason != "" {
			return fmt.Errorf("register rejected: %s (%s)", resp.Status, reason)
		}
		return fmt.Errorf("register rejected: %s", resp.Status)
	}
}

func sleepTunnelBackoff(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// serveTunnelPeer reads frames until the connection drops or ctx ends: `exec`
// runs a command, `dial` opens a byte stream to the forward target
// (docs/arch/opaque-transport-layer.md), and the stream frames feed it.
func serveTunnelPeer(ctx context.Context, conn *websocket.Conn, writeFrame func(tunnel.Frame) error, forward *peerForward) error {
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()
	streams := newPeerStreams()
	defer streams.closeAll()
	for {
		var f tunnel.Frame
		if err := conn.ReadJSON(&f); err != nil {
			return err
		}
		switch f.Type {
		case tunnel.FrameExec:
			frame := f
			go runPeerExec(ctx, frame, writeFrame)
		case tunnel.FrameDial:
			frame := f
			go runPeerDial(ctx, frame, writeFrame, forward, streams)
		case tunnel.FrameData, tunnel.FrameEOF, tunnel.FrameReset:
			streams.deliver(f)
		}
	}
}

func runPeerExec(ctx context.Context, f tunnel.Frame, writeFrame func(tunnel.Frame) error) {
	emittedError := false
	emit := func(ev serverexec.Event) error {
		if ev.Type == "error" {
			emittedError = true
		}
		return writeFrame(tunnel.Frame{
			Type:    ev.Type,
			ID:      f.ID,
			Data:    ev.Data,
			Code:    ev.Code,
			Message: ev.Message,
		})
	}
	_, err := serverexec.Run(ctx, serverexec.ExecRequest{
		Argv:  f.Argv,
		Stdin: f.Stdin,
	}, emit)
	if err != nil && !emittedError {
		_ = emit(serverexec.Event{Type: "error", Message: err.Error()})
	}
}
