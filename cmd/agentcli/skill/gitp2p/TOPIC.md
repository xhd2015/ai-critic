---
name: remote-agent/gitp2p
description: >-
  Mirror this machine's checkout to the remote host with gitp2p and run lint /
  build / test there as the right user: status / sync / mirror, backups, nested
  checkouts, where the remote copy lives. Commands read __CLI__ gitp2p.
---

# gitp2p — mirror a checkout and work on the remote host

This machine is the source of truth: edit here, `mirror` the checkout to the
remote, and run lint / build / test there as the right user. `gitp2p` is the
write path for a checkout — no key, no open port, nothing dials back here;
**never edit on the remote**. For a file or directory outside a checkout use
`upload` / `download` (below).

```bash
__CLI__ gitp2p status --user modern-go
__CLI__ gitp2p mirror --user modern-go --dry-run
__CLI__ gitp2p mirror --user modern-go
__CLI__ gitp2p --local ~/src/ai --remote ~/Projects/ai status
```

## Actions

| Action | Effect | Exit |
|--------|--------|------|
| `status` | compare history and working tree; writes nothing | 0 identical, 2 different |
| `sync` | make the remote checkout match this one; refuses to discard remote-only work | 0 synced, 2 conflict |
| `mirror` | make it identical, always; remote-only work is backed up first | 0 mirrored, 2 conflict |

Every run prints `target <path> (derived|explicit)`, `tunnel <name>` when it
goes through a peer, `as <user>`, then `history` = commit ancestry, `files` =
working-tree layer (dirty == dirty), `ignored` = which ignore rules applied.
An error is exit 1.

- git-ignored files never travel (this machine's ignore rules decide); symlinks
  travel as symlinks with a relative target.
- `sync` refuses when the remote holds work only it had, or a working tree that
  is not what the previous sync left (`refs/gitp2p/last-sync`).
  `--force-match-local` overrides that refusal; the remote keeps a recovery
  point first: a `gitp2p-backup-<ts>` branch plus a worktree in its temp
  directory holding the exact pre-sync content, with inspect/diff/restore shown.

## Files outside the checkout (`upload` / `download`)

```bash
__CLI__ upload ./artifact.bin ~/work/artifact.bin
__CLI__ upload ./srcdir /tmp/apps            # dir: tar.xz → merge; --no-override refuses overwrite
__CLI__ download ~/logs/app.log ./app.log
__CLI__ download ~/dir ./dir                 # directory mirror
```

Both take `--dry-run`; upload also takes `--no-compress` and `--chunk-size SIZE`.
They ride the same alias tunnel (no extra `--tunnel`) and run as the server's
account (root on a pod — there is no `--user`). Full options:
`__CLI__ upload --help`, `__CLI__ download --help`.

## Where the remote copy lives

The remote path is this checkout's own path with `$HOME` folded to `~`
(`$HOME/Projects/x` -> `~/Projects/x`), under `--user`'s home. `--remote PATH`
overrides it for one run; two checkouts never share a remote directory.

- The **first** run into a missing or empty path creates it as a worktree of the
  repository cached under the remote's repos dir (`/work/repos/<name>`, matched
  by `remote.origin.url`); this machine's uncommitted changes are copied in. A
  big first fill uploads the whole history and prints `upload … %` as it goes
  (minutes, not a hang); later runs are incremental.
- Nested checkouts mirror nested (up to four levels down, four at a time;
  `--no-children` keeps `status`/`sync` to this checkout). A remote checkout
  belongs to the checkout that created it — another one is refused (exit 2),
  and no flag overrides that.

## Flags

| Flag | Effect |
|------|--------|
| `--user NAME` | run as that remote account (default: the server's user, usually root, which has no toolchain; `~` is its home) |
| `--local DIR` | this machine's checkout (default: its git toplevel) |
| `--remote PATH` | remote checkout for this run only |
| `--dry-run` | (sync) print the plan, change nothing |
| `--no-children` | (status/sync) do not touch nested checkouts |
| `--exclude PAT` | skip a path prefix (repeatable); defaults `.build/` `artifacts/` `node_modules/` `dist/` |
| `--parallel N` | (sync) nested checkouts at once (default 4) |
| `--force-match-local` | (sync) overwrite even when that discards remote-only work |
| `--max-mb N` | (sync) refuse payloads above N MiB (default 64) |
| `--json` | machine-readable output (no ANSI) |

## Transport

`__CLI__` above is the CLI you invoke: `remote-agent` by default, an alias
wrapper (`devpod-agent`) when one is used, or an embedder prefix. Every form
reaches the same `/api/gitp2p` with the same flags and exit codes.

- An alias may record a Tunnel Service peer; then **every command that talks to
  the server** runs on that peer (`exec` including interactive PTY, `gitp2p`,
  `upload`, `download`, `qemu`, `event-bus`, …). The peer is looked up on the
  alias's server (`http://localhost:23712` unless the alias names another).
- `remote-agent --tunnel NAME gitp2p …` (or gitp2p's own `--tunnel` after the
  action) names the peer explicitly and must match the alias record.
  `--no-tunnel` ignores the alias record and talks to its server directly;
  both flags together are an error.
- Pure-local commands (`config`, `alias`, `local`, `skill`, `sync`,
  `cloudflare-proxy`) reject `--tunnel`. `service --sys tunnel
  sign|status|revoke` target the owner unless `--tunnel` is explicit.
- A peer registered as root serves any `--user` (`~` is that user's home and
  the files it writes are theirs); an ordinary-account peer serves only that
  account. `--user` is accepted on `exec`, `install`, `gitp2p`; upload/download
  use the server's account.
- The tunnel carries HTTP, SSE and WebSocket bytes: interactive `exec`,
  `--dir`, `--with-tmp-credential`, uploads and downloads all work over it.
