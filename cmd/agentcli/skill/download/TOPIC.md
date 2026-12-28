---
name: remote-agent/download
description: >-
  Remote→local download: files, directory mirrors, --dry-run, resume/skip.
---

# Download

```bash
__CLI__ download ~/logs/app.log ./app.log      # file; local defaults to basename
__CLI__ download /tmp/foo.txt ./out/           # trailing / appends the basename
__CLI__ download ~/uploads/mirror ./local-mirror   # directory mirror
__CLI__ download --dry-run ~/uploads/mirror ./local-mirror
```

`REMOTE_PATH` may use `~/` (the server's home). `LOCAL_PATH` defaults to the
remote basename; for a directory it is the mirror root.

| Behavior | Detail |
|----------|--------|
| `--dry-run` | Print the plan; write nothing |
| Directory | Recursive mirror into `LOCAL_PATH` (per-file GET; same-size files skipped, partial files resumed) |
| Transport | Rides the alias's tunnel when one is recorded (no extra `--tunnel`); runs as the server's account — there is no `--user` |
| One file edit | Prefer **`edit`** (download → local editor → md5-guarded write-back) |
