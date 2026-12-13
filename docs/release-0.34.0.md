# Release 0.34.0 - Corporate server, training datasets, the backlog in the agent loop and the web console

Status: release 0.34.0, 2026-12-13. The previous published release is
[0.32.0](release-0.32.0.md).

## Summary

Engine 0.34.0 also covers the work planned as 0.33. The number 0.33 was never
published; coming from 0.32.0 you get all of it at once.

- **Corporate server (S4).** The server gains a `superadmin` role and a
  capability table, per-record visibility and sharing, enrolled machines with
  machine-bound tokens, work sessions with events and transcripts, runtime
  settings with an audit of reads, relations, takeaways and proposals in server
  mode, the knowledge graph, server logs, hook health and LvEF export and
  import over the API.
- **Training datasets (S6).** `brain dataset`, `brain export --scrub` and
  server dataset jobs with per-user consent; see [datasets.md](datasets.md).
- **Backlog in the agent loop (S9).** Ideas become the project backlog that
  agents read, take from and add to, and the owner reviews with `brain plan`.
- **Web console (S5).** `brain-server` serves a browser console at `/` on the
  same origin as the API: sign-in, the pages every user has and, by role, the
  admin pages. The server gains what the console needs: cookie sign-in for
  browsers, disabling accounts, list paging with totals, setting versions, log
  cursors, single-use download links, an import bound to its dry run and a
  status report.
- **Fixes**: takeaway ids no longer overflow, record merge no longer writes a
  relation from a record to itself, and marker files no longer fail under
  concurrent writers on Windows.

Postgres moves from schema **11** (0.32.0) to **23** through twelve
forward-only migrations (`0012` to `0023`). Data schema stays **1**, the local
index stays at schema **14** and the MCP profile stays at **21** tools.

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
- **Marker files under concurrent writers.** The ignore files of proposals and
  prompts and the connector publish policy go through one helper: one writer
  per path in a process, no write when the content is already right, an atomic
  write and a read retry on Windows sharing errors. Concurrent proposal writes
  on a fresh store failed with a sharing violation on Windows; a write that
  loses to another process now succeeds when the file already holds acceptable
  content. The prompts ignore file is written atomically.
- **Concurrent proposal reads on Windows.** Proposal reads retry briefly when
  a sharing violation occurs during atomic replacement, so parallel reopen
  and promote calls can reach the proposal lock and check its current state.

### Roles and capabilities

