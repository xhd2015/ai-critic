package agentcli

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/ai-critic/client"
	"github.com/xhd2015/ai-critic/server/tcpforward"
)

// safeBuffer is an io.Writer a background command and the test can share.
type safeBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitForOutput(t *testing.T, b *safeBuffer, needle string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if strings.Contains(b.String(), needle) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("output never contained %q:\n%s", needle, b.String())
}

// pfEchoTarget is a TCP listener that echoes what it reads.
func pfEchoTarget(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// pfTunnelServer mounts the tunnel endpoint and answers a client for it.
func pfTunnelServer(t *testing.T) (*client.Client, string) {
	t.Helper()
	mux := http.NewServeMux()
	tcpforward.RegisterAPI(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return client.New(srv.URL, "test-token"), pfEchoTarget(t)
}

func pfFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestParsePortForwardLocal(t *testing.T) {
	cases := []struct {
		raw      string
		hosts    []string
		port     int
		wildcard bool
	}{
		{"15000", []string{"127.0.0.1", "::1"}, 15000, false},
		{":15000", []string{""}, 15000, true},
		{"0.0.0.0:15000", []string{"0.0.0.0"}, 15000, true},
		{"127.0.0.1:15000", []string{"127.0.0.1"}, 15000, false},
		{"[::1]:15000", []string{"::1"}, 15000, false},
		{"localhost:15000", []string{"localhost"}, 15000, false},
		{"0", []string{"127.0.0.1", "::1"}, 0, false},
	}
	for _, c := range cases {
		got, err := parsePortForwardLocal(c.raw)
		if err != nil {
			t.Fatalf("%q: %v", c.raw, err)
		}
		if got.port != c.port || got.wildcard != c.wildcard || strings.Join(got.hosts, ",") != strings.Join(c.hosts, ",") {
			t.Fatalf("%q = hosts %v port %d wildcard %v", c.raw, got.hosts, got.port, got.wildcard)
		}
	}
	for _, raw := range []string{"", "abc", ":70000", "1.2.3.4:abc", "1.2.3.4:-1", "127.0.0.1:65536"} {
		if _, err := parsePortForwardLocal(raw); err == nil {
			t.Fatalf("%q accepted, want an error", raw)
		}
	}
}

func TestParsePortForwardRemote(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"5432", "127.0.0.1:5432"},
		{":5432", "127.0.0.1:5432"},
		{"db.uat:5432", "db.uat:5432"},
		{"127.0.0.1:8080", "127.0.0.1:8080"},
		{"[::1]:8080", "[::1]:8080"},
	}
	for _, c := range cases {
		got, err := parsePortForwardRemote(c.raw)
		if err != nil {
			t.Fatalf("%q: %v", c.raw, err)
		}
		if got != c.want {
			t.Fatalf("%q = %q, want %q", c.raw, got, c.want)
		}
	}
	for _, raw := range []string{"", "0", ":0", "host:70000", "host:abc"} {
		if _, err := parsePortForwardRemote(raw); err == nil {
			t.Fatalf("%q accepted, want an error", raw)
		}
	}
}

func TestPortForwardFlagErrors(t *testing.T) {
	never := func() (*client.Client, error) { return nil, fmt.Errorf("resolve must not be called") }
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--local", "15000"}, "--local and --remote are both required"},
		{[]string{"--remote", "15000"}, "--local and --remote are both required"},
		{[]string{"--local", "15000", "--local", "15432", "--remote", "15000"}, "--local may only be given once"},
		{[]string{"--local", "15000", "--remote", "15000", "--remote", "8080"}, "--remote may only be given once"},
		{[]string{"--local", "15000", "--remote", "15000", "extra"}, `port forward takes no arguments (got "extra")`},
		{[]string{"--local", "abc", "--remote", "15000"}, `invalid --local "abc"`},
		{[]string{"--local", "15000", "--remote", "70000"}, `invalid --remote "70000": port must be 1-65535`},
		{[]string{"--local", "15000", "--remote", "15000", "--timeout", "-1"}, "--timeout must be >= 0"},
	}
	for _, c := range cases {
		var out, errOut safeBuffer
		err := runPortForwardWithIO(never, c.args, &out, &errOut)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("args %v: err = %v, want %q", c.args, err, c.want)
		}
	}
}

