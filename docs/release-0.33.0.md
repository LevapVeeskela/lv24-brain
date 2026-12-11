# Release 0.33.0 - Corporate server and the backlog in the agent loop

Status: **draft for an unreleased version.** 0.33.0 is not tagged or
published; this page describes the branch `feat/0.33-server` and changes until
the release. The latest release is [0.32.0](release-0.32.0.md).

## Summary

- **Corporate server (S4).** The server gains a `superadmin` role and a
  capability table, per-record visibility and sharing, enrolled machines with
  machine-bound tokens, work sessions with events and transcripts, runtime
  settings with an audit of reads, relations, takeaways and proposals in server
  mode, the knowledge graph, server logs, hook health and LvEF export and
  import over the API. Postgres moves from schema 11 to 20.
- **Training datasets (S6).** `brain dataset`, `brain export --scrub` and
  server dataset jobs with per-user consent; see [datasets.md](datasets.md).
- **Backlog in the agent loop (S9).** Ideas become the project backlog that
  agents read, take from and add to, and the owner reviews with `brain plan`.
- **Fixes** carried since 0.32.0: takeaway ids no longer overflow, and record
  merge no longer writes a relation from a record to itself.

## What changed

### Fixes

- `Slugify` never returns more than `MaxSlugBytes`. A separator on the last
  allowed byte made a 61-byte slug, so `brain reflect submit` refused such a
  takeaway with `invalid_id`.
- `brain record merge` no longer writes a relation from the survivor to
  itself, which hid the whole daily file from listings and the index. Reading
  ignores such a relation, `brain doctor` reports it (`self-relations`) and
  `--fix` removes it and marks the index for repair.
- Memory imports look an external id up across projects, so memories already
  imported into another project are not proposed again
  ([import-memory.md](import-memory.md)).
- Bulk promotion builds its promoted-record lookup once per run, and merge
  rollback and the pending-relation scan no longer read every record per item.

### Roles and capabilities

