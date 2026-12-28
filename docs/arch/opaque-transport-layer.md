# The opaque transport layer

Status: **done for every server command** — the wire (stage 1), `exec`
(non-interactive and PTY) and `gitp2p` (stage 2), every remaining command that
goes through `resolve()` plus `event-bus listen` (stage 3), and a guard test
that no command builds its own HTTP/WebSocket client. Only the exec-era wire
cleanup remains open (§9).

## 1. The rule

A Tunnel Service peer is a **machine**, and the tunnel is **a wire to it**.

The alias already names a server; an alias that records a tunnel means "the same
server, reached on that peer". Nothing above the wire may ask whether a tunnel is
in use: a command sends the server API requests it always sends, and the client's
transport decides whether those bytes go over TCP or through the tunnel. A new
command added next year gets the tunnel because it is an HTTP (or SSE, or
WebSocket) client of the server — not because someone remembered to add a
`case` for it.

Everything below follows from that one rule; where a rule and a shortcut
disagree, the rule wins.

## 2. Where the tunnel stood before the transport layer

`server/tunnel` carries one thing: `exec`. The peer WebSocket has six frame
types (`hello`, `exec`, `stdout`, `stderr`, `exit`, `error`), `stdin` is a single
blob sent with the request, and the peer runs the argv with
`serverexec.Run(Argv, Stdin)` (`cmd/agentcli/service_sys_tunnel.go`,
`runPeerExec`). There is no PTY, no account, no working directory, no file, no
HTTP.

On the CLI side that makes the tunnel a property of two commands:

- `--tunnel` was accepted for `exec` and `gitp2p` only; the error and the alias
  help said so ("route 'exec' and 'gitp2p' through").
