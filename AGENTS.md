# Agents

Guidelines for implementing and extending agent-facing remote commands in this repo.

## Server-side APIs, never client-injected commands

Every feature that reads or changes something inside the server must go through a
dedicated server API. The CLI must not run ad-hoc commands over `/api/exec` to
gather data or to apply changes — no `sh -c 'cat …'`, no `bash -lc 'go env …'`,
no `runuser -u user -- …`, no `id -u`, `useradd`, `command -v`, `install -m 0755`.
`/api/exec` is the user's interactive escape hatch (the `exec` / `bash` commands)
and the tmp-credential wrapper — nothing else. `cmd/agentcli/guard_test.go`
enforces it: `client.Exec` / `client.ExecRequest` may appear in `exec.go` only.

Why: logic built on `/api/exec` lives in the client, where the server cannot see
or validate it, and any client (or an embedding shim such as devnet) gains
arbitrary command execution on the pod.

Rules:

- One **single-responsibility endpoint** per operation: `POST /api/<area>/<thing>`
  (JSON document) or `.../stream` (SSE when there are steps or output worth
  showing); register the stream route beside any JSON one.
- The request carries **structured input only** — names, key/values, paths,
  booleans. Never a command string, never a shell fragment.
- The server resolves users and paths itself (`/etc/passwd`, home dirs, the
  helpers in `server/toolinfo`), runs as the right user in-process
  (`SysProcAttr.Credential`, not `runuser` from the client), and returns a
  document the CLI prints and saves as-is.
- Stream the steps as SSE frames (`progress.NewWriter`) and print them on the CLI
  with `streamcmd.Run`; the CLI never reconstructs server state.

References: `server/pod` (profile probe/patch, user accounts), `server/install`
(place a built binary as a user), `server/projectinfo` (git facts about a
checkout), `server/tools` (tool catalog and install).

## Streaming remote-agent commands

Use **SSE streaming** when a command performs multi-step work and users would
otherwise stare at a blank terminal. The CLI prints each result as it arrives via
`streamcmd.Run`; the server emits frames with `server/streaming/progress.Writer`.

### When to stream

| Stream (SSE + `streamcmd`) | Keep buffered JSON |
|----------------------------|-------------------|
| Dry-run plans with many entries | Fast CRUD / tiny payloads |
| Multi-step diagnostics | Single-field lookups |
| Long builds or startups | No incremental value |

References:

- **CLI hybrid pattern** — `cmd/agentcli/wsproxy_doctor.go` (server stream + local `After` hook)
- **Machine backup/restore dry-run** — `cmd/agentcli/machine.go` (custom progress printers + summary `After`)
- **Server writer** — `server/streaming/progress/writer.go`
- **Doctor stream handler** — `server/proxy/wsproxy/doctor.go` (`DoctorStream`)

### Wire protocol

Endpoint returns `Content-Type: text/event-stream`. Each frame is `data: <json>\n\n`.

| `type` | Purpose | Key fields |
|--------|---------|------------|
| `section` | Section header | `message` |
| `progress` | One completed item | `layer`, `name`, `status`, `detail`, `hint` |
| `meta` | Banner / context | `message`, `try_url`, `server_status`, … |
| `done` | Terminal success summary | command-specific summary fields |
| `error` | Fatal failure | `message` |

Rules:

- Emit each result **when it is ready** — do not buffer the full plan before printing.
- Always end with `done` (normal completion) or `error` (aborted).
- Keep non-stream JSON endpoints when other callers depend on them; add `.../stream` for CLI.

### Two-phase CLI output (machine commands)

`remote-agent machine backup --dry-run` and `restore --dry-run` use a **stream
phase** followed by a **summary phase**. Both phases are emitted by the **server**
as SSE frames; the CLI prints them verbatim.

1. **Stream phase** — server emits `section` + `progress` frames as entries are
   discovered (per-entry sizes for backup; skip/update/create lines for restore).
   CLI custom `progress` printers format these lines.
2. **Summary phase** — server emits `log` frames with `verbatim: true` containing
   the full human-readable rollup (e.g. `dry-run: machine backup plan`, section
   totals, `TOTAL:` line). CLI `printMachineStreamLog` prints them as-is.
3. **`done` frame** — structured JSON for tests/API callers; **not** the primary
   display source. The CLI must not reconstruct summary text from `done` in an
   `After` hook.

Real backup/restore (no `--dry-run`) keeps existing tar.xz upload/download paths;
restore apply still uses the JSON endpoint and prints skip lines from the returned plan.

### Implementing a new streaming command

1. **Server** — add `ThingStream(w http.ResponseWriter, …) error` using `progress.NewWriter`; check every `Emit*` return value.
2. **Route** — register `POST /api/.../thing/stream` beside any JSON endpoint.
3. **CLI** — call `streamcmd.Run` with appropriate `Print` flags and optional `Printer` overrides.
4. **Summary** — render summary text on the **server** and emit as `log` frames
   (`progress.EmitLog(msg, verbatim=true)`). Enable `streamcmd.Logs` with a
   verbatim log printer on the CLI. Reserve the `done` frame for structured data only.

Use `progress.EmitLog` for summary lines; use `section` / `progress` for incremental work.

See `skills/create-streaming-command/SKILL.md` for a full checklist.