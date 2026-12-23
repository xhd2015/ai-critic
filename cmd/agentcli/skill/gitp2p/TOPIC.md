---
name: remote-agent/gitp2p
description: >-
  Mirror this machine's checkout to the remote host with gitp2p and run lint /
  build / test there as the right user: status / sync / mirror, backups, nested
  checkouts, where the remote copy lives. Commands read __CLI__ gitp2p.
---

# gitp2p — mirror a checkout and work on the remote host

This machine is the source of truth: edit here, then `mirror` the checkout to
the remote and run lint / build / test there as the right user. `gitp2p` is the
only write path into the remote: no key, no open port, nothing dials back to
this machine. **Never edit on the remote** — the mirrored copy always matches
this one.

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

Every run prints where it goes and as whom — `target <path> (derived|explicit)`,
`tunnel <name>` when it goes through a peer, `as <user>` — then `history` =
commit ancestry, `files` = working-tree layer (dirty == dirty), `ignored` =
which ignore rules applied. An error is exit 1.

- git-ignored files never travel: this machine's ignore rules decide. Symlinks
  travel as symlinks with a relative target.
- `sync` refuses when the remote holds work only it had, or a working tree that
  is not what the previous sync left (`refs/gitp2p/last-sync`).
  `--force-match-local` overrides that refusal; the remote then keeps a recovery
  point first: a `gitp2p-backup-<ts>` branch plus a worktree in its temp
  directory holding the exact pre-sync content, and the run prints how to
  inspect, diff and restore it.

## Where the remote copy lives

The remote path is this checkout's own path with `$HOME` folded to `~`
(`$HOME/Projects/x` -> `~/Projects/x`), under `--user`'s home. `--remote PATH`
overrides it for one run. Two checkouts never share a remote directory.

- The **first** run into a missing or empty path creates it as a worktree of the
  repository cached under the remote's repos dir (`/work/repos/<name>`, matched
  by `remote.origin.url`); this machine's uncommitted changes are copied in. A
  big first fill uploads the whole history and prints `upload … %` as it goes
  (minutes, not a hang); later runs are incremental.
- Nested checkouts mirror nested: a workspace checkout holds its children, and
  both actions cover them too, up to four levels down, four at a time
  (`--no-children` keeps it to this checkout: status/sync only). A remote
  checkout belongs to the checkout that created it — another one is refused
  (exit 2), and no flag overrides that.

## Flags

| Flag | Effect |
|------|--------|
| `--user NAME` | run as that remote account (default: the server's user, usually root, which has no toolchain; `~` is that user's home) |
| `--local DIR` | this machine's checkout (default: the git toplevel of the working directory) |
| `--remote PATH` | remote checkout for this run only |
| `--dry-run` | (sync) print the plan, change nothing |
| `--no-children` | (status/sync) do not touch nested checkouts |
| `--exclude PAT` | skip a path prefix (repeatable); defaults `.build/` `artifacts/` `node_modules/` `dist/` |
| `--parallel N` | (sync) nested checkouts at once (default 4) |
| `--force-match-local` | (sync) overwrite the remote even when that discards remote-only work |
| `--max-mb N` | (sync) refuse payloads above N MiB (default 64) |
| `--json` | machine-readable output (no ANSI) |

## Prefix and transport

`__CLI__` above is the CLI you invoke, and every form reaches the same
`/api/gitp2p` with the same flags and exit codes:

- `remote-agent gitp2p …` — the default server;
- `<alias>-agent gitp2p …` — e.g. `devpod-agent gitp2p mirror --user modern-go`;
  an alias may record a Tunnel Service peer, and gitp2p then runs on that peer;
- `remote-agent --tunnel NAME gitp2p …` — name the peer explicitly (an `--alias`
  that records one uses it when `--tunnel` is left out);
- an embedder passes its own prefix (devnet: `devnet work.dev remote-agent
  gitp2p …`).

`--tunnel` changes only where the remote side runs: a peer registered as root
serves any `--user` (`~` is that user's home and the files it writes are
theirs); a peer registered as an ordinary account serves only that account.
