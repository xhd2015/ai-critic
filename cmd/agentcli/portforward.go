package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/xhd2015/less-gen/flags"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/server/tcpforward"
)

func portForwardHelpText() string {
	return fmt.Sprintf(`Usage: %[1]s port forward --local [host:]<port> --remote [host:]port [OPTIONS]

Tunnel one local TCP port to a port the pod can reach, over the server's
WebSocket endpoint, and stay in the foreground until Ctrl-C. The pod does the
dialing, so '--remote 5432' is the pod's own loopback and '--remote db.uat:5432'
makes the pod a jump host.

  --local  15000          listen on 127.0.0.1:15000 and [::1]:15000
                          (so both localhost:15000 and 127.0.0.1:15000 work)
  --local  :15000         listen on every local address (warns)
  --local  0.0.0.0:15000  listen on that address only
  --local  0              pick a free port and print it
  --remote 5432           the pod dials 127.0.0.1:5432
  --remote db.uat:5432    the pod dials db.uat:5432

Options:
  --local [host:]<port>   local address to listen on (required, once)
  --remote [host:]port    what the pod dials (required, once)
  --timeout SEC           stop after SEC seconds (default: until Ctrl-C)
  --json                  one JSON event per line on stdout
  -q, --quiet             no per-connection lines
  -v, --verbose           add the WebSocket handshake time to "connected"
  --dry-run               print the plan, listen to nothing
  -h, --help

Log (stdout; warnings on stderr):
  forward   127.0.0.1:15000, [::1]:15000 -> pod 127.0.0.1:15000
  listening Ctrl-C to stop
  accepted  #1 127.0.0.1:50123
  connected #1 127.0.0.1:50123 -> 127.0.0.1:15000
  closed    #1 127.0.0.1:50123  1.2s, sent 2.4 KiB, received 812 B
  stopped   2 connection(s), sent 2.4 KiB, received 812 B over 5.6s
`, active.Name)
}

// portForwardConfig is the parsed command line.
type portForwardConfig struct {
	localRaw  string
	remoteRaw string
	timeout   int
	jsonOut   bool
	quiet     bool
	verbose   bool
	dryRun    bool
}

// runPortForward implements `port forward`.
func runPortForward(resolve func() (*client.Client, error), args []string) error {
	return runPortForwardWithIO(resolve, args, os.Stdout, os.Stderr)
}