- `resolveTunnelChoice` runs only for those two commands. Every other command
  keeps talking to the alias's **Server** and never learns a tunnel was
  recorded: `cmd/agentcli/run.go` says so in a comment ("the rest keep talking
  to their server directly").
- Interactive `exec` cannot cross at all: a PTY has no frame, so an explicit
  `--tunnel` is refused and an alias-recorded tunnel falls back to a direct
  session on the alias's server with a note on stderr
  (`applyInteractiveTunnel`, `cmd/agentcli/exec.go`).

The failure mode that motivated this layer: `devpod-agent exec id` typed into a
terminal (a PTY) on a host whose `devpod` alias names tunnel `work.dev` printed
the **host's** identity and a note, while the same command with a piped stdin
landed in the pod. The command did the right thing by its own lights; the
architecture is what made "the right thing" invisible.

Since stage 2 that split is gone for `exec` and `gitp2p`: both resolve their
tunnel in `cmd/agentcli/run.go` and hand it to `client.UseTunnel`, so
`--tunnel`, the alias record and interactivity need no special case. Stage 3a
applied the same resolution to every command that goes through `resolve()`
(`download`, `upload`, `qemu`, `ping`, `bash`, …), and stage 3b wired the one
remaining own-dialer command (`event-bus listen`) through the client's
`WSURL` / `WSDialer`. A guard test now fails when a command file introduces its
own HTTP or WebSocket client.

## 3. The target model

```
command                                            (no tunnel knowledge)
  └─ server API: HTTP, SSE, WebSocket              (no tunnel knowledge)
      └─ client.Client                             THE SEAM: DialContext
          ├─ direct TCP  → alias.Server
          └─ tunnel dial → owner /api/tunnel/dial  (WebSocket)
                            └─ frames → peer → peer's local server
```

- **One seam.** `client.Client` gains one thing: a way to dial. With a tunnel
  recorded on the alias it dials the tunnel instead of TCP; every request,
  including the WebSocket upgrades used by `/api/exec/ws`, `/api/terminal` and
  the upload socket, then rides the same byte stream. The code listed in §6 is
  the complete set of places that build a dialer; they all go through one
  helper, so a future command cannot miss it.
- **Two addresses under a tunnel.** The *dial* endpoint is the tunnel owner
  (`alias.Server`, possibly `https`), and the *request* target is the peer
  machine. A tunneled request is path-only: the peer's registered forward target
  decides where it lands, and the request URL's scheme is `http` because the
  stream already lands on the peer's local server. The transport keeps the two
  apart; commands keep using `c.NewRequest(method, path, body)` as they do now.
- **The tunnel is not a feature.** No frame names a command; no frame carries an
  argv for this layer. A peer is a machine that can be dialled.

## 4. The wire

### 4.1 Frames (`server/tunnel/protocol.go`)

Added beside the exec frames (which stay for stage 2's migration window):

| frame | direction | fields | meaning |
|---|---|---|---|
| `dial` | owner → peer | `ID` | open a stream to the peer's registered forward target |
| `dial-ok` | peer → owner | `ID` | connected |
| `dial-err` | peer → owner | `ID`, `Message` | could not connect (no credential, target refused) |
| `data` | both | `ID`, `Payload` | raw bytes, at most 64 KiB per frame |
| `eof` | both | `ID` | half-close: I will write no more |
| `reset` | both | `ID` | abort the stream (cancel, timeout, peer gone) |

`Payload` is `[]byte` (base64 in JSON, the same encoding `Stdin` already uses).
`hello` gains `Caps []string`; this build advertises `["dial"]`. `PeerStatus`
gains `Caps` so `service --sys tunnel status` shows whether a peer can be
dialled. A peer without `dial` gets `ErrPeerNoDial` — an old peer, not a
protocol error to paper over.

Backpressure is per stream: `data` frames are written by one goroutine per
stream and the reader consumes from a buffered channel, so a slow local server
stops being read rather than buffering without bound.

### 4.2 The owner side

- `Manager.Dial(ctx, tunnelName) (net.Conn, error)` sends `dial`, waits for
  `dial-ok`/`dial-err`, and returns a `net.Conn` over the frames. It refuses
  when the service is stopped (`ErrDisabled`), the peer is not connected
  (`ErrPeerNotConnected`) or the peer lacks the capability (`ErrPeerNoDial`).
  A peer connection dropping fails every stream it held with an error, not EOF:
  the caller must not mistake a broken tunnel for a finished response.
- `GET /api/tunnel/dial?tunnel=<name>` upgrades to a WebSocket and pumps binary
  messages to and from that `net.Conn` (the same upgrader and middlewares the
  register endpoint uses). It is **behind the normal auth middleware** — the
  caller is a CLI holding a token for this server — and takes no target
  parameter: the peer's registration decides what it connects to.

### 4.3 The peer side

`service --sys tunnel register --name NAME <url>` gains:

- `--forward ADDR` (default `local`, i.e. `http://127.0.0.1:23712`): the
  peer-local address a `dial` stream connects to — the literal value `local`
  names this machine's own ai-critic server, so a bootstrap script carries no
  literal address, or an explicit `http://host:port` names another one. Fixed
  for the life of the registration; a client cannot ask for another host or
  port.
- `--forward-token-file PATH` (default `$AI_CRITIC_HOME/server-credentials`,
  which is where the pod's server writes its token): the credential the peer
  attaches to the requests it forwards.

On `dial` the peer dials the forward target and replies `dial-ok`; on failure it
replies `dial-err` with the reason. It then copies bytes. Its one HTTP-aware
step is in the client→server direction: for each request head it replaces (or
adds) `Authorization: Bearer <forward token>`. A head that asks for an upgrade
ends the HTTP framing on that stream — the bytes after it belong to the
upgraded protocol and pass untouched, so a WebSocket works. Bodies, SSE frames
and everything else pass untouched too.

## 5. Credentials and trust

There are three hops and each has exactly one credential:

| hop | authenticates with |
|---|---|
| CLI → owner `/api/tunnel/dial` | the alias's token for the owner (as today) |
| owner → peer WebSocket | the signed, name-bound register URL + client fingerprint (as today) |
| peer → peer-local server | the peer's own server token, read from its own disk |

The peer's token therefore never leaves the peer, and the CLI never holds it;
the alias store (`{name, binary, server, tunnel, token}`) does not change. The
credential a client sends on a tunneled request is the owner's and is replaced
at the peer, so a misdirected token cannot authenticate anything it should not.

The dial endpoint is not a general forwarder: the target is the one recorded at
registration and the endpoint sits behind the same auth middleware as every
other `/api/` route.

## 6. What is automatic, and what is not

Automatic because it is HTTP, SSE or a WebSocket over the same server:
`exec` (non-interactive and PTY via `/api/exec/ws`), `gitp2p` (facts, claim,
init, sync, a fetch's objects), `bash` and `terminal` (`/api/terminal`), the
chunked upload socket, streaming responses, plain request/response for every
command that exists or will exist.

The exceptions are named, and each is a seam rather than a per-feature tunnel
branch:

1. **Dialers built outside `client.Client`.** Two were, and both are closed:
   `ptywrap/client` (used by `bash`, `terminal` and interactive `exec`) now
   takes a `DialContext`, which `ptyClientFrom` sets from the client; and a
   `git fetch` subprocess speaks HTTP itself, so a tunnelled fetch is handed a
   loopback reverse proxy that forwards each request through the client's
   transport (`startGitHTTPProxy`). `client`'s own WebSocket dial sites
   (`upload_ws.go`, `agent_run.go`, `sshtunnel.go`, `tcpforward.go`) build
   their URL with `wsEndpointURL` and dial with `WSDialer`. The CLI's event-bus listener takes
   its URL and dialer from the client as well (`WSURL`, `WSDialer`). A guard
   test (`TestNoCommandBuildsItsOwnHTTPClient`, `cmd/agentcli/guard_test.go`)
   fails when a command file introduces its own HTTP or WebSocket client; its
   allowlist holds only local, non-server channels (`reachability.go`,
   `wsproxy_doctor.go`, `service_sys_tunnel.go`, `tunnel_forward.go`,
   `gitp2p_peer.go`).
2. **URLs printed for a browser.** A link a command prints is built from the
   alias's server, so it points at the owner, not the peer. Under a tunnel
   `agent` prints the peer's proxy path with a warning (`agentProxyLine`)
   instead of a misleading owner URL. A browser-reachable URL for a peer
   resource still needs its own design; this layer is not a reverse proxy for
   browsers.
3. **Non-HTTP channels** (a raw TCP forward into the peer's services, an SSH
   session) are not HTTP and do not get this for free — but they need no new
   concept either: they ask the same `Dial` seam for a `net.Conn` and the peer's
   registration decides what it may reach.

## 7. Compatibility and rollout

- `caps` in `hello` makes the rollout safe in both directions: an old peer is
  visible in `service --sys tunnel status`, and `Dial` says `ErrPeerNoDial`
  instead of hanging on a frame the peer ignores. An old owner never sends
  `dial`, and an old peer ignores frames it does not know (`readLoop` already
  ignores unknown types).
- Stage 2 (done) switched `exec` (including interactive) and `gitp2p` to the
  transport, removed their tunnel branches from the command layer, and updated
  the ph test / ph uat bootstrap scripts (peer binary tag and `--forward`) so
  the pods run a peer that advertises `caps: ["dial"]`.
- The exec-era wire is kept for one release so an old CLI keeps working against
  a new peer: the peer still serves `exec` frames and `__gitp2p-peer`, and the
  owner still serves `POST /api/tunnel/exec`. A new CLI against an old peer
  fails with `peer does not support the transport layer` — it never falls back
  to the host. Stage 3 deletes the exec-era handlers and `client.TunnelExec*`.
- Stage 3a (done) resolves the tunnel choice for every command that talks to
  the server (`commandTunnelMode` in `cmd/agentcli/run.go`), accepts `--tunnel`
  for them, and adds `--no-tunnel` to opt out of the alias's recorded tunnel.
  Pure-local commands still reject `--tunnel`; the Tunnel Service admin
  commands (`service --sys tunnel sign|status|revoke`) target the owner unless
  `--tunnel` is explicit.
- Stage 3b (done) replaced the event-bus listener's own dialer with the
  client's `WSURL` / `WSDialer`, made `agent` print the peer path with a warning
  instead of the owner URL under a tunnel, and added the guard test that no
  command constructs its own HTTP or WebSocket client.

## 8. Rejected alternatives

- **Per-area tunnel endpoints (the `gitp2p` shape, one interface per area).**
  It transports a protocol per feature, so each new feature needs peer helper
  ops, a client endpoint interface and two transports — work that grows with
  the number of features. `gitp2p` needed it because it predates a server on
  the peer; it should be the exception, not the pattern.
- **Adding a PTY frame to `exec`.** Fixes one symptom: interactive `exec` would
  cross, while `bash`, `terminal`, uploads and every new command still would not,
  and PTY semantics would become part of the tunnel protocol.
- **An HTTP-aware reverse proxy in the tunnel.** Peels requests into frames,
  has to understand upgrades, and still cannot carry a non-HTTP channel. The
  opaque stream keeps the tunnel out of that business; the only HTTP knowledge
  is the peer's single `Authorization` replacement.

## 9. Open items

- The exec-era frames, `/api/tunnel/exec` and `client.TunnelExec*` (kept for
  one release for an old CLI; delete in the next cleanup).
- Connection reuse: `http.Transport` pools connections, and each pooled
  connection is one tunnel stream. Under a tunnel the pool is per client
  instance, which is unchanged from today's direct behaviour; idle streams are
  closed by the owner's `IdleTimeout` as ordinary connections are.
- A browser-reachable URL for a peer resource (see §6.2) if a future command
  needs one.
