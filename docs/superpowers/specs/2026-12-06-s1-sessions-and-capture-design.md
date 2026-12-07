# S1 — Sessions as records, machine identity and wider capture hooks — design

- Date: 2026-12-06
- Status: **approved by the owner 2026-12-06** (program decisions Q1–Q10, recommended answers); the open questions at the end of this file proceed on their recommended defaults until the owner says otherwise
- Scope: engine 0.30, local and git modes; the server half is S4
- Program: `2026-12-06-program-overview-and-audit.md`
- Supersedes two non-goals of `2026-11-29-session-attribution-design.md` §2: "no machine-id field"
  and "no session content". Everything else in that spec stays.

## 1. Intent

Records already name the harness and session that wrote them, but the session itself is not
stored anywhere: there is no start or end time, no machine, no outcome, nothing to list. Capture
runs at two moments only (start and end), on three harnesses, and loses everything a context
compaction throws away. This spec makes the work session a first-class record, names the machine,
and widens the hooks so a session leaves a bounded trace without the agent calling a tool.

## 2. Goals, non-goals, anti-goals

Goals

- G1. Every hooked session produces one `session` record with machine, harness, project, time
  range, git range, counters and end reason.
- G2. A session can be listed, shown and searched (`brain session list|show`, MCP, local API).
- G3. New hook events: PreCompact checkpoint, prompt submit, tool use, stop, sub-agent stop.
- G4. Capture level is one setting with four values; the default stores no prompt text and no
  transcript.
- G5. Hooks keep their contract: 10 s budget, exit 0 in hook mode, never block the agent.
- G6. More harnesses through one adapter table, not one code path per harness.
- G7. In server mode a hook that cannot reach the server queues its write and replays it later.

Non-goals

- Storing transcripts in the git data repository at any capture level.
- A `brain session resume` command (native harness commands stay the way to reopen a session).
- Server storage and access rules for sessions (S4).
- Reflection (S2). This spec only gives S2 the event digest it needs.

Anti-goals

- A hook that makes the agent slower in a way a person notices, or that fails the agent turn.
- Prompt or tool-output text in a committed file when the capture level did not ask for it.
- A session record invented by an event other than start for a session nobody saw start: an
  `end` without a record writes none. (Clarified 2026-12-06: the record is created at start, as
  G1 and §6.1 require, so a session with only a start event keeps its record and becomes
  `abandoned` after 24 h. A `stop` or `compact` that finds no record opens one, because the
  session is demonstrably running.)

## 3. Current state (evidence)

| Place | Today |
|---|---|
| `cmd/brain/session.go:43-51` | Hook input: `cwd`, `transcript_path`, `source`, `reason`, `last_assistant_message`, `session_id`, `hook_event_name` |
| `cmd/brain/session.go:277-318` | `session start` prints context; writes nothing |
| `cmd/brain/session.go:383-405` | `session end` captures `Decision:` lines, then writes an `[auto]` handoff unless one exists from the last 30 minutes |
| `cmd/brain/session.go:444-524` | Only Claude's transcript is read, and only for the last assistant text |
| `cmd/brain/agenthooks.go:38` | Hosts: `claude`, `codex`, `opencode` |
| `cmd/brain/agenthooks.go:114-144` | Claude: SessionStart, SessionEnd. Codex: SessionStart, Stop, SessionEnd |
| `integrations/opencode/brain-handoff.js:54-61` | OpenCode: `session.idle` (10 min debounce), `session.deleted`, `global.disposed` |
| `cmd/brain/agenthooks.go:1069-1121` | Host name and session id go to `index/hooks.log` only |
| `internal/config/config.go:65-69` | `machine_id` in `brain.yaml`, falls back to the OS host name; used for path provenance |
| `internal/app/prompts.go:38-49`, `internal/config/config.go:212-214` | Prompt store exists, opt-in, machine-local; no hook writes to it |
| `internal/ports/journal.go:11-22` | Journal row: `Time, Event, User, Project, ID, Title, Fields`, stored in `journal/<user>.jsonl` |

## 4. Domain model

### 4.1 Machine

`domain.Machine{ID, Name, OS, Arch}`. `ID` is a ULID created on first use and stored outside the
data directory, in the per-user config directory that already holds the second config pointer:
`<home>/.config/lv24-brain/machine.json` on every OS, Windows included (0600). `%APPDATA%` is not
used, because a packaged app sees a virtualised `%APPDATA%` and would get a different id; this is
the reason the second config pointer lives there too (`cmd/brain/configcmd.go:34-39`). `Name` is
`machine_id` from `brain.yaml` when set, else the OS host name. One machine has one id across all
data directories. Path provenance keeps reading `machine_id`/host name and is not migrated.

