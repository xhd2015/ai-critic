---
name: remote-agent/upload
description: >-
  Mac→remote file/dir upload: files gzip + hash resume, +x; dirs tar.xz
  pack→merge with --no-override preflight.
---

# Upload

```bash
__CLI__ upload ./bin /tmp/bin                 # +x when local is executable
__CLI__ upload ./x /tmp/x.new                 # stage, then atomic mv
__CLI__ upload --no-compress ./bin /tmp/bin   # force raw bytes
__CLI__ upload ./srcdir /tmp/apps             # dir: tar.xz → upload → remote apply
__CLI__ upload --no-override ./srcdir /tmp/apps
```

| Behavior | Detail |
|----------|--------|
| Default (file) | Whole-file **gzip** when smaller; server gunzips on complete |
| `--no-compress` | Raw chunks for **files** (dir archives are always xz) |
| Directory | Local **tar.xz** pack → one chunked upload → remote extract/merge (`cp -R` dest rules) |
| Dir progress | stderr `[n/4]` stages (`resolve`/`pack`/`upload`/`apply`); stdout product `uploaded …` |
| `--no-override` | Dir only: preflight before tar; refuse if any remote file would be overwritten |
| `--dry-run` | Print the plan, write nothing (files + dirs) |
| Resume | Same content → same `file_hash` → skipped cached chunks after interrupt |
| Service binaries | Prefer **`service upgrade`** (see topic **service**), not upload + `mv` + restart |

Rides the alias's tunnel when one is recorded (no extra `--tunnel`); runs as the
server's account — there is no `--user`.

Atomic replace (non-service): upload `PATH.new` →  
`exec sh -c 'mv PATH.new PATH && chmod +x PATH'`.