func runPortForwardWithIO(resolve func() (*client.Client, error), args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, portForwardHelpText())
		return nil
	}
	var cfg portForwardConfig
	rest, err := flags.
		String("--local", &cfg.localRaw).
		String("--remote", &cfg.remoteRaw).
		Int("--timeout", &cfg.timeout).
		Bool("--json", &cfg.jsonOut).
		Bool("-q,--quiet", &cfg.quiet).
		Bool("-v,--verbose", &cfg.verbose).
		Bool("--dry-run", &cfg.dryRun).
		Help("-h,--help", portForwardHelpText()).
		HelpNoExit().
		Parse(args)
	if err != nil {
		if errors.Is(err, flags.ErrHelp) {
			return nil
		}
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("port forward takes no arguments (got %q)", rest[0])
	}
	// One mapping per run: a second --local or --remote is a mistake, not a list.
	if countFlag(args, "--local") > 1 {
		return fmt.Errorf("--local may only be given once")
	}
	if countFlag(args, "--remote") > 1 {
		return fmt.Errorf("--remote may only be given once")
	}
	if strings.TrimSpace(cfg.localRaw) == "" || strings.TrimSpace(cfg.remoteRaw) == "" {
		return fmt.Errorf("--local and --remote are both required")
	}
	if cfg.timeout < 0 {
		return fmt.Errorf("--timeout must be >= 0 (got %d)", cfg.timeout)
	}
	local, err := parsePortForwardLocal(cfg.localRaw)
	if err != nil {
		return fmt.Errorf("invalid --local %q: %v", cfg.localRaw, err)
	}
	target, err := parsePortForwardRemote(cfg.remoteRaw)
	if err != nil {
		return fmt.Errorf("invalid --remote %q: %v", cfg.remoteRaw, err)
	}

	cli, err := resolve()
	if err != nil {
		return err
	}

	log := &portForwardLog{stdout: stdout, stderr: stderr, jsonOut: cfg.jsonOut, quiet: cfg.quiet, verbose: cfg.verbose}
	// Listening beyond the loopback is allowed, but never quietly: this exposes a
	// pod port to the network this Mac is on.
	if local.wildcard {
		log.warnf("%s listens on every interface: anyone on this network reaches that pod port", local.raw)
	}

	if cfg.dryRun {
		wsURL, uerr := cli.TCPForwardURL(target)
		fmt.Fprintf(stdout, "[dry-run] would listen %s -> pod %s\n", strings.Join(local.plannedAddrs(), ", "), target)
		if uerr == nil {
			fmt.Fprintf(stdout, "[dry-run] would dial %s\n", wsURL)
		}
		return nil
	}

	listeners, err := bindPortForwardLocal(local)
	if err != nil {
		return err
	}
	addrs := listenerAddrs(listeners)

	// Ctrl-C (or --timeout) ends the run: the listeners go first, then whatever
	// tunnels are still open, so the command never leaves a port behind.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(cfg.timeout)*time.Second)
		defer cancel()
	}

	p := &portForwarder{cli: cli, target: target, log: log, ctx: ctx}
	log.forward(addrs, target)
	log.listening(addrs, target, cli.Server, cfg.timeout)

	go func() {
		<-ctx.Done()
		p.shutdown(listeners)
	}()
	for _, ln := range listeners {
		go p.acceptLoop(ln)
	}

	<-ctx.Done()
	p.wg.Wait()
	log.stopped(p.conns.Load(), p.sent.Load(), p.received.Load(), p.started)
	return nil
}

// portForwarder runs the accept loops of one mapping.
type portForwarder struct {
	cli    *client.Client
	target string
	log    *portForwardLog
	ctx    context.Context

	wg       sync.WaitGroup
	seq      atomic.Int64
	conns    atomic.Int64
	sent     atomic.Int64
	received atomic.Int64
	started  time.Time

	mu     sync.Mutex
	active map[net.Conn]struct{}
	closed bool
}

func (p *portForwarder) acceptLoop(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		p.wg.Add(1)
		if !p.track(c) {
			// shutting down: the listener was closed under us
			p.wg.Done()
			_ = c.Close()
			return
		}
		go func() {
			defer p.wg.Done()
			defer p.untrack(c)
			p.handle(c)
		}()
	}
}

func (p *portForwarder) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	if p.active == nil {
		p.active = map[net.Conn]struct{}{}
	}
	if p.started.IsZero() {
		p.started = time.Now()
	}
	p.active[c] = struct{}{}
	return true
}

func (p *portForwarder) untrack(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, c)
	_ = c.Close()
}