A global `superadmin` role above `admin` manages admins, server settings and
org-wide export and import. Routes are gated by a role floor or by a named
capability that also needs a token scope; the table is in
[security.md](security.md#roles-and-capabilities-033) and a test keeps it equal
to `internal/domain/capability.go`. On every start without a superadmin the
server promotes one admin (the bootstrap login, else the oldest admin) and
writes `user.superadmin_promoted` to the audit.

### Visibility and sharing

Every note, decision, attempt and handoff on the server is `private`, `project`
or `org`; existing rows read as `project`. The store filters by visibility
before ranking and `LIMIT`, in search, lists, revisions and the event stream.
Owners share through `POST /v1/records/{kind}/{id}/share` (and the matching
session and takeaway routes); there is no CLI share command. See
[security.md](security.md#visibility-033).

### Sessions, transcripts, tokens and machines

`brain login --server <url>` and `brain login --device` enrol the machine and
store a token bound to it. Session hooks upload work sessions and their events
to `/v1/sessions` at the level of the server policy; a write that cannot be
delivered waits in the client outbox. Transcript upload is off unless
`capture.transcript_upload` is on and `capture.level` is `full`. See
[deploy.md](deploy.md#work-sessions).

### Settings and the audit of reads

`GET /v1/settings` (admin) and `PUT /v1/settings/{key}` (superadmin) manage
typed keys for visibility defaults, capture, reflection, retention, datasets
and access (`access.audit_admin_reads`, `access.require_reason`). An admin's
read of another user's private data writes the audit of reads first and fails
closed (`503 audit_unavailable`); with `access.require_reason` on it needs an
`X-Access-Reason` header. See [deploy.md](deploy.md#server-settings).

### Relations, takeaways and proposals on the server

Relations, takeaways and per-user proposals are stored on the server, so
`brain relation judge`, `brain reflect`, `brain takeaway` and single `brain promote`
work in server mode against `/v1/relations`, `/v1/takeaways` and
`/v1/proposals`. Takeaways carry a visibility (`visibility.takeaways`,
default `private`). See
[security.md](security.md#relations-takeaways-and-proposals-on-the-server-033).

### Graph, logs and hook health

- `GET /v1/graph` returns the knowledge graph of what the caller may read; an
  admin's `scope=org` adds `user` and `machine` nodes. The export schema and the
  local API document list both kinds and `idea` in `stats.unavailable_kinds`
  ([graph-export.md](graph-export.md)).
- `GET /v1/logs` and `GET /v1/logs/stream` read a redacted in-memory ring of
  the last 5000 records or 8 MiB (admin).
- `GET /v1/hooks/health` shows machines whose hooks stopped reporting.

See [deploy.md](deploy.md#server-logs-and-hook-health).

### LvEF export and import

`brain export --out me.zip` and, for a superadmin, `brain import --from
archive.zip` run against the server through `POST /v1/export` and
`POST /v1/import`. The export is streamed, bounded and verified on the client
before it is kept; other users' private records are audited first. See
[deploy.md](deploy.md#export-and-import-lvef).

### Backlog in the agent loop

- `brain plan [project]` shows the backlog: in work, next, from agents,
  unconfirmed and stuck claims.
- `brain idea match` ranks the backlog against a task with the lexical index
  only; `start` claims an idea, `release` frees it, `defer` lets an agent
  session add an unreviewed idea with a one-line reason (at most 5 per
  session), `done --session` records an unconfirmed agent completion, and the
  owner runs `confirm` and `accept`.
- The session-start hook prints a `## Backlog` block inside a project; the
  first prompt of a session prints the related backlog
  ([hooks.md](hooks.md#backlog-at-session-start-and-the-first-prompt)).
- MCP `brain_idea` gains `match`, `start`, `release`, `defer`, `confirm`,
  `accept` and `plan`; the tool count stays 21.
- The local API (the owner) adds `GET /v1/ideas/plan` and the `start`,
  `release`, `confirm` and `accept` routes ([localapi-v1.md](localapi-v1.md)).
- A merge driver `lv24-ideas` merges concurrent idea edits key by key.

The full contract is [ideas-contract.md](ideas-contract.md); the agent rules
are [agents-backlog-rules.md](agents-backlog-rules.md).

## Compatibility and upgrade notes

- **Server migrations `0012` to `0020` are forward-only.** A 0.32 server is
  at schema 11; the 0.33 server applies the nine migrations in one start, only
  with `BRAIN_DATABASE_BACKUP_CONFIRMED=1`. A 0.32 image refuses the new
  schema, so a rollback restores the backup. Run `deploy/backup.sh` first; see
  [runbook.md](runbook.md#upgrade-a-server-to-033).
- **Data repositories stay readable by 0.32 engines.** Data schema stays 1
  and the local index stays at schema 14. The idea files gain three optional
  frontmatter keys (`claim`, `completion`, `deferred`), omitted when unset
  ([schema-compat.md](schema-compat.md#idea-backlog-keys-033)). A 0.32 engine
  reads such a file exactly as the same file without the keys. When it
  rewrites the idea (a status or field edit) it drops them: the claim is lost
  (the idea is free again), the completion record is lost (it reads as an
  old-style done idea) and the deferred marker is lost (it reads as an
  ordinary agent-origin idea, still unreviewed). It merges idea files as plain
  text. Upgrade every machine that shares the data repository before agents
  use the backlog.
- **Merge driver downgrade.** A repository whose `.gitattributes` names
  `lv24-ideas` and whose git config points at a 0.32 binary gets exit 2 from
  the driver; git keeps both sides as an ordinary conflict.
- **Local API** additions are additive. The graph contract gains the enum
  values `user`, `machine` and `idea`; `localapi-v1` now states that a client
  treats an unknown enum value as opaque.
- **Settings defaults** keep sessions and takeaways `private` and records
  `project`, as before 0.33.

## Known limits

- Reflection stays client-side: the server stores takeaways and enforces
  `reflection.mode` on the declared origin, but has no reflect route and no
  in-server worker (`reflection.worker` is stored and not read).
- In server mode `brain promote --reopen` and bulk `--source` exit 2, and
  `brain digest --source` stays local and git mode only.
- LvEF archives do not carry relations, takeaways or proposals.
- Ideas and memos stay local and git mode only; every idea command and
  `brain plan` answer "not supported" in server mode.
- Multi-replica deployment is unsupported: the event broker, login rate
  limiter, log ring and dataset download links are per process.
- There is no web console yet: the device-flow approval page and the admin UI
  arrive with a later release; until then use the API.

## Validation

To be filled in on the release tree.

## Upgrade

To be filled in on the release tree. The server part is in
[runbook.md](runbook.md#upgrade-a-server-to-033).