A global `superadmin` role above `admin` manages admins, server settings and
org-wide export and import. Routes are gated by a role floor or by a named
capability that also needs a token scope; the table is in
[security.md](security.md#roles-and-capabilities-034) and a test keeps it equal
to `internal/domain/capability.go`. On every start without a superadmin the
server promotes one admin (the bootstrap login, else the oldest admin) and
writes `user.superadmin_promoted` to the audit.

### Visibility and sharing

Every note, decision, attempt and handoff on the server is `private`, `project`
or `org`; existing rows read as `project`. The store filters by visibility
before ranking and `LIMIT`, in search, lists, revisions and the event stream.
Owners share through `POST /v1/records/{kind}/{id}/share` (and the matching
session and takeaway routes); there is no CLI share command. See
[security.md](security.md#visibility-034).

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
`X-Access-Reason` header (or `X-Access-Reason-Encoded` for non-Latin text).
See [deploy.md](deploy.md#server-settings).

### Relations, takeaways and proposals on the server

Relations, takeaways and per-user proposals are stored on the server, so
`brain relation judge`, `brain reflect`, `brain takeaway` and single `brain promote`
work in server mode against `/v1/relations`, `/v1/takeaways` and
`/v1/proposals`. Takeaways carry a visibility (`visibility.takeaways`,
default `private`). In server mode `brain promote` uses
`POST /v1/proposals/{id}/promotion`, which writes the record, the promoted
mark and the audit row in one transaction, and falls back to the step-by-step
flow against an older server. See
[security.md](security.md#relations-takeaways-and-proposals-on-the-server-034)
and [security.md](security.md#server-side-proposal-promotion-034).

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

### Training datasets

`brain dataset recipes`, `build` and `inspect` turn curated records, takeaways
and hooked sessions of consented projects into deterministic, scrubbed JSONL
datasets; `brain export --scrub` scrubs an LvEF export the same way. In server
mode `brain dataset build` runs as a server job with per-user consent and
downloads the verified result through a single-use link; `brain project set
--dataset` stays local and git mode only. There is no MCP tool for datasets.
See [datasets.md](datasets.md).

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

### Web console

The guide is [console.md](console.md).

- **Where it is served.** The console is built from `web/console` and embedded
  into `brain-server`, the Docker image and the `brain-server` binaries of the
  GitHub release, so there is no second service. It answers at `/` on the same
  port and origin as the API; every API and probe route keeps precedence.
  `BRAIN_CONSOLE=off` turns it off (`/` then answers `404`), and
  `--build-arg CONSOLE=off` builds an API-only image. A plain `go build`
  serves a placeholder page at `/`. See [deploy.md](deploy.md#web-console).
- **Sign-in.** Password and, when configured, single sign-on. The refresh
  token is an `HttpOnly`, `Secure`, `SameSite=Strict` cookie
  (`__Host-brain_rt`); the access token lives in memory only. A cookie request
  needs `X-Brain-Console: 1` and an `Origin` equal to the server's own
  origin, so the console needs HTTPS, one origin and no path prefix; behind a
  proxy set `BRAIN_PUBLIC_URL` to the address users type. See
  [security.md](security.md#web-console-sign-in-034).
- **Pages by role.** Every user: home, knowledge and records, sessions,
  takeaways, proposals, their graph, machines, API tokens, "Who looked at my
  data" and the account. Administrators add users, every machine, projects
  and access, every session behind the audited-read gate, the organisation
  graph, the audit log, the read audit, server logs, capture health and the
  server status. Super-administrators add settings, datasets and export and
  import. A viewer reads; on takeaways a viewer only votes.
- **Languages and themes.** English, Russian and Chinese, switched in the top
  bar; Russian and Chinese are downloaded only when chosen. Themes System,
  Dark and Light; below 768 px tables become cards and dialogs open full
  screen.
- **What the browser keeps.** Two keys in web storage (language and theme),
  no token and no API data. Every response carries a strict Content Security
  Policy: no inline scripts or styles, no remote content, no framing.
  Dataset results, export archives and the audit CSV are downloaded through
  single-use links of the server; only the graph's PNG and JSON are built in
  the page.

### Server changes for the console

All are additive except the search keys, the JSON `404`, `user.authSource`
and the `visibility_not_allowed` code; `openapi.json` documents each, and
[deploy.md](deploy.md#api-changes-for-the-console-034) is the precise list.

- **Cookie sign-in for browsers.** `POST /v1/auth/login` with
  `"client": "web"`, the OIDC start with `client=web`, `POST /v1/auth/refresh`
  and `POST /v1/auth/logout` work with the refresh cookie;
  `GET /v1/auth/methods` names the sign-in methods and `GET /v1/auth/me`
  carries the caller's capabilities. Body tokens of the CLI work as before.
- **Disable and enable accounts.** `POST /v1/users/{id}/disable` and
  `/enable` (migration `0022`). Disabling ends every sign-in of the account at
  once and every credential then answers like an invalid one; nothing is
  deleted, and enabling restores the tokens that were not revoked. See
  [security.md](security.md#disabled-accounts-034).
- **Lists.** Record and session pages count what the caller gets (quarantined
  and unreadable rows are dropped before `limit`). `createdBy=me` on the list
  routes and search. `GET /v1/users` and `GET /v1/projects` search, filter
  (`access=restricted|open` on projects) and page with a `total`.
  `GET /v1/stats/mine` and the audited `GET /v1/users/{id}/stats` give counts.
- **Typed shapes.** Request and response bodies of the routes the console uses
  are documented in `openapi.json`, and drift tests keep them equal to the
  handlers.
- **Setting versions.** Every setting has a `version`; `PUT
  /v1/settings/{key}` with `expectedVersion` answers `409 conflict` with the
  current setting when someone changed it meanwhile (migration `0023`).
- **Log cursors.** `GET /v1/logs` pages with `before`/`after` and names the
  ring of this process start (`epoch`); `GET /v1/logs/stream` resumes after a
  position and sends `gap` and `reset` events, so a client never mixes the
  lines of two processes.
- **Single-use download links.** Dataset results, exports
  (`POST /v1/export/link`) and the audit CSV (`POST /v1/audit/csv-link`) are
  downloaded through links that work once and for 15 minutes, live in the
  server's memory and re-run every check of the direct route at download time.
  Each audit CSV download is itself audited and fails closed. See
  [security.md](security.md#download-links-audit-csv-plan-binding-and-setting-versions-034).
- **Import bound to its dry run.** The dry run of `POST /v1/import` returns a
  `planHash`; an import with it writes nothing and answers
  `409 plan_changed` when the archive, the options or the server's data no
  longer give the same plan.
- **Status report.** `GET /v1/admin/status` reports the build, readiness, the
  schema version, the last retention run (migration `0023`) and row counts of
  the main tables (capped at 100,000, cached for 20 seconds).
- **Other.** An unknown route answers the JSON `404` envelope instead of Go's
  plain-text `404`; `user.authSource` in `GET /v1/auth/me` is the account's
  source (`local`, `oidc`); `GET /v1/datasets/recipes` lists the recipes a job
  can use.

## Compatibility and upgrade notes

- **Server migrations `0012` to `0023` are forward-only.** A 0.32 server is
  at schema 11; the 0.34 server applies the twelve migrations in one start,
  only with `BRAIN_DATABASE_BACKUP_CONFIRMED=1`. A 0.32 image refuses the new
  schema, so a rollback restores the backup. Run `deploy/backup.sh` first; see
  [runbook.md](runbook.md#upgrade-a-server-to-034).
- **Raw-HTTP scripts.** `GET /v1/search` items use the documented camelCase
  keys (`id`, `projectId`, ...) instead of Go field names (`ID`,
  `ProjectID`, ...); the CLI of every release decodes both, a script reading
  the raw answer must switch. An unknown route answers the JSON `404`
  envelope; branch on the status code, not the body. `user.authSource` in
  `GET /v1/auth/me` is now `local` or `oidc`; how the request authenticated
  stays in the top-level `authSource`.
- **New environment variables** (six, all optional; see
  [deploy.md](deploy.md#environment)):
  - `BRAIN_DATA_DIR`: the server's file storage, work-session transcripts in
    `transcripts/` and dataset job files in `datasets/`. Compose sets
    `/var/lib/lv24-brain` on the `brain_data` volume; empty disables
    transcript uploads and dataset jobs (`503`).
  - `BRAIN_PUBLIC_URL`: the external origin (`https://host[:port]`, no path)
    for links the server hands out; set it behind a proxy, where the console
    needs it to equal the origin users type.
  - `BRAIN_MACHINE_IDLE_EXPIRY`: refuse a machine token whose machine was not
    seen for longer (`401 machine_expired`); default `2160h` (90 days), `0`
    disables, otherwise at least `1h`.
  - `BRAIN_CONSOLE`: `off` for an API-only server.
  - `BRAIN_CONSOLE_INSECURE_COOKIES`: plain-HTTP loopback test stands only.
  - `BRAIN_OIDC_DISPLAY_NAME`: the name on the console's single sign-on
    button.
- **Compose file.** The 0.32 `deploy/docker-compose.yml` does not pass these
  variables into the container, so setting them in `.env` alone does nothing
  (`BRAIN_CONSOLE=off` would be ignored, and without `BRAIN_DATA_DIR`
  transcripts and dataset jobs answer `503`). Replace it with the 0.34.0 file,
  or add the variables to your own service definition; the `brain_data`
  volume at `/var/lib/lv24-brain` is the same as in 0.32.
- **Reverse proxy.** `deploy/nginx.conf.example` is new in this release; 0.32
  had no proxy example. Compare your proxy against all of it: the
  work-session transcript upload (21 MiB body), export and import (65 MiB
  body, no buffering, 30-minute timeout), the dataset, export and audit CSV
  download links (no access log, since the query carries a single-use link;
  no buffering), both event streams (`/v1/events` and `/v1/logs/stream`, no
  buffering, 1-hour timeout), the console headers that must pass unchanged
  (`Origin`, `Cookie`, `X-Brain-Console`, `Set-Cookie`,
  `Content-Security-Policy`, `Cache-Control`), the forwarded headers, and
  `BRAIN_TRUSTED_PROXIES` set to the address the proxy connects from.
- **Data repositories stay readable by 0.32 engines.** Data schema stays 1
  and the local index stays at schema 14. The idea files gain three optional
  frontmatter keys (`claim`, `completion`, `deferred`), omitted when unset
  ([schema-compat.md](schema-compat.md#idea-backlog-keys-034)). A 0.32 engine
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
  `project`, as in 0.32.

## Known limits

The current gaps of the server, the backlog and the console are listed in
[status.md](status.md#known-gaps); the console's own limits are in
[console.md](console.md#limits-and-known-gaps). One of them matters on the
first day: `brain login --device` prints a link to `<server>/device`, but the
0.34 console has no such page, so the link lands on "Page not found".
Approve the code from a machine with a login session through
`POST /v1/auth/device/approve`, as [cli.md](cli.md#agent-surfaces) shows.

## What was not verified

- Single sign-on in a browser: it is tested at the API level only, not in the
  end-to-end suite.
- The graph's frame rate at its 5,000-node limit.
- The console in Firefox and Safari: the end-to-end suite runs in Chrome only.
- Touch devices: phone widths are checked in a desktop browser at 375 px, not
  on a real phone or tablet.

## Validation

The engine was tested on Windows and in a Linux container. The final console
checks ran on 2026-12-13:

| Check | Result |
|---|---|
| Go tests | Linux CI passed on the tagged commit. On Windows the suite passed across runs, with 1,198 top-level tests passing in the final `fsstore` and `app` rerun. |
| Postgres integration tests (one process) | pass, 261 top-level tests across the Postgres, server store and server packages, none skipped |
| Console `npm run check` | pass, 114 test files, 1,214 tests |
| Console end-to-end suite (`npm run e2e`) | pass, 28 tests on two local stands |
| CI on `main` | [4 of 4 jobs passed on `85fa341`](https://github.com/LevapVeeskela/lv24-brain/actions/runs/49141793502), including race detection and the GoReleaser build with the console embedded. |

## Upgrade

```sh
brain update --yes                # on every machine that writes to the data repository
brain doctor --fix                # registers the lv24-ideas merge driver; index schema 14
brain hooks status --agents       # the 0.32 hooks print the backlog; nothing to reinstall
brain mcp --list-tools --json     # 21 tools
```

On the machines, in this order:

1. Upgrade every machine that shares the data repository before agents use
   the backlog (the commands above). The local index keeps schema 14, so
   nothing is rebuilt.
2. For the agent rules of the backlog, copy the section of
   [agents-backlog-rules.md](agents-backlog-rules.md) into the shared
   `global/AGENTS.md` and run `brain agents sync`.

On the server, in this order (details in
[runbook.md](runbook.md#upgrade-a-server-to-034)):

1. Back up with `deploy/backup.sh` and wait for the restore check.
2. Replace `deploy/docker-compose.yml` with the 0.34.0 file, or add the six
   new variables to your own service definition.
3. Compare your reverse proxy with `deploy/nginx.conf.example` (every point
   under "Reverse proxy" above).
4. In `.env`, set `BRAIN_PUBLIC_URL` behind a proxy and, for a server
   without the console, `BRAIN_CONSOLE=off`; both are read at start.
5. Start the 0.34.0 image once with `BRAIN_DATABASE_BACKUP_CONFIRMED=1` to
   apply migrations `0012` to `0023`, then remove the variable.