func TestPortForwardHelp(t *testing.T) {
	var out, errOut safeBuffer
	if err := runPortForwardWithIO(nil, nil, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	help := out.String()
	for _, want := range []string{"--local [host:]<port>", "--remote [host:]port", "--dry-run", "-q, --quiet", "forward"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q", want)
		}
	}
	if !strings.Contains(portHelpText(), "forward --local") {
		t.Fatalf("port help does not list forward:\n%s", portHelpText())
	}
}

func TestPortForwardDryRun(t *testing.T) {
	cli, target := pfTunnelServer(t)
	var out, errOut safeBuffer
	if err := runPortForwardWithIO(func() (*client.Client, error) { return cli, nil },
		[]string{"--dry-run", "--local", "15000", "--remote", target}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, fmt.Sprintf("[dry-run] would listen 127.0.0.1:15000, [::1]:15000 -> pod %s", target)) {
		t.Fatalf("dry run = %q", got)
	}
	if !strings.Contains(got, "[dry-run] would dial ws://") || !strings.Contains(got, "/api/remote-agent/tcp?target=") {
		t.Fatalf("dry run misses the ws url: %q", got)
	}
}

// TestPortForwardEndToEnd: the command blocks in the foreground, both loopback
// addresses of a bare port answer, bytes go both ways, and Ctrl-C (here
// --timeout) stops it cleanly with a summary.
func TestPortForwardEndToEnd(t *testing.T) {
	cli, echo := pfTunnelServer(t)
	port := pfFreePort(t)
	var out, errOut safeBuffer
	done := make(chan error, 1)
	go func() {
		done <- runPortForwardWithIO(func() (*client.Client, error) { return cli, nil },
			[]string{"--local", strconv.Itoa(port), "--remote", echo, "--timeout", "2"}, &out, &errOut)
	}()
	waitForOutput(t, &out, "listening", 2*time.Second)
	if !strings.Contains(out.String(), fmt.Sprintf("forward   127.0.0.1:%d, [::1]:%d -> pod %s", port, port, echo)) {
		t.Fatalf("startup lines = %q", out.String())
	}

	// 127.0.0.1 works (the [::1] half is asserted separately below).
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("dial local: %v", err)
	}
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("echo = %q", buf)
	}
	_ = c.Close()

	// localhost may resolve to ::1, so the bare port listens there too.
	if v6, err := net.Dial("tcp6", fmt.Sprintf("[::1]:%d", port)); err == nil {
		if _, werr := v6.Write([]byte("v6")); werr == nil {
			got := make([]byte, 2)
			_ = v6.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, rerr := io.ReadFull(v6, got); rerr == nil && string(got) != "v6" {
				t.Fatalf("v6 echo = %q", got)
			}
		}
		_ = v6.Close()
	}

	if err := <-done; err != nil {
		t.Fatalf("run returned %v", err)
	}
	got := out.String()
	for _, want := range []string{"accepted  #1 127.0.0.1:", "connected #1", "-> " + echo, "closed    #1", "sent 4 B, received 4 B", "stopped   "} {
		if !strings.Contains(got, want) {
			t.Fatalf("log missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(errOut.String(), "warning:") {
		t.Fatalf("unexpected warning: %q", errOut.String())
	}
}

// TestPortForwardQuiet: -q keeps the startup lines and the summary, drops the
// per-connection ones.
func TestPortForwardQuiet(t *testing.T) {
	cli, echo := pfTunnelServer(t)
	port := pfFreePort(t)
	var out, errOut safeBuffer
	done := make(chan error, 1)
	go func() {
		done <- runPortForwardWithIO(func() (*client.Client, error) { return cli, nil },
			[]string{"--local", strconv.Itoa(port), "--remote", echo, "--timeout", "1", "-q"}, &out, &errOut)
	}()
	waitForOutput(t, &out, "listening", 2*time.Second)
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("x"))
	_, _ = io.ReadFull(c, make([]byte, 1))
	_ = c.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "accepted") || strings.Contains(got, "connected") || strings.Contains(got, "closed") {
		t.Fatalf("quiet printed per-connection lines:\n%s", got)
	}
	if !strings.Contains(got, "forward") || !strings.Contains(got, "stopped") {
		t.Fatalf("quiet lost the startup/summary lines:\n%s", got)
	}
}

