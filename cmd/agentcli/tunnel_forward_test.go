package agentcli

import (
	"bytes"
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/ai-critic/server/tunnel"
)

func TestPeerAuthWriter_RewritesEachRequestHead(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "no authorization is added",
			in:   "GET /ping HTTP/1.1\r\nHost: x\r\n\r\n",
			want: "GET /ping HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer tok\r\n\r\n",
		},
		{
			name: "owner token is replaced",
			in:   "GET /ping HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer owner\r\n\r\n",
			want: "GET /ping HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer tok\r\n\r\n",
		},
		{
			name: "body containing a blank line is untouched",
			in:   "POST /x HTTP/1.1\r\nContent-Length: 6\r\n\r\nA\r\n\r\nB",
			want: "POST /x HTTP/1.1\r\nContent-Length: 6\r\nAuthorization: Bearer tok\r\n\r\nA\r\n\r\nB",
		},
		{
			name: "keep-alive second request rewritten too",
			in:   "GET /a HTTP/1.1\r\nAuthorization: Bearer owner\r\n\r\nGET /b HTTP/1.1\r\nContent-Length: 3\r\n\r\nabc",
			want: "GET /a HTTP/1.1\r\nAuthorization: Bearer tok\r\n\r\nGET /b HTTP/1.1\r\nContent-Length: 3\r\nAuthorization: Bearer tok\r\n\r\nabc",
		},
		{
			name: "an upgrade head is followed by opaque frames",
			in:   "GET /api/exec/ws HTTP/1.1\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n\x81\x02hiGET /not-a-head HTTP/1.1\r\n\r\n",
			want: "GET /api/exec/ws HTTP/1.1\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nAuthorization: Bearer tok\r\n\r\n\x81\x02hiGET /not-a-head HTTP/1.1\r\n\r\n",
		},
		{
			name: "chunked body passes and next head is rewritten",
			in: "POST /u HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n" +
				"5\r\nhello\r\n0\r\n\r\n" +
				"GET /next HTTP/1.1\r\n\r\n",
			want: "POST /u HTTP/1.1\r\nTransfer-Encoding: chunked\r\nAuthorization: Bearer tok\r\n\r\n" +
				"5\r\nhello\r\n0\r\n\r\n" +
				"GET /next HTTP/1.1\r\nAuthorization: Bearer tok\r\n\r\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			w := newPeerAuthWriter(nil, "tok")
			w.w = &out
			if _, err := w.Write([]byte(tc.in)); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := out.String(); got != tc.want {
				t.Fatalf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestPeerAuthWriter_ByteAtATime feeds the stream one byte per Write: header
// framing must survive arbitrary chunking of the tunnel's data frames.
func TestPeerAuthWriter_ByteAtATime(t *testing.T) {
	in := "POST /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer owner\r\nContent-Length: 4\r\n\r\ndon\r\ne" +
		"GET /y HTTP/1.1\r\n\r\n"
	want := "POST /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer tok\r\nContent-Length: 4\r\n\r\ndon\r\ne" +
		"GET /y HTTP/1.1\r\nAuthorization: Bearer tok\r\n\r\n"
	var out bytes.Buffer
	w := newPeerAuthWriter(nil, "tok")
	w.w = &out
	for i := 0; i < len(in); i++ {
		if _, err := w.Write([]byte{in[i]}); err != nil {
			t.Fatalf("write byte %d: %v", i, err)
		}
	}
	if out.String() != want {
		t.Fatalf("got  %q\nwant %q", out.String(), want)
	}
}

func TestNewPeerForward_DefaultsAndValidation(t *testing.T) {
	dir := t.TempDir()
	cred := filepath.Join(dir, "server-credentials")
	if err := os.WriteFile(cred, []byte("\n  secret-token \nsecond\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fwd, err := newPeerForward("", cred)
	if err != nil {
		t.Fatalf("newPeerForward: %v", err)
	}
	if fwd.target.String() != defaultTunnelForward {
		t.Fatalf("target = %q, want %q", fwd.target, defaultTunnelForward)
	}
	if fwd.token != "secret-token" {
		t.Fatalf("token = %q, want first non-empty line", fwd.token)
	}
	if fwd.Warn() != "" {
		t.Fatalf("warn = %q, want empty", fwd.Warn())
	}

	// An unreadable credential must not refuse to start: exec still works and
	// the first dial reports the reason.
	missing, err := newPeerForward("http://127.0.0.1:9/", filepath.Join(dir, "nope"))
	if err != nil {
		t.Fatalf("newPeerForward with missing credential: %v", err)
	}
	if missing.Warn() == "" {
		t.Fatal("want a warning for the missing credential")
	}
	if _, derr := missing.dial(context.Background()); derr == nil {
		t.Fatal("dial should fail without a credential")
	}

	if _, err := newPeerForward("ftp://example", cred); err == nil {
		t.Fatal("want an error for a non-http forward target")
	}

	// --forward local names this machine's own ai-critic server; a literal
	// address still works for another target.
	cases := []struct {
		raw     string
		want    string
		wantErr string
	}{
		{raw: "local", want: defaultTunnelForward},
		{raw: "  local ", want: defaultTunnelForward},
		{raw: "", want: defaultTunnelForward},
		{raw: "http://127.0.0.1:9000", want: "http://127.0.0.1:9000"},
		{raw: "Local", wantErr: "local"},
		{raw: "localhost", wantErr: "local"},
		{raw: "127.0.0.1:23712", wantErr: "local"},
	}
	for _, tc := range cases {
		fwd, err := newPeerForward(tc.raw, cred)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("--forward %q: err = %v, want an error naming %q", tc.raw, err, tc.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), `"local"`) {
				t.Errorf("--forward %q: error %q should suggest the local sentinel", tc.raw, err.Error())
			}
			continue
		}
		if err != nil {
			t.Errorf("--forward %q: %v", tc.raw, err)
			continue
		}
		if fwd.target.String() != tc.want {
			t.Errorf("--forward %q: target = %q, want %q", tc.raw, fwd.target, tc.want)
		}
	}
}

// TestParseTunnelRegisterFlags_Forward pins the flag surface the bootstrap
// scripts rely on: --forward takes the literal value local (or a URL), and is
// omitted for the default.
func TestParseTunnelRegisterFlags_Forward(t *testing.T) {
	const registerURL = "https://owner.example/api/tunnel/register?name=work.dev&token=abc"

	name, forward, tokenFile, rest, err := parseTunnelRegisterFlags([]string{
		"--name", "work.dev", "--forward", "local", registerURL,
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if name != "work.dev" || forward != "local" {
		t.Fatalf("name = %q forward = %q, want work.dev / local", name, forward)
	}
	if tokenFile != "" {
		t.Fatalf("tokenFile = %q, want empty (default path)", tokenFile)
	}
	if len(rest) != 1 || rest[0] != registerURL {
		t.Fatalf("rest = %v, want the register url", rest)
	}

	// The equals form carries the same value.
	_, forward, _, rest, err = parseTunnelRegisterFlags([]string{
		"--name", "work.dev", "--forward=local", registerURL,
	})
	if err != nil || forward != "local" || len(rest) != 1 {
		t.Fatalf("equals form: forward=%q rest=%v err=%v", forward, rest, err)
	}

	// Omitting --forward keeps the default target.
	_, forward, tokenFile, rest, err = parseTunnelRegisterFlags([]string{
		"--name", "work.dev", registerURL,
	})
	if err != nil || forward != "" || tokenFile != "" || len(rest) != 1 {
		t.Fatalf("default: forward=%q tokenFile=%q rest=%v err=%v", forward, tokenFile, rest, err)
	}

	// A bare --forward is not allowed: the value is required (local or a URL).
	if _, _, _, _, err := parseTunnelRegisterFlags([]string{"--name", "work.dev", "--forward"}); err == nil {
		t.Fatal("bare --forward should report that it needs a value")
	}

	// The help documents the sentinel and the default.
	for _, want := range []string{"--forward ADDR", `"local"`, "Default: local."} {
		if !strings.Contains(serviceSysTunnelRegisterHelp, want) {
			t.Errorf("register help missing %q", want)
		}
	}
}

// TestRunPeerDial_CopiesBothWays runs one dial against a real TCP listener: the
// request head arrives with the peer's own credential, and the reply bytes come
// back as data frames.
func TestRunPeerDial_CopiesBothWays(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	serverReq := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 0, 512)
		tmp := make([]byte, 256)
		for !bytes.Contains(buf, []byte("\r\n\r\n")) {
			n, rerr := conn.Read(tmp)
			buf = append(buf, tmp[:n]...)
			if rerr != nil {
				return
			}
		}
		serverReq <- string(buf)
		_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"))
	}()

	target, err := url.Parse("http://" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fwd := &peerForward{target: target, token: "peer-token"}

	frames := make(chan tunnel.Frame, 32)
	var wmu sync.Mutex
	send := func(f tunnel.Frame) error {
		wmu.Lock()
		defer wmu.Unlock()
		frames <- f
		return nil
	}
	streams := newPeerStreams()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runPeerDial(ctx, tunnel.Frame{Type: tunnel.FrameDial, ID: "s1"}, send, fwd, streams)

	// Wait for dial-ok, then write a request head.
	var ok bool
	for !ok {
		select {
		case f := <-frames:
			if f.Type == tunnel.FrameDialOK {
				ok = true
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no dial-ok")
		}
	}
	streams.deliver(tunnel.Frame{Type: tunnel.FrameData, ID: "s1", Payload: []byte("GET / HTTP/1.1\r\nAuthorization: Bearer owner\r\n\r\n")})

	var reply bytes.Buffer
	deadline := time.After(3 * time.Second)
	for !strings.Contains(reply.String(), "ok") {
		select {
		case f := <-frames:
			if f.ID == "s1" && f.Type == tunnel.FrameData {
				reply.Write(f.Payload)
			}
		case <-deadline:
			t.Fatalf("reply not received, got %q", reply.String())
		}
	}

	select {
	case got := <-serverReq:
		if !strings.Contains(got, "Authorization: Bearer peer-token") {
			t.Fatalf("forwarded request missing peer credential: %q", got)
		}
		if strings.Contains(got, "owner") {
			t.Fatalf("forwarded request leaked the owner token: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("target server saw no request")
	}

	streams.deliver(tunnel.Frame{Type: tunnel.FrameReset, ID: "s1"})
}