The host name is personal data in a shared repository. In git mode the session record stores
`machine` = `Name`; `brain.yaml` gains `capture.machine_name: name|id` (default `name`) so a user
can publish only the opaque id.

### 4.2 Session

New kind `session`. One file per session, written only by the machine that hosts it:

```text
projects/<id>/sessions/ses-YYYY-MM-DD-<harness>-<key>.md
```

`<key>` is the first 16 hex characters of `sha256(harness \0 native_session_id \0 machine_id)`, so
start, checkpoint and end of one session address the same file and two machines never collide.

```yaml
---
project_id: demo
kind: session
schema_version: 1
id: ses-2026-12-06-claude-3fa9c1d2e4b5a601
harness: claude
session: 0f3c…            # native id, as stored in record attribution
machine: DEV-LAPTOP-1     # or the machine ULID, see 4.1
machine_id: 01JD…
user: owner               # journal user
status: open | closed | abandoned
started_at: 2026-12-06T09:00:00Z
ended_at: 2026-12-06T10:42:10Z
end_reason: exit | clear | logout | idle | compact | unknown
git: {branch: feat/x, head_start: abc1234, head_end: def5678, commits: 3}
counters: {prompts: 14, tool_calls: 212, tool_errors: 9, files_touched: 17, compactions: 1, subagents: 4, records_written: 6}
model: claude-…           # only when the harness reports it
capture: metadata | prompts | excerpt | full
outcome: success | partial | failed | abandoned   # set by S2; absent = unknown
outcome_note: "…"         # one sentence, only with an outcome (S2)
updated_at: …
---
<summary — the handoff summary, or empty>
```

Rules: `status` moves `open → closed`; a session with no end event becomes `abandoned` when a later
session start on the same machine finds it older than 24 h. The file is rewritten atomically with
compare-and-swap on `updated_at` (the memo model). `session` joins
`ports.RetrievalExcludedKinds`: no context packs, plain search needs `--kind session`. Records
written in the session are not listed in the file; they are found through the existing
`session`/`harness` attribution in the index.

### 4.3 Session event log

Machine-local, git-ignored, append-only JSONL: `index/sessions/<session-id>.jsonl`. One line per
hook event:

```json
{"t":"2026-12-06T09:01:02Z","e":"prompt","n":1,"chars":412,"hash":"sha256:…","text":"…"}
{"t":"…","e":"tool","tool":"Bash","target":"go test ./...","ok":false,"ms":8421}
{"t":"…","e":"compact","trigger":"auto"}
{"t":"…","e":"stop"}
```

`text` and `target` are present only at the capture level that allows them (§5), and so is `out`,
the first 500 runes of the output of a failing tool. `chars` and `hash` describe the prompt on a
prompt event and the target on a tool event; the hash is an unsalted SHA-256 of the original
text, which is acceptable only because the log never leaves the machine. Every string passes
`redact` before it is written. Limits: 2,000 events and 2 MiB per session; past the limit only
counters grow. The counters live in a side file `index/sessions/<session-id>.count` with one byte
per event, appended before the event line, so they stay correct past the limits and under
concurrent hooks without a lock. Files older than `capture.retention_days` (default 30) are removed at session
start. The log is the input for S2 (reflection digest) and S6 (trajectory datasets).

## 5. Capture levels

`brain.yaml`:

```yaml
capture:
  level: metadata        # off | metadata | prompts | excerpt | full
  retention_days: 30
  machine_name: name     # name | id
  tools: [Bash, Edit, Write]   # tool names recorded at excerpt/full; empty = all
```

| Level | Session record | Event log | Prompt store | Transcript |
|---|---|---|---|---|
| `off` | none | none | no | no |
| `metadata` (default) | yes | event type, tool name, ok flag, duration, sizes, hashes | no | no |
| `prompts` | yes | + prompt text | yes (`prompts.enabled` implied) | no |
| `excerpt` | yes | + tool target (command line or file path), first 500 runes of failing output | yes | no |
| `full` | yes | same as `excerpt` | yes | redacted copy in `index/transcripts/<session-id>.jsonl`, machine-local |