// TestPortForwardDialFailureKeepsListening: a target the pod cannot reach is a
// warning for that one connection; the listener stays up.
func TestPortForwardDialFailureKeepsListening(t *testing.T) {
	cli, _ := pfTunnelServer(t)
	port := pfFreePort(t)
	// nothing listens here: the pod's dial is refused
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := dead.Addr().String()
	_ = dead.Close()

	var out, errOut safeBuffer
	done := make(chan error, 1)
	go func() {
		done <- runPortForwardWithIO(func() (*client.Client, error) { return cli, nil },
			[]string{"--local", strconv.Itoa(port), "--remote", deadAddr, "--timeout", "1"}, &out, &errOut)
	}()
	waitForOutput(t, &out, "listening", 2*time.Second)
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	// the local connection is closed once the dial is refused
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.ReadAll(c)
	_ = c.Close()
	if err := <-done; err != nil {
		t.Fatalf("run returned %v (a refused target must not end the command)", err)
	}
	if !strings.Contains(errOut.String(), "warning: pod could not dial "+deadAddr) {
		t.Fatalf("stderr = %q", errOut.String())
	}
	if strings.Contains(out.String(), "connected") {
		t.Fatalf("a failed dial must not log connected:\n%s", out.String())
	}
}

// TestPortForwardBlocksUntilStopped: the command is a foreground listener — it
// stays up until it is told to stop, then exits with a summary.
func TestPortForwardBlocksUntilStopped(t *testing.T) {
	cli, echo := pfTunnelServer(t)
	port := pfFreePort(t)
	var out, errOut safeBuffer
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- runPortForwardWithIO(func() (*client.Client, error) { return cli, nil },
			[]string{"--local", strconv.Itoa(port), "--remote", echo, "--timeout", "1"}, &out, &errOut)
	}()
	select {
	case err := <-done:
		t.Fatalf("returned after %s, want it to block until the timeout: %v", time.Since(start), err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Fatalf("stopped after %s, want about the 1s timeout", d)
	}
	if !strings.Contains(out.String(), "listening Ctrl-C to stop, stopping after 1s") {
		t.Fatalf("startup = %q", out.String())
	}
}

// TestPortForwardJSONEvents: --json writes one event per line and no human log.
func TestPortForwardJSONEvents(t *testing.T) {
	cli, echo := pfTunnelServer(t)
	port := pfFreePort(t)
	var out, errOut safeBuffer
	done := make(chan error, 1)
	go func() {
		done <- runPortForwardWithIO(func() (*client.Client, error) { return cli, nil },
			[]string{"--local", strconv.Itoa(port), "--remote", echo, "--timeout", "1", "--json"}, &out, &errOut)
	}()
	waitForOutput(t, &out, `"event":"listening"`, 2*time.Second)
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("hey"))
	_, _ = io.ReadFull(c, make([]byte, 3))
	_ = c.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var events []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("line is not JSON: %q (%v)", line, err)
		}
		name, _ := ev["event"].(string)
		events = append(events, name)
		switch name {
		case "listening":
			addrs, _ := ev["addrs"].([]any)
			if len(addrs) == 0 {
				t.Fatalf("listening event has no addrs: %q", line)
			}
		case "closed":
			if ev["sent_bytes"].(float64) != 3 || ev["received_bytes"].(float64) != 3 {
				t.Fatalf("closed event bytes = %q", line)
			}
		}
	}
	want := []string{"listening", "accepted", "connected", "closed", "stopped"}
	if strings.Join(events, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

// TestPortForwardColonPortListensWildcard: `:port` means every local address,
// and the user is warned that others can reach the pod port through it.
func TestPortForwardColonPortListensWildcard(t *testing.T) {
	cli, echo := pfTunnelServer(t)
	port := pfFreePort(t)
	var out, errOut safeBuffer
	done := make(chan error, 1)
	go func() {
		done <- runPortForwardWithIO(func() (*client.Client, error) { return cli, nil },
			[]string{"--local", ":" + strconv.Itoa(port), "--remote", echo, "--timeout", "1"}, &out, &errOut)
	}()
	waitForOutput(t, &out, "listening", 2*time.Second)
	if !strings.Contains(out.String(), fmt.Sprintf("-> pod %s", echo)) {
		t.Fatalf("startup = %q", out.String())
	}
	if !strings.Contains(errOut.String(), "listens on every interface") {
		t.Fatalf("no warning for a wildcard listen: %q", errOut.String())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