// shutdown closes the listeners, then every tunnel still open: closing the
// sockets is what ends the two copy goroutines inside Splice.
func (p *portForwarder) shutdown(listeners []net.Listener) {
	p.mu.Lock()
	p.closed = true
	conns := make([]net.Conn, 0, len(p.active))
	for c := range p.active {
		conns = append(conns, c)
	}
	p.mu.Unlock()
	for _, ln := range listeners {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

func (p *portForwarder) handle(c net.Conn) {
	seq := p.seq.Add(1)
	peer := c.RemoteAddr().String()
	start := time.Now()
	p.conns.Add(1)
	p.log.accepted(seq, peer)

	ws, err := p.cli.DialTCP(p.ctx, p.target)
	if err != nil {
		p.log.warnf("pod could not dial %s: %v", p.target, err)
		p.log.failed(seq, peer, p.target, err)
		p.log.closed(seq, peer, time.Since(start), 0, 0, "")
		return
	}
	p.log.connected(seq, peer, p.target, time.Since(start))

	sent, received := tcpforward.Splice(ws, c)
	p.sent.Add(sent)
	p.received.Add(received)
	p.log.closed(seq, peer, time.Since(start), sent, received, "")
}

// ---- local/remote specs ------------------------------------------------------

// portForwardLocal is a parsed --local: the addresses to bind and the port.
type portForwardLocal struct {
	raw string
	// hosts are bound in order; "" means every address. implicit marks an
	// address that may be skipped when the family is unavailable (the [::1] half
	// of a bare port on a host with IPv6 off).
	hosts    []string
	implicit []bool
	port     int
	wildcard bool
}

// plannedAddrs renders the addresses for a dry run, before anything binds.
func (l portForwardLocal) plannedAddrs() []string {
	out := make([]string, 0, len(l.hosts))
	for _, h := range l.hosts {
		out = append(out, net.JoinHostPort(h, strconv.Itoa(l.port)))
	}
	return out
}

// parsePortForwardLocal reads `[host:]port`: a bare port means both loopbacks
// (localhost may resolve to either), `:port` means every address.
func parsePortForwardLocal(raw string) (portForwardLocal, error) {
	raw = strings.TrimSpace(raw)
	spec := portForwardLocal{raw: raw}
	if raw == "" {
		return spec, fmt.Errorf("port is required")
	}
	if !strings.Contains(raw, ":") {
		port, err := parsePortNumber(raw, 0, 65535)
		if err != nil {
			return spec, err
		}
		// A bare port listens on both loopbacks: localhost may resolve to ::1.
		spec.port = port
		spec.hosts = []string{"127.0.0.1", "::1"}
		spec.implicit = []bool{false, true}
		return spec, nil
	}
	if strings.HasPrefix(raw, ":") && strings.Count(raw, ":") == 1 {
		port, err := parsePortNumber(raw[1:], 0, 65535)
		if err != nil {
			return spec, err
		}
		spec.port = port
		spec.hosts = []string{""}
		spec.implicit = []bool{false}
		spec.wildcard = true
		return spec, nil
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		return spec, fmt.Errorf("want [host:]port: %v", err)
	}
	port, err := parsePortNumber(portStr, 0, 65535)
	if err != nil {
		return spec, err
	}
	spec.port = port
	spec.hosts = []string{host}
	spec.implicit = []bool{false}
	spec.wildcard = host == "" || host == "0.0.0.0" || host == "::"
	return spec, nil
}

// parsePortForwardRemote reads `[host:]port` for what the pod dials: a bare port
// (or `:port`) is the pod's own loopback.
func parsePortForwardRemote(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("port is required")
	}
	if !strings.Contains(raw, ":") {
		port, err := parsePortNumber(raw, 1, 65535)
		if err != nil {
			return "", err
		}
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		return "", fmt.Errorf("want [host:]port: %v", err)
	}
	port, err := parsePortNumber(portStr, 1, 65535)
	if err != nil {
		return "", err
	}
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func parsePortNumber(s string, min, max int) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("port must be %d-%d", min, max)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("port must be %d-%d", min, max)
	}
	return n, nil
}

// bindPortForwardLocal opens the listeners a spec asks for. The implicit [::1]
// half of a bare port is skipped when the host has no IPv6 instead of failing
// the whole run.
func bindPortForwardLocal(spec portForwardLocal) ([]net.Listener, error) {
	var listeners []net.Listener
	port := spec.port
	for i, host := range spec.hosts {
		p := port
		if p == 0 && i > 0 && len(listeners) > 0 {
			// one ephemeral port for every address of this run
			if tcpAddr, ok := listeners[0].Addr().(*net.TCPAddr); ok {
				p = tcpAddr.Port
			}
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(p)))
		if err != nil {
			if spec.implicit[i] {
				continue
			}
			for _, prev := range listeners {
				_ = prev.Close()
			}
			return nil, err
		}
		listeners = append(listeners, ln)
	}
	if len(listeners) == 0 {
		return nil, fmt.Errorf("no local address could be bound for %q", spec.raw)
	}
	return listeners, nil
}

func listenerAddrs(listeners []net.Listener) []string {
	out := make([]string, 0, len(listeners))
	for _, ln := range listeners {
		out = append(out, ln.Addr().String())
	}
	return out
}

