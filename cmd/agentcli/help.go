package agentcli

import "fmt"

func topLevelHelp(p Profile) string {
	if p.Name == "local-agent" {
		return fmt.Sprintf(`Usage: local-agent [--server URL] [--port PORT] [--token TOKEN] <command> [args...]

CLI for the local ai-critic server API. Configure a default server with 'config';
then most commands use saved credentials.

Global options:
  --server URL    Server base URL (default: saved domain or http://localhost:%d)
  --port PORT     Shorthand for --server http://localhost:PORT (mutually exclusive with --server)
%d           Built-in default port when no --server, --port, or saved config
  --token TOKEN   Bearer token (default: saved token for --server)
  --tunnel NAME   Route the command through a peer registered on the server's Tunnel Service
                  (or on an alias's recorded tunnel; the two must name the same peer)
  --no-tunnel     Ignore an alias's recorded tunnel and talk to its server directly
  -h, --help      Show this help

Getting started:
  local-agent config --web    # pick default server + token
  local-agent ping            # check reachability
  local-agent auth status     # verify token

Commands:
  Connectivity
    ping                 Check server reachability
    auth                 Authentication checks

  Files
    upload               Upload a local file to the server
    download             Download a remote file
    edit                 Edit a remote file with a local editor
    paste-bin            Read/write the Quick Transfer scratch pad

  Remote shell
    exec                 Run a command on the server
    bash                 Interactive remote shell
    terminal             Persistent terminal sessions

  Git & projects
    git                  Server-side git operations
    gitp2p               Compare a local checkout with the server's (no credentials)
    project              Project metadata and git identity
    settings             Server settings (git users, etc.)
    bookmarks            Bookmarks tree (list/add/open)
    usage                Menu-bar usage items (list/add/update/remove/default/show)

  Machine
    machine              Backup/restore server HOME dot-files and dot-dirs
    qemu                 Local QEMU guest + optional in-guest cloudflared
    cloudflared          Switch origin backend: native, qemu, or cloudflare-proxy
    cloudflare-proxy     Reverse-proxy so work.dev can publish hostnames without cloudflared
    go                   GOPROXY on the remote; local-agent hosts the fast-fail relay

  Operations
    service              Managed services (start/stop/logs/upgrade)
    hostmon              Host CPU and disk I/O sampler (off until enabled)
    cron                 Scheduled cron tasks (interval or UTC cron)
    server               Server lifecycle (build-next, upgrade, restart, status)
    install              Cross-build a local Go CLI and install it on the remote
    tools                Common tools on the server: list them, install missing ones
    pod                  Desired state of the server: spec, state, apply
    proxy                Configured HTTP proxies
    port                 List remote ports and open ad-hoc public visits
    request              Call arbitrary API paths

  Integrations
    agent                Custom agents and sessions
    agent-run            Remote agent-run (sessions/attach/status/resume/send/run/…)
    grok                 Start/resume remote Grok in this terminal tab
    openclaw             Mock OpenClaw gateway + Slack config
    ws-proxy             Mobile WebSocket proxy (Xray + tunnel)
    event-bus            Subscribe to server event notification bus

  Local & tooling
    local                Local-machine utilities
    native-terminals     Native terminal-emulator windows/tabs (aliases: native-terminal, native-terms, native-term)
    skill                Install local-agent skill docs
    config               Manage saved server domains (local web UI)

Run 'local-agent <command> --help' for subcommands and options.
Run 'local-agent <command> <subcommand> --help' for nested topics.`, p.DefaultPort, p.DefaultPort)
	}
	return `Usage: remote-agent [--server URL] [--token TOKEN] <command> [args...]

CLI for the ai-critic server API. Configure a default server with 'config';
then most commands use saved credentials.

Global options:
  --server URL    Server base URL (default: saved domain from 'config')
  --alias NAME    Target a saved alias's server (see 'remote-agent alias'); an
                  alias may also record a tunnel. It is
                  also a 'config set' target, so 'xdev-agent config set --token-stdin' works
  --token TOKEN   Bearer token (default: saved token for --server)
  --tunnel NAME   Route the command through a peer registered on the server's Tunnel Service
                  (or on an alias's recorded tunnel; the two must name the same peer)
  --no-tunnel     Ignore an alias's recorded tunnel and talk to its server directly
  -h, --help      Show this help

Getting started:
  remote-agent config --web    # pick default server + token
  remote-agent ping            # check reachability
  remote-agent auth status     # verify token

Commands:
  Connectivity
    ping                 Check server reachability
    auth                 Authentication checks

  Files
    upload               Upload a local file to the server
    download             Download a remote file
    edit                 Edit a remote file with a local editor
    paste-bin            Read/write the Quick Transfer scratch pad

  Remote shell
    exec                 Run a command on the server
    bash                 Interactive remote shell
    terminal             Persistent terminal sessions

  Git & projects
    git                  Server-side git operations
    gitp2p               Compare a local checkout with the server's (no credentials)
    project              Project metadata and git identity
    settings             Server settings (git users, etc.)
    bookmarks            Bookmarks tree (list/add/open)
    usage                Menu-bar usage items (list/add/update/remove/default/show)

  Machine
    machine              Backup/restore server HOME dot-files and dot-dirs
    qemu                 Server-host QEMU guest + optional in-guest cloudflared
    cloudflared          Switch origin backend: native, qemu, or cloudflare-proxy
    cloudflare-proxy     Client for an ext.dev cloudflare-proxy (add/list/delete)
    go                   GOPROXY on the remote; local-agent hosts the fast-fail relay

  Operations
    service              Managed services (start/stop/logs/upgrade)
    hostmon              Host CPU and disk I/O sampler (off until enabled)
    cron                 Scheduled cron tasks (interval or UTC cron)
    server               Server lifecycle (build-next, upgrade, restart, status)
    install              Cross-build a local Go CLI and install it on the remote
    tools                Common tools on the server: list them, install missing ones
    pod                  Desired state of the server: spec, state, apply
    proxy                Configured HTTP proxies
    port                 List remote ports and open ad-hoc public visits
    request              Call arbitrary API paths

  Integrations
    agent                Custom agents and sessions
    agent-run            Remote agent-run (sessions/attach/status/resume/send/run/…)
    grok                 Start/resume remote Grok in this terminal tab
    openclaw             Mock OpenClaw gateway + Slack config
    ws-proxy             Mobile WebSocket proxy (Xray + tunnel)
    event-bus            Subscribe to server event notification bus

  Local & tooling
    alias                Named wrapper commands for other servers (list/add/update/delete/install/which)
    local                Local-machine utilities
    skill                Show/install remote-agent skill (--show / --install / --list)
    config               Manage saved server domains and tokens (config set, local web UI)
    sync                 Unison pair store (local↔remote sync profiles)
    ssh                  SSH tunnel relay (serve + client)

Run 'remote-agent <command> --help' for subcommands and options.
Run 'remote-agent <command> <subcommand> --help' for nested topics.`
}