`BRAIN_HOOK_OFF=1` switches off everything this spec adds (session records, the event log,
prompt and tool events, checkpoints) together with the hook log it already switched off. As
before it does not switch off the session-start context or the session-end handoff. A server policy (S4 §7) can lower or raise the level
for server-mode clients; the lower of the two wins unless the policy is marked `enforce`.

## 6. Hooks

### 6.1 One entry point

```text
brain session event --hook <harness> [--event <name>]     # reads the hook JSON on stdin
```

`session start` and `session end` stay and call the same use case. The command maps the harness
event to one internal event through a per-harness adapter table:

| Internal event | Claude Code | Codex | OpenCode plugin | Effect |
|---|---|---|---|---|
| `start` | SessionStart | SessionStart | first `context` call of a session | open the session record; print context (today's behaviour) |
| `prompt` | UserPromptSubmit | UserPromptSubmit | V2 `ctx.session.hook("prompt")`; V1: none | counter; text at `prompts`+ |
| `tool` | PostToolUse, PostToolUseFailure | PostToolUse (also after a failing Bash command) | V2 `ctx.tool.hook("execute.after")`; V1 `"tool.execute.after"` | counter; detail at `excerpt`+ |
| `compact` | PreCompact | PreCompact | V2 `ctx.session.hook("compaction")`; V1 `session.compacted` | checkpoint, §6.2 |
| `subagent_stop` | SubagentStop | SubagentStop | — | counter |
| `stop` | Stop | — (Codex Stop runs `session end`, see §10.4) | — | refresh counters; S2 trigger |
| `end` | SessionEnd | Stop, SessionEnd (`session end`) | `session.idle`, `session.deleted`, `global.disposed` (`session end`) | close the record; handoff; `Decision:` lines |

Filled from the harness documentation on 2026-12-06 (WP5); sources, field names and what stayed
unverified are in `docs/hooks.md`. A harness without an event simply does not produce it.

### 6.2 PreCompact checkpoint (CAP-1)

On `compact` the engine writes a handoff titled `[checkpoint]` from data it already holds: state,
git range, counters, the last assistant text if the harness passes a transcript path, and
`Decision:` lines found so far. No LLM is involved. A checkpoint does not count for the
"handoff within 30 minutes" rule of `session end`, and at most one checkpoint is kept per
compaction.

### 6.3 Performance contract

`prompt` and `tool` fire on every turn or tool call, so they must not start the full application.
`brain session event` for these two opens no store and no index: it resolves the data directory
from the config pointer, appends one line to the event log and exits. Budget: 50 ms p95 on the
owner's Windows machine, measured by a benchmark test that spawns the binary. `start`, `compact`,
`stop` and `end` keep the 10 s budget.

### 6.4 Installation

`brain agents sync --hooks` writes the new events for each host, keeps the `.pre-brain-hooks`
backup and the trust state, and prints which events it installed. `--hooks-events
start,end,compact,stop,prompt,tool` selects a subset; the default is all events the capture level
needs (`metadata` installs `tool` and `prompt` for counters; a user who wants the old footprint
passes `--hooks-events start,end`).

### 6.5 New harnesses

The adapter table makes a harness a data entry plus a config writer. Candidates, in order:
Cursor, Gemini CLI, GitHub Copilot CLI, Windsurf. Each is added only after its hook mechanism is
confirmed from its documentation; a harness with no hook mechanism gets an entry in
`docs/hooks.md` saying so and falls back to the instruction block in `AGENTS.md`.

### 6.6 Outbox for server mode

In server mode a hook write that fails with a network error or 5xx is stored as one JSON file in
`<config-dir>/outbox/<ulid>.json` (method, path, body, idempotency key) and the hook exits 0. The
next `start` event, and `brain sync --outbox`, replay the queue in order with the idempotency key;
the server treats a repeated key as a no-op. Limits: 500 entries or 20 MiB; when full the oldest
`tool`/`prompt` batches are dropped first and a line goes to `hooks.log`.

Scope in S1 (decided 2026-12-06). Server mode writes no session record before S4, so the hook
writes that can be queued today are the record creates of `session end`: the handoff and the
decisions proposed from `Decision:` lines. The server has no idempotency store and S1 adds none:
the client sends an `Idempotency-Key` header on a record create, and the server derives the
record id from the actor, the project, the record kind and the key instead of drawing a random
one. A repeated key therefore meets the primary key of the first write; the server answers with
the stored record and writes nothing. This needs no migration and no new table. A request
without the header behaves as before. Queued: a network error, `5xx`, `401`, `408` and `429`.
Any other `4xx` is a rejected write, not a lost one: it goes to `hooks.log` and is not queued. A
replay stops at the first entry that fails again and keeps the order. The session routes of S4
reuse the same header.

## 7. Surfaces

- CLI: `brain session list [--project] [--harness] [--machine] [--since] [--status] [--json]`,
  `brain session show <id> [--events] [--json]`, `brain session event` (§6.1),
  `brain session prune` (removes event logs past retention).
- MCP: new tool `brain_session` (read class): actions `list`, `get`, `current`. The profile grows
  from 19 to 20 tools; the read-only profile from 12 to 13.
- Local API (additive): `GET /v1/sessions`, `GET /v1/sessions/{id}`,
  `GET /v1/sessions/{id}/events`.
- Index: local schema 11 → 12, documents of kind `session`, columns `machine`, `status`,
  `started_at`, `ended_at`.
- Exchange: `brain export --include-sessions` (opt-in, like ideas and memos); event logs and
  transcripts are never exported by LvEF.
- Session-start context gains one line: the machine name and the id of the previous session of
  this project on this machine.

## 8. Security and privacy

- Default level stores counts, tool names and hashes only.
- All text is redacted before it reaches the event log; S6 adds the PII pass used for datasets.
- Event logs and transcripts are under `index/`, which is git-ignored; a test asserts that a sync
  never stages them.
- The session record carries a host name only when `capture.machine_name: name`.
- Hook input is untrusted: sizes are capped (prompt 64 KiB, target 4 KiB), unknown fields ignored.

## 9. Acceptance

1. A Claude Code session with two prompts and three tool calls at the default level leaves one
   session record with the right counters and an event log without any prompt or command text.
2. The same session at `excerpt` records the command lines, redacted; a planted fake token does
   not appear in any file.
3. A compaction produces exactly one `[checkpoint]` handoff, and `session end` still writes its
   own handoff.
4. Two machines with the same native session id produce two different files; git sync merges
   without a conflict.
5. `brain session event` for a `tool` event returns in under 50 ms p95.
6. With the server stopped, a server-mode `end` hook exits 0 and leaves one outbox entry;
   after the server returns, one replay creates the record exactly once.
7. Old records and old hook installs keep working; `brain doctor` reports hooks that predate the
   new events.

## 10. Work packages

| WP | Content | File zone | Depends on |
|---|---|---|---|
| WP1 | `domain.Machine`, `domain.Session`, validation, machine id file | `internal/domain/session.go`, `internal/domain/machine.go`, `internal/config` (capture block) | — |
| WP2 | fsstore session store (atomic, CAS), `ports.SessionStore`, index schema 12 | `internal/adapters/fsstore/sessions.go`, `internal/ports/sessions.go`, `internal/adapters/sqliteindex` | WP1 |
| WP3 | Event log writer and reader, limits, retention, fast path | `internal/app/sessionevents.go`, `internal/adapters/fsstore/sessionlog.go` | WP1 |
| WP4 | `brain session event`, adapter table, start/end refactor onto the use case, PreCompact checkpoint | `cmd/brain/session.go`, `cmd/brain/sessionevent.go`, `internal/app/session.go` | WP2, WP3 |
| WP5 | Hook installers for the new events; harness documentation check; `docs/hooks.md` | `cmd/brain/agenthooks.go`, `integrations/opencode/` | WP4 |
| WP6 | CLI list/show/prune, MCP `brain_session`, local API routes, exchange opt-in | `cmd/brain/sessioncmd.go`, `internal/mcpserver`, `internal/adapters/localapi`, `internal/exchange` | WP2 |
| WP7 | Outbox for server mode | `internal/adapters/httpclient/outbox.go`, `internal/app/outbox.go` | WP4 |

WP1 runs alone first. WP2 and WP3 then run side by side; WP4 follows; WP5, WP6 and WP7 have
disjoint zones except `internal/mcpserver`, which WP6 owns.

### 10.1 Notes from WP1 for the later packages (2026-12-06)

WP1 is implemented: `internal/domain/session.go`, `internal/domain/machine.go`,
`internal/config/capture.go` and the new package `internal/machineid`.

- Build ids and file names only with `domain.NewSessionID`, `SessionFileName`, `IsSessionID` and
  `SessionKey`. The id carries the UTC start date, which a checkpoint or end event does not know:
  the store (WP2) must find an existing session by its key (`ses-*-<harness>-<key>.md`), never by
  rebuilding the id from the current date.
- `domain` has no list of kinds. WP2 adds `ports.RecordSession`, equal to `domain.SessionKind`,
  and adds it to `ports.RetrievalExcludedKinds`.
- The front-matter key of the native session id is `session` (struct field `NativeID`).
- A harness name must pass `domain.ValidateSessionHarness` (`[a-z][a-z0-9-]{0,31}`, no trailing
  dash). Record attribution allows more; WP4 lowercases and slugs the hook's harness name before
  it builds an id.
- The machine comes from `machineid.New(dir).Machine(cfg.MachineID)` with the raw config value.
  The label stored in the record follows `cfg.EffectiveCapture().MachineName`. Hooks treat
  `machineid.ErrCorrupt` as non-fatal and exit 0.
- An open session is abandoned when its last activity, the later of `started_at` and
  `updated_at`, is more than 24 h old; exactly 24 h is not abandoned.
- `Session.Validate` requires the id to match the one derived from harness, native id, machine id
  and start date, so none of these four may change after the first write.
- `outcome` is empty (unknown) or one of `success | partial | failed | abandoned`
  (`domain.SessionOutcome`, S2 §5); `outcome_note` is one redacted sentence of at most 512 bytes
  on one line, allowed only next to an outcome.
- Event-log retention is `cfg.EffectiveCapture().RetentionDays`; `retention_days: 0` means the
  default of 30.

### 10.2 Notes from WP2 and WP3 for WP4–WP7 (2026-12-06)

Session store and index (WP2):

- Use cases reach the store only through `a.sessionStore()` (`internal/app/sessionindex.go`). It
  returns `domain.ErrUnsupported` in server mode and upserts the index after every write. An
  index failure sets `index/dirty` and is returned as "written but not indexed": a hook treats
  it as success.
- Find a session with `FindSession(project, harness, domain.SessionKey(...))`. A second
  `CreateSession` for the same key returns the stored session with `created=false`.
- `MutateSession` refuses a change of harness, native id, machine id or start date and an invalid
  status move, and moves `updated_at` forward by at least one second. Stored times are UTC whole
  seconds.
- A summary line that starts with a git conflict marker turns the file into a problem file, as
  for memos: WP4 must not write such a line.
- The index is at schema 12. The session status uses the existing `status` column; `machine`,
  `started_at` and `ended_at` are new. `ports.Query` has `Status`, `Machine`, `StartedFrom` and
  `StartedBefore`; the client does not send them to a server. `ports.Hit` is unchanged.
- `session` is in `ports.RecordKinds` and excluded from default search, context packs, the
  lifecycle kinds and the default export. Import treats it as an unknown kind until WP6.
- Left for WP6: `brain doctor` does not report session problem files; `brain index` does not print
  the session count; no bootstrap test asserts that `deps.Sessions` is set.

Event log (WP3):

- Fast path: `app.NewSessionEvents(fsstore.NewSessionLog(dataDir), nil, cfg.EffectiveCapture(),
  nil).Record(ctx, sessionID, event)`. It opens no store, no index and no `App`. In-process cost
  of one tool append on a log of 1,500 events: 0.78 ms.
- WP4 builds the session id, maps harness events to the seven kinds, caps the hook's stdin before
  decoding, fills `RecordsWritten` on the result of `Counters`, and calls `Prune` at session
  start. The spawned-binary 50 ms measurement of §6.3 is WP4's.
- Text is cut to its cap plus 8 KiB, redacted with `RedactIngest`, and when the input was cut the
  last 8 KiB of the redacted text are dropped before the final cap. A secret longer than 8 KiB
  that straddles the cut can still leak its head; hook stdin must therefore be capped by WP4.
- `FilesTouched` is counted only at `excerpt` and `full`, where targets are stored.
- The tool allow-list is matched without regard to case.

### 10.3 Notes from WP4 for WP5 and WP7 (2026-12-06)

- The command is `brain session event --hook claude|codex|opencode [--event <name>]`. Claude Code
  and Codex pass the event name in the hook JSON; the OpenCode plugin has no stdin protocol and
  must build the JSON with the Claude field names (`session_id`, `cwd`, `prompt`, `tool_name`,
  `tool_input` with `command` or `file_path`, `error`, `trigger`) and pass `--event`.
- Claude Code: install PostToolUseFailure next to PostToolUse; both map to `tool`.
- Codex: no documented success flag or duration on a tool result, so `ok` stays unset. A Codex
  Stop through `session event` still saves the last-message checkpoint.
- OpenCode: `prompt`, `tool` and `compact` are unverified and unmapped. `session.idle` maps to
  `stop`, which writes no handoff: the plugin keeps calling `session end` on idle if today's idle
  handoff is to stay.
- Fast path: `start` writes a pointer file under `index/sessions/`, keyed by a hash of harness
  and native id; `prompt`, `tool` and `subagent_stop` read it and append one event without
  bootstrapping. A missing pointer skips the event; the next `stop` or `compact` opens the
  session. Stdin is capped at 72 KiB and decoded key by key.
- Measured 2026-12-06 on the owner's Windows machine, 200 spawns: full tool event p50 31–32 ms,
  p95 44–50 ms; an empty process start is p50 30–32 ms, p95 41–49 ms. The budget of §6.3 is met
  without margin, and nearly all of it is process start. Going lower needs a smaller hook binary
  or a resident agent.
- A compaction within 60 s of the previous one counts as the same compaction. The checkpoint is
  a handoff with the prefix `[checkpoint]`; `session end` skips checkpoints when it applies the
  30-minute rule.
- `records_written` counts notes, decisions, attempts and handoffs with this session's
  attribution by listing the project's records at end; ideas and memos are not counted.
- Server mode: start and end write no session record. The outbox of WP7 hooks in where
  `SessionHooks` gets `ErrUnsupported` from the store and in `closeSessionRecord`.

### 10.4 Notes from WP5 (2026-12-06)

- Installers: `brain agents sync --hooks` writes every event of the §6.1 table. Claude Code
  SessionStart and SessionEnd keep `session start|end`, Codex SessionStart keeps `session start`
  and Codex Stop and SessionEnd keep `session end`, so existing installs and their trust state do
  not churn; every other event runs `session event` and the event name comes from the hook JSON.
  No matcher is written.
- Codex Stop stays on `session end` (the last-message checkpoint), so it belongs to the `end`
  event and Codex has no separate `stop`; its counters are refreshed at end. Codex documents no
  PostToolUseFailure. Its documented SessionEnd timeout is 1 s (maximum 3 s) while brain writes
  10 s; whether Codex clamps or rejects it is not verified.
- OpenCode: the plugin passes the internal names with `--event`, so the adapter table of
  `cmd/brain/sessionevent.go` needed no entries. The V2 prompt, tool and compaction hooks are
  documented; the session id on the prompt and tool events and the tool name and input on
  `execute.after` are not, and are read best effort. V1 has no documented prompt hook. Event calls
  are fire-and-forget.
- `--hooks-events` takes `start,end,compact,stop,prompt,tool,subagent_stop`; the default is all of
  them at `metadata` and above and `start,end` at `off` (Q-S1-1 answered with the recommended
  default). A deselected event loses only brain's hooks; an emptied group or event key is removed.
- The installed set is recorded per host in `index/agent-hooks.json` (`events`). Status compares an
  install with the recorded set, else with the default of the capture level; an install with no
  recorded set and only start/end is reported as predating the session events with the refresh
  command `brain agents sync --hooks --host <h>`. `brain doctor` reports the same as `agent hooks`.
- Codex: a changed event set prints one warning naming the new set; the next run is silent.
- Review fixes: a set chosen with `--hooks-events` is recorded as explicit and kept by later syncs
  without the flag (`--hooks-events default` drops it; an empty list exits 2). brain recognises its
  hooks only when the command starts with the brain binary and the marker ends at a space or the end
  of the command. Fast-path events get a 3 s timeout, the others 10 s. Doctor codes:
  `agent-hooks-outdated|incomplete|stale|unreadable`; an unreadable file is named by base name and
  error kind only. The OpenCode plugin cuts a prompt to 60 KiB of UTF-8 and caps in-flight event
  processes at 8; the Windows installer now replaces `__BRAIN_HOOK_EVENTS__`.
- Version skew: a 0.29 binary answers `session event` with exit 2, which Claude Code reads as
  "block" (prompt, stop, compaction). `brain update --rollback` restores `<executable>.previous` at
  the same path, so the rollback command (`cmd/brain`, not `internal/update`) first removes brain's
  `session event` hooks per host (start/end and foreign hooks kept, backup written, OpenCode plugin
  narrowed), records the set as not explicit so a later plain sync restores the default, and warns
  and continues if a host cannot be rewritten. It is skipped only when the previous binary's
  version is readable from its build info without running it (release builds omit it). No
  automatic path restores a previous binary. A manual downgrade still needs `brain agents sync
  --hooks --hooks-events start,end` first; no shell guard is installed.
- Hook recognition accepts the binary names `brain`, `brain_*` (release assets), `brain-*` (Desktop
  sidecar `brain-<target>` before bundling) and the running executable, compared without `.exe`.
- Claude `Stop` (`session event`, slow path with bootstrap), 50 spawns of a temp-built binary with a
  temp data directory: p50 60.0 / 68.3 ms, p95 79.5 / 75.0 ms over two runs (fast-path `tool` in the
  same run p50 29.3 ms, p95 32.9 ms).
- Candidate harnesses (§6.5): Gemini CLI and GitHub Copilot CLI document hook mechanisms that
  cover start, end, prompt, tool and compaction. Cursor and Windsurf are not verified: their
  documentation pages could not be read from an official source on 2026-12-06. No installer yet.

### 10.5 Notes from WP7 (2026-12-06)

- Server: the record id of a keyed create is `<kind>_` plus the first 12 bytes, in hex, of
  SHA-256 over `lv24-brain/idempotency/v1`, actor, project, kind and key (NUL separated); the
  same shape as a generated id. Project access is checked first; a repeat is then found by id
  before the write (no redaction audit) and again on a primary-key conflict, so a race between
  two first requests still makes one record. No migration; Postgres schema stays 11.
- Known server limits, kept on purpose: the body of a repeat is not compared (the client always
  resends the same bytes); no tombstones, so a record deleted while its entry is queued is
  created again by the replay; the loser of a race can leave a gap in revision numbers.
- Client: the key (`ob-` plus a ULID) is generated before the first attempt and passed to that
  one create request only, never through a context, so a token refresh or any other request
  never carries it. Only hook runs queue (`QueueFailedWrites`); a manual CLI write fails as
  before. Classes: `unreachable`, `timeout`, `auth` (login required), `http_<status>`,
  `not_allowed`. Session events are not queued yet: the kind `events` is reserved, has no
  allowed route and is dropped first when the outbox is full.
- Replay sends only `POST /v1/projects/<project>/<collection>` with the collection matching the
  kind; anything else goes to `rejected/` unsent. Entries of another server are never sent but
  count toward the limits and can be dropped.
- Session end: a record is queued when its create fails (by the client) or when a read before
  the create fails with a retryable error (offline path); never both. With the server down the
  project resolves from `outbox/projects.json`, written by `session start`. The offline path has
  no 30-minute rule, no digest fallback, no next action and no duplicate check. A checkout
  never resolved while the server was up queues nothing. The hook prints one stderr line in
  total, plus one when the limits dropped entries; a session start that stops on `auth` prints
  one stderr line.
- Lost answer: net/http resends the keyed create once on a reused connection (it treats a POST
  with `Idempotency-Key` as replayable); the key makes that safe, and the outbox covers the
  rest. No other request carries the key, so nothing else is resent.
- In server mode hooks.log is `<config-dir>/index/hooks.log`; `brain doctor` reports the outbox
  (pending, oldest age, head class) but does not read hooks.log.
- Ordering across processes in the same millisecond, or after a clock step back, is not
  guaranteed.
- The Codex Stop path cannot write in server mode at all today: `codexSessionEnd` needs a local
  checkpoint directory. The outbox only covers what reaches `sessionEnd`.
- For S4: add the events upload route to `ports.ValidateOutboxRequest` and an idempotency scope
  on the server, then reuse the entry format, replay and claim. The Desktop and the docs site
  should show `brain sync --outbox`, the doctor `outbox` check and the outbox counts.

## 11. Open questions

- Q-S1-1. Should `metadata` install the per-tool hook by default, or only start/end/compact/stop?
  Recommended: install it; the fast path keeps the cost under 50 ms. Implemented as recommended in
  WP5; `--hooks-events` opts out.
- Q-S1-2. Retention of event logs: 30 days by default; datasets (S6) may want longer.
- Q-S1-3. Which extra harnesses matter to the owner first (§6.5)?