// countFlag counts how often a flag appears, in either the `--x v` or `--x=v`
// form: the flag helper keeps the last value, so a repeat has to be caught here.
func countFlag(args []string, name string) int {
	n := 0
	for _, a := range args {
		if a == name || strings.HasPrefix(a, name+"=") {
			n++
		}
	}
	return n
}

// ---- logging -----------------------------------------------------------------

// portForwardLog prints the short per-connection log, or JSON events when asked.
type portForwardLog struct {
	stdout  io.Writer
	stderr  io.Writer
	jsonOut bool
	quiet   bool
	verbose bool

	mu sync.Mutex
}

func (l *portForwardLog) line(label, rest string) {
	// --json replaces every human line with an event.
	if l.jsonOut {
		return
	}
	if l.quiet && (label == "accepted" || label == "connected" || label == "closed") {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.stdout, "%-10s%s\n", label, rest)
}

func (l *portForwardLog) event(v map[string]any) {
	if !l.jsonOut {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.stdout, "%s\n", b)
}

func (l *portForwardLog) warnf(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.stderr, "warning: "+format+"\n", a...)
}

func (l *portForwardLog) forward(addrs []string, target string) {
	if l.jsonOut {
		return
	}
	l.line("forward", fmt.Sprintf("%s -> pod %s", strings.Join(addrs, ", "), target))
}

func (l *portForwardLog) listening(addrs []string, target, server string, timeout int) {
	l.event(map[string]any{"event": "listening", "addrs": addrs, "target": target,
		"server": server, "timeout_sec": timeout})
	rest := "Ctrl-C to stop"
	if timeout > 0 {
		rest = fmt.Sprintf("Ctrl-C to stop, stopping after %ds", timeout)
	}
	l.line("listening", rest)
}

func (l *portForwardLog) accepted(seq int64, peer string) {
	l.event(map[string]any{"event": "accepted", "conn": seq, "peer": peer})
	l.line("accepted", fmt.Sprintf("#%d %s", seq, peer))
}

func (l *portForwardLog) connected(seq int64, peer, target string, wsHandshake time.Duration) {
	ev := map[string]any{"event": "connected", "conn": seq, "peer": peer, "target": target,
		"ws_ms": wsHandshake.Milliseconds()}
	l.event(ev)
	rest := fmt.Sprintf("#%d %s -> %s", seq, peer, target)
	if l.verbose {
		rest += fmt.Sprintf("  (ws %s)", shortDuration(wsHandshake))
	}
	l.line("connected", rest)
}

func (l *portForwardLog) closed(seq int64, peer string, dur time.Duration, sent, received int64, reason string) {
	ev := map[string]any{"event": "closed", "conn": seq, "peer": peer,
		"sent_bytes": sent, "received_bytes": received, "duration_ms": dur.Milliseconds()}
	if reason != "" {
		ev["reason"] = reason
	}
	l.event(ev)
	rest := fmt.Sprintf("#%d %s  %s, sent %s, received %s", seq, peer, shortDuration(dur), humanBytes(sent), humanBytes(received))
	if l.verbose && reason != "" {
		rest += fmt.Sprintf("  reason=%s", reason)
	}
	l.line("closed", rest)
}

// failed is the JSON shape of "could not reach the target"; the human form is a
// warning on stderr.
func (l *portForwardLog) failed(seq int64, peer, target string, err error) {
	l.event(map[string]any{"event": "error", "conn": seq, "peer": peer, "target": target, "error": err.Error()})
}

func (l *portForwardLog) stopped(conns, sent, received int64, started time.Time) {
	dur := time.Duration(0)
	if !started.IsZero() {
		dur = time.Since(started)
	}
	ev := map[string]any{"event": "stopped", "connections": conns,
		"sent_bytes": sent, "received_bytes": received, "duration_ms": dur.Milliseconds()}
	l.event(ev)
	if l.jsonOut {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.stdout, "%-10s%d connection(s), sent %s, received %s over %s\n",
		"stopped", conns, humanBytes(sent), humanBytes(received), shortDuration(dur))
}

func shortDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}
