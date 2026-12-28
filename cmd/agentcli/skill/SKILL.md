---
name: remote-agent
description: >-
  Operate ai-critic via remote-agent CLI (config, exec, upload, service, cron,
  git, server, request). Sealed SMC+SSH: remote-agent-manager devbox. Triggers: remote-agent,
  remote service, remote upload/exec, remote-agent exec, run on remote-agent.
  Slash: /remote-agent.
  Multi-topic: remote-agent skill --show <topic>.
---

# remote-agent (CLI hub)

Control a configured ai-critic server over HTTP. **Sealed SMC + SSH** → skill
**remote-agent-manager devbox** + `$AI/projects/remote-agent-manager/SETUP.md` §8 (link; do not restate pack flags).

This skill is an **index**. Load a topic:

```bash
remote-agent skill --show
remote-agent skill --show upload
remote-agent skill --show service
remote-agent skill service --show
remote-agent skill --list
```

## When to use

- `remote-agent` exec / upload / download / service / cron / git / server / request
- Long-lived remote processes; scheduled **remote** shell; Mac→remote files (`upload`) and remote→local files (`download`)
- Another server than the default → its alias wrapper (`xdev-agent exec …`)
- Edit here, run lint / build / test on the remote → topic **`gitp2p`** (mirror the checkout first)
- Go module cache via GOPROXY (`go` topic), not a mounted network FS
- Expose a running port at a domain the user names → `port mapping` (`port` topic)
- Reach a server port from this machine without exposing it → `port forward` (`port` topic)
- First ai-critic on a **new** Linux host (no `/ping` yet) → `initialize-new-server`

## When not to use

- Pack / validate sealed bins → **remote-agent-manager devbox**
- Create/register devbox SSH keys → **create-devbox-ssh**
- CodeLens watchdog ops → `$AI/knowledges/codelens/server/watchdog/TOPIC.md`
- A throwaway URL, no name wanted → `port visit`, not `port mapping`
- Host already serves `/ping` → topic **`server`** (upgrade), not `initialize-new-server`

## Hard rules

| Rule | Detail |
|------|--------|
| Host of work | `exec` / `service` / `cron` run **on the remote**, not the Mac |
| Alias binary | User named an alias wrapper (`<name>-agent`) → run **that** binary for every operation; never rewrite it to `remote-agent --alias <name>` |
| Pack credentials | Pack Mac SMC/SSH on the **Mac**; ship with `upload` |
| Cron ≠ upload | `cron` cannot pack Mac tokens or run Mac `upload` |
| Transport | Prefer `remote-agent` over ad-hoc scp for this server |
| Secrets | No tokens/keys/app secrets in skill text, cron logs, or dumps |

## Topics

| Topic | Covers |
|-------|--------|
| `config` | Default domain / `config --web` / `config set` tokens |
| `alias` | Named wrappers (`xdev-agent`) for other servers + `--alias` targeting |
| `exec` | Verbatim remote shell |
| `upload` | Files: gzip + resume · dirs: tar.xz pack→merge, `--no-override` |
| `download` | Remote→local files and directory mirrors (`--dry-run`) |
| `edit` | Remote file → local editor → md5-guarded write-back; conflicts keep the staged copy |
| `service` | Lifecycle + **`service upgrade`** |
| `install` | Cross-build a local Go CLI onto the remote PATH |
| `cron` | Remote schedules |
| `seal` | `remote-agent-manager devbox refresh` + `/root/.smc` sync |
| `git` | Remote clone/fetch/pull/push |
| `gitp2p` | Mirror this machine's checkout to the remote host (status / sync / mirror) and run build / test there |
| `server` | `build-next` / `restart` streams |
| `request` | Arbitrary API paths |
| `proxy` | List configured HTTP proxies |
| `port` | Publish a port: persistent `mapping add/list/update/delete`, short-lived `visit` |
| `cloudflared` | Switch origin backend: native, qemu, or proxy |
| `cloudflare-proxy` | Origin via edge `local-agent cloudflare-proxy` (no origin cloudflared) |
| `grok` | Start/resume remote Grok in this terminal tab |
| `deploy-service` | Recipe: install → upload → service add w/ domain → verify |
| `initialize-new-server` | SSH bootstrap of ai-critic on a new Linux host (no HTTP yet) |
| `go` | GOPROXY on remote + local fast-fail relay |

## Command map

| Need | Use |
|------|-----|
| Default server | → topic **`config`** |
| Another server (alias) | → topic **`alias`** (`<name>-agent`; `--alias NAME`) |
| One-shot shell | → **`exec`** |
| Mac→remote files | → **`upload`** |
| Remote→local files | → **`download`** |
| Edit one remote file locally | → **`edit`** |
| Long-lived / replace binary | → **`service`** |
| Cross-build a CLI onto remote PATH | → **`install`** |
| Scheduled remote shell | → **`cron`** |
| Token refresh | → **`seal`** |
| Remote git | → **`git`** |
| Mirror this checkout and run the tests on the remote | → **`gitp2p`** |
| Build-next / restart | → **`server`** |
| Raw HTTP API | → **`request`** |
| Publish a port at a stable hostname | → topic **`port`** |
| Remote Grok TUI (this tab) | → **`grok`** |
| Stand up a web service + public domain | → **`deploy-service`** |
| New Linux host, no ai-critic yet | → **`initialize-new-server`** (SSH) |
| GOPROXY / module cache offload | → **`go`** |
| Switch origin cloudflared backend (native / qemu / proxy) | → **`cloudflared`** |
| Origin behind CF proxy (no origin cloudflared) | → **`cloudflare-proxy`** |

## Related

| Path | Role |
|------|------|
| **remote-agent-manager devbox** | Pack / refresh / run sealed SMC+SSH |
| `$AI/knowledges/codelens/server/watchdog/TOPIC.md` | CodeLens watchdog (consumer of `service upgrade`) |
| `$AI/knowledges/ai-critic/event-bus-open-tty/TOPIC.md` | Remote detach → Mac `event-bus listen --open-tty` |
| `$AI/knowledges/ai-critic/remote-go-cache-fs/TOPIC.md` | Why GOPROXY instead of SSHFS/NFS/SMB for module cache |
| `$AI/knowledges/ai-critic/cloudflare-proxy/TOPIC.md` | Private fleet hosts for this proxy |
