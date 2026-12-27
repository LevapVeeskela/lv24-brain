# Project status and release history

Last verified: 2026-12-13. This page is the single home for release state, shipped capability,
known gaps and the roadmap. The product front door is [../README.md](../README.md); the system
design is [ARCHITECTURE.md](ARCHITECTURE.md).

## Release state

| Item | Value |
|---|---|
| Engine version | `0.34.0` |
| Release source | [`85fa341`](https://github.com/LevapVeeskela/lv24-brain/tree/v0.34.0), [CI passed](https://github.com/LevapVeeskela/lv24-brain/actions/runs/49141793502) |
| npm | [`lv24-brain@0.34.0`](https://www.npmjs.com/package/lv24-brain/v/0.34.0), tagged `latest` |
| PyPI launcher | [`lv24-brain==0.34.0`](https://pypi.org/project/lv24-brain/0.34.0/) |
| GitHub Release | [v0.34.0](https://github.com/LevapVeeskela/lv24-brain/releases/tag/v0.34.0), published 2026-12-13 |
| Go | 1.27 (`go.mod`) |
| Data schema | 1 (Markdown + YAML frontmatter) |
| Local index schema | 14 (SQLite FTS5; 12 adds sessions, 13 the takeaway projection, 14 the identity map; one automatic rebuild on first open) |
| Postgres schema | 23 (server mode; 0.32.0 is at 11) |
| MCP profile | `lv24`, 21 tools plus `memory://` resources |
| Server image | `ghcr.io/levapveeskela/lv24-brain-server:0.34.0` (`linux/amd64`, `linux/arm64`) |
| Docs site | [0.34.0 in English, Russian and Chinese](https://brain.lv24.by/) |
| License | Apache-2.0 |

## Release 0.34.1

[Console navigation and search scope](release-0.34.1.md). The API, access rules and schemas stay unchanged.

## Release 0.34.0

Engine 0.34.0 also covers the work planned as 0.33; that number was not published, so 0.32.0 is
the previous release. The notes, with compatibility and upgrade steps, are in
[release-0.34.0.md](release-0.34.0.md). Postgres moves from schema 11 to 23 (migrations `0012` to
`0023`, forward-only); data schema 1, local index schema 14 and the 21 MCP tools are unchanged.

- **Corporate server (S4).** The `superadmin` role and capability table, per-record visibility and
  sharing, enrolled machines with machine-bound tokens, work sessions with events and transcripts,
  runtime settings with an audit of reads, relations, takeaways and proposals in server mode, the
  knowledge graph, server logs, hook health and LvEF export and import over the API. See
  [security.md](security.md#roles-and-capabilities-034) and [deploy.md](deploy.md).
- **Training datasets (S6).** `brain dataset`, `brain export --scrub` and server dataset jobs with
  per-user consent. See [datasets.md](datasets.md).
- **Backlog in the agent loop (S9).** `brain plan`, `brain idea match|start|release|defer|confirm|accept`,
  the backlog blocks of the session hooks and the `lv24-ideas` merge driver. See
  [ideas-contract.md §19](ideas-contract.md#19-backlog-in-the-agent-loop-034).
- Migration 0021 repairs a schema that 0020 left without `users_dataset_consent_check` (0020
  skipped it when another schema of the same database already had a constraint of that name); 0020
  itself is unchanged.
- **Web console (S5).** `brain-server` embeds a browser console at `/` (`BRAIN_CONSOLE=off` disables it) with cookie-mode sign-in on `POST /v1/auth/login|refresh|logout`, `GET /v1/auth/methods` and capabilities in `GET /v1/auth/me`; the pages and their limits are described in [console.md](console.md) ([deploy.md](deploy.md#web-console), [security.md](security.md#web-console-sign-in-034)). Proposals are promoted in one server transaction by `POST /v1/proposals/{id}/promotion`, which `brain promote` in server mode uses with a fallback to the step-by-step flow against older servers ([security.md](security.md#server-side-proposal-promotion-034)).
  - Behaviour change: an unknown route now answers the JSON `404` envelope instead of Go's plain-text `404`; clients must branch on the status code, not the body.
  - Behaviour change: `user.authSource` in `GET /v1/auth/me` is the account's source (`local`, `oidc`) instead of `jwt`/`api_token`; the sign-in method stays in the top-level `authSource` ([deploy.md](deploy.md#api-changes-for-the-console-034)).
  - Accounts can be disabled (`POST /v1/users/{id}/disable|enable`, migration `0022`, Postgres schema 22); `GET /v1/users` and `GET /v1/projects` filter and page with a `total`; `GET /v1/users/{id}/stats` is an audited admin read ([security.md](security.md#disabled-accounts-034)).
  - For the admin pages (migration `0023`, Postgres schema 23): setting versions with a `409` write guard, log paging (`before`/`after`) and stream resume with a per-process ring epoch and explicit gap and reset events, retention job state and bounded, cached table counts in `GET /v1/admin/status`, single-use links for exports and an audit CSV, an import plan hash (`409 plan_changed`), `GET /v1/datasets/recipes` and `GET /v1/projects?access=` ([security.md](security.md#download-links-audit-csv-plan-binding-and-setting-versions-034)).
  - Behaviour change: `GET /v1/search` items use the documented camelCase keys (`id`, `projectId`, ...) instead of Go field names; every released CLI decodes both, raw-HTTP scripts must switch ([deploy.md](deploy.md#api-changes-for-the-console-034)).
  - Closed for the console: pages of record and session lists no longer shrink after quarantined or unreadable rows; `createdBy=me` on the list routes and search (`user=me`, `userId=me` on hooks health); `X-Access-Reason-Encoded` for non-Latin reasons; relations of an `org` record for readers without project access; `GET /v1/stats/mine` and `GET /v1/admin/status` (schema version).

## Release 0.32.0

Engine 0.32.0 is one release for the work planned as 0.29.1, 0.30, 0.31 and 0.32; those intermediate
numbers were not published, so 0.29.0 is the previous release. The notes, with compatibility and
upgrade steps, are in [release-0.32.0.md](release-0.32.0.md). No desktop release pairs with it yet;
the local API changes are additive.

- **Fixes.** Incremental, single-flight index repair (`index/repair.lock`) and a truthful freshness
  stamp after `brain sync`; the Compose file passes the OIDC role mapping and token TTL variables.
- **Sessions and hooks.** Session records (`projects/<id>/sessions/`), a `capture` block (default
  `metadata`), a machine-local event log, `brain session event` with a fast path, wider hooks for
  Claude Code, Codex and OpenCode, `[checkpoint]` handoffs at compaction, MCP `brain_session`, a
  server-mode outbox. See [hooks.md](hooks.md).
- **Reflection and takeaways.** `brain_reflect` and `brain reflect`, person-only review with
  `brain takeaway`, `## Lessons` at session start, the `lessons` context layer, an opt-in background
  worker. See [reflection.md](reflection.md).
- **Unify.** Eight memory sources, the memory digest, the identity map, bulk promotion and review,
  `brain unify report|verify|relations`, an opt-in embedding sidecar and hybrid search (off by
  default), `brain graph export`, `brain eval --corpus`. See [import-memory.md](import-memory.md).

## Requirements

- No Go toolchain is needed to run a release binary.
- Go 1.27 or newer builds the engine from source.
- Git is required only for `git` mode and source checkouts.
- Docker with Compose v2 is optional and only for the server deployment files.
- Node.js 18 or newer is required for the npm package and the PyPI launcher.

## Shipped capability

| Area | State |
|---|---|
| CLI | `init`, `doctor`, `onboard`, `open`, `project`, `bootstrap`, `context`, `note`, `decision`, `attempt`, `handoff`, `idea`, `memo`, `status`, `review`, `duplicates`, `consolidate`, `promote`, `sync`, `index`, `search`, `get`, `timeline`, `eval`, `journal`, `event`, `hooks`, `config`, `discover`, `graphs`, `code`, `agents`, `state`, `record`, `prompt`, `relation`, `links`, `catchup`, `digest`, `unify`, `graph`, `session`, `reflect`, `takeaway`, `mcp`, `connector`, `connection`, `agent`, `migrate`, `export`, `import`, `dataset`, `secret`, `login`, `logout`, `password`, `token`, `serve`, `update`, `completion`. `brain help` is authoritative; the docs site has the [CLI reference](https://brain.lv24.by/reference/cli/). |
| Storage | `fsstore`: Markdown + YAML frontmatter, atomic writes, `registry.json`, per-project state/notes/decisions/attempts/handoffs/ideas/memos/sessions/takeaways, machine-local proposals, local raw zone. Data schema 1. |
| Ideas | One Markdown file per idea under `projects/<id>/ideas/` (data schema 1): statuses `open`/`doing`/`done`/`dropped`/`someday`, timed `due_at` or all-day `due_date`, priority, tags, reminder lead, reversible trash and problem rows for conflicted files. CLI `brain idea`, MCP `brain_idea`, local API `/v1/ideas`, a capped session-start block and a one-way `.ics` export. Since 0.34 the ideas are the project backlog agents work with ([ideas-contract.md §19](ideas-contract.md#19-backlog-in-the-agent-loop-034)): `match`, claims (`start`/`release`, stale after 3 days), `defer` (agent-written, unreviewed until `accept`), agent completions with a commit (unconfirmed until `confirm`), `brain plan`, a project backlog block at session start, related ideas on the first prompt and the `lv24-ideas` merge driver. Local and git modes only. |
| Local search | SQLite FTS5 index (`index/brain.db`, schema 14), English and Russian word-form prefix matching, `--since`, validity filters, support tiers (`supported` / `related` / `none`), ranked signals, `--explain` and the `idea` kind with due/priority filters. Raw items are opt-in. |
| Embedding sidecar (0.32) | Opt-in `embeddings` block: `brain index --vectors` and a `brain agent` loop embed records into `index/vectors.db` (int8, separate SQLite file, derived) through an OpenAI-compatible `/embeddings` endpoint, loopback by default; foreign vectors of the memory sources that read vectors are reused when the space is equal (or differs only by normalisation); the memory digest uses them as a cosine dedup signal (0.92) without sending item text. Search reads it only with `search.hybrid: on` or `brain search --hybrid` (off by default). See [embeddings.md](embeddings.md). |
| Git sync | `fetch`, `pull --rebase`, commit, optional push, `--status [--json]`, `--watch`; interprocess lock, retry with backoff, never force-push, exit 3 on conflict; deterministic merge drivers for state, notes, registry, raw items, takeaways and (0.34) ideas; conflict artifacts are committed. |
| Server | Single Go binary on `net/http`; health/readiness/version/OpenAPI; JWT access + rotating refresh; API tokens with scopes and project allow-lists; OIDC PKCE/state/nonce; roles `superadmin`/`admin`/`member`/`viewer` with named capabilities; per-project ACL; per-record visibility; enrolled machines and work sessions; runtime settings and the audit of reads; relations, takeaways, proposals, graph, logs, hook health, LvEF export/import and dataset jobs over the API (0.34); audit log; SSE with `Last-Event-ID` and single-use tickets; Postgres schema 23 with forward-only migrations; in-memory fallback for development. |
| Web console (0.34) | Embedded in `brain-server` at `/` (`BRAIN_CONSOLE=off` turns it off): cookie sign-in for browsers, the member pages and, by role, the admin and super-admin pages, in English, Russian and Chinese. See [console.md](console.md). |
| MCP | `brain mcp` over stdio, profile `lv24`, 21 tools: open/context/search/record/catchup/review/projects/graph/session/capabilities (read), note/decision/attempt/handoff (append), code/idea/memo/reflect (mixed; read-only keeps 14 tools), state/judge/prompt (destructive). Protocol 2026-07-28 and 2025-06-18. |
| Connectors | Native item-level sources: `folders`, `jira`, `confluence`, `linear`, `slack`, `notion`, `sentry`, `postgres-schema`, `sqlite-schema`, `rss`, `web`, `mcp`, and the memory sources `memory-jsonl`, `chroma`, `sqlite-vec`, `claude-memory`, `engram`, `qdrant`, `pgvector` and `mem0` (0.32; read-only, see [import-memory.md](import-memory.md)); legacy read-only GitHub/GitLab/IMAP adapters. Per-connection checkpoints, bounded responses, no inferred deletes, raw zone local-only by default unless explicitly shared. |
| Memory import and unify report (0.32) | `brain digest --source` with a memory rule and three duplicate checks plus an already-imported check through the identity map (including legacy `engram:<sync id>` ids); promoted imports are quarantined (`origin: import`, `reviewed: false`). `brain unify report [--source] [--project] [--json]` is read-only: items, last run, digest dry run, proposals by status, vectors reused / re-embedded / not embedded; local and git mode only. `brain unify verify --source` checks an import with numbers (store count against raw items and recorded skips, a clean newest run, a sample of promoted records, the store fingerprint; `--expect-stage proposed|promoted` fails an unfinished migration) and writes nothing. `brain promote --source` and `brain record review --source` promote and review one memory connection in bulk; records stay quarantined until reviewed; time per record grows with the size of the project. `brain promote --reopen` (one proposal or `--source`) puts a promoted proposal whose record is no longer live back to pending, so a rolled-back import can be promoted again. See [import-memory.md](import-memory.md). |
| Background agent | `brain agent`: foreground engine with one process per data dir, persisted schedules, bounded workers, watchdog, rotating redacted logs, and the authenticated desktop local API (SSE run logs, connections, projects, memory routes, merge, digest, sync, update, shutdown). |
| Session hooks (0.32) | `brain agents sync --hooks` installs Claude Code SessionStart, SessionEnd, UserPromptSubmit, PostToolUse, PostToolUseFailure, PreCompact, Stop and SubagentStop; Codex SessionStart, Stop, SessionEnd, UserPromptSubmit, PostToolUse, PreCompact and SubagentStop; the OpenCode plugin sends start, end, prompt (V2 only), tool and compaction. `--hooks-events` selects a subset that later syncs keep (`--hooks-events default` drops it); `brain hooks status --agents` and `brain doctor` report installs that predate the new events. See [hooks.md](hooks.md). |
| Reflection and takeaways (0.32) | Kind `takeaway` (`projects/<id>/takeaways/`, `global/takeaways/`, merge driver `lv24-takeaways`). MCP `brain_reflect` (`prepare`, `submit`, `feedback`, `list`) and CLI `brain reflect` submit proposals as `origin: agent`; only a person changes a status (`brain takeaway`, local API `/v1/takeaways`). Accepted takeaways show in `## Lessons` at session start and the `lessons` context layer; the Claude Code and Codex `Stop` hooks ask once per session; an opt-in worker (`reflection.mode: worker|both`) reflects through an OpenAI-compatible or Anthropic endpoint. Local and git mode only. See [reflection.md](reflection.md). |
| Training datasets | `brain dataset recipes\|build\|inspect` in `local` and `git` modes (no MCP tool): 7 recipes, 5 JSONL formats (`chat`, `alpaca`, `sharegpt`, `dpo`, `triplets`), deterministic group-preserving splits, PII/credential scrubber (`--strict`), integrity inspection, and per-project `dataset: allow\|deny` consent in `registry.json` (`brain project set <id> --dataset allow`). In `server` mode (0.34) `brain dataset build` runs a server job with per-user consent. See [datasets.md](datasets.md). |
| Desktop | `localapi-v1` is frozen and additive; the Tauri desktop app lives in the separate `lv24-brain-desktop` repository (1.9.0 pairs with engine 0.29.0). |
| Distribution | npm `lv24-brain` with platform packages; PyPI thin launcher that delegates to the same npm version; signed Windows PowerShell/BAT and macOS/Linux bash installers; GitHub Releases; GHCR server image; `brain update` with Ed25519-signed manifest, SHA-256 verification and rollback. |
| Migration | `brain migrate` imports legacy `.brain` knowledge (idempotent, dry-run, backup manifest, rollback), and engram import is supported. |

## Known gaps

- **A manual downgrade to 0.29.0 or older with session hooks installed blocks Claude Code.** A 0.29.0 binary
  answers the new `session event` hooks with a usage error and exit 2, which Claude Code reads as
  "block". `brain update --rollback` reduces the hooks to start/end first; before an older install or
  a copied binary run `brain agents sync --hooks --hooks-events start,end`
  ([hooks.md](hooks.md#downgrade-and-rollback)).
- **Server auto-update is not implemented.** Upgrade by replacing the image.
- **Multi-replica server deployment is unsupported.** The SSE broker, login rate limiter, log ring
  and single-use download links are per process even with durable Postgres tokens.
- **Server raw items require Postgres.** The in-memory development store returns `unsupported` for
connector runs instead of discarding output. The server has no Markdown import/export route; the
only server Markdown export is one connector run. `brain export` and `brain import` also run in
server mode through the API, for notes, decisions, attempts and handoffs only (ideas and memos are
skipped).
- **`brain sync` and `brain index` are local/git only.** In server mode the API is the sync path and
  search goes through `GET /v1/search`; the only server-mode sync is `brain sync --outbox`, which
  replays the session-hook writes queued while the server was unreachable (since 0.32.0).
- **There is no CLI OIDC flow.** `brain login` supports local accounts; OIDC is browser-based.
- **Curation is local and rule-based.** `brain digest --source` reads already-stored items and writes
  machine-local, git-ignored proposals; `brain promote` is the only path into curated records. There
  is no scheduled digest and no proposal merge/trash. On a 0.34 server proposals are per user on the
  server; one proposal is promoted, dismissed or snoozed there, `--reopen` and bulk `--source` exit 2.
- **Raw context is local/git only.** `brain context --raw` and raw search paths require an exact
  grant in `context-allow.json`; server mode never returns raw items to viewers or members.
- **Providers never infer deletes.** A missing item is not a tombstone unless the upstream reports
  one.
- **Phase 1 connector limits.** `folders` reads Markdown/text/RST/HTML only; Jira Data Center and
  Confluence page-offset backfills can miss an item updated during a long pass; Slack reads only
  listed channels and needs a user token for older edits; Notion has no `updated_since`; Sentry
  fetches at most three newest events per issue; schema sources read catalogs only; RSS/web never
  infer deletes; the `mcp` source is recent-results-only.
- **Relations are store-and-index only.** Typed relations and the judged graph are persisted and
  projected, but no read path uses them for neighbour navigation yet; `brain timeline` and the
  context `linked` layer still follow `[[id]]` links.
- **Merge is CLI-only.** `brain record merge` plans, applies and rolls back in local/git mode; no MCP
  tool and no server-mode route apply, trash or hard-delete records.
- **Ideas are local/git only.** Server mode returns `unsupported` for every ideas route and CLI
  action, including the 0.34 backlog actions and `brain plan`, and the session hooks print no
  backlog; the domain model is ready for a later Postgres table. The `lv24-ideas` merge driver
  (0.34) merges concurrent edits key by key; a body or invalid-result conflict stays a git
  conflict, and a committed conflicted file is reported as a problem row.
- **Backlog rules assume 0.34 everywhere.** A 0.32 engine reads ideas with claims or deferred
  markers but drops those keys when it rewrites the file, and merges idea files as text. The agent
  session id is a marker, not a credential: the rules keep agents from acting for the owner by
  mistake, not against a hostile caller. The local API is the owner: it reads the new keys and
  serves the owner's backlog routes (`GET /v1/ideas/plan`, start, release, confirm, accept), but no
  agent-only action (`defer`, `match`).
- **Idea reminders are desktop-only.** The scheduler runs while the desktop app is open or in the
  tray; quitting the app stops reminders, and a missed trigger becomes one digest on the next
  launch. `.ics` is a one-way file export, not a calendar subscription, and there is no two-way
  Google/Apple/CalDAV sync.
- **Memos are local/git only.** Server mode has no memo store: the CLI reports `unsupported`, the
  local API answers `400 unsupported` and MCP refuses the call. There is no purge: removing a
  trashed memo for good is a manual file operation.
- **`brain project set --dataset` stays local and git mode only**, because a server uses per-user
  consent ([datasets.md](datasets.md)).
- **Hook health has no hook error or outbox depth.** `GET /v1/hooks/health` reports only
  `last_seen` and the engine version; clients send nothing else.
- **No `created_by` index.** Notes, decisions, attempts and handoffs have none, so
  `GET /v1/stats/mine` and `createdBy` lists and search scan those tables. The index needs a
  forward-only migration and is planned with the next schema change.
- **Some answers have no response schema.** The takeaway, proposal, token, member, audit and review
  answers have none in `openapi.json` (listed with reasons in `openapi_shapes_test.go`).
- **No device approval page.** `brain login --device` prints a link to `<server>/device`, which the
  0.34 console does not have (the link lands on "Page not found"); approve the code with
  `POST /v1/auth/device/approve` from a login session ([cli.md](cli.md#agent-surfaces)).
- **Reflection on a server is client-side.** There are no `/v1/reflect` routes and no server-side
  reflection worker; `reflection.worker` is stored only, and `reflection.mode` is enforced on the
  origin a client declares ([deploy.md](deploy.md)).
- **LvEF does not carry relations, takeaways or proposals.** A server export names them in
  `scope.omittedKinds` instead; carrying them needs a format change ([exchange.md](exchange.md)).
- **Browser refresh is strict.** Two tabs refreshing with one cookie at once look like a replay and
  revoke the family (both tabs signed out). Browser clients must serialise refresh across tabs (the
  console does); there is no server grace window.
- **Web console limits (0.34).** Single sign-on is tested at the API level only, not in
  the browser suite; the graph frame rate at the 5,000-node cut is not verified; capture health
  cannot show the last hook error or the outbox size (clients do not send them); the Settings page
  needs `settings.manage`, so administrators, who hold `settings.read`, have no read-only page; the
  console has no delete-user action, cannot mint a token for another user and shows no full session
  transcript ([console.md](console.md#limits-and-known-gaps)).

## Roadmap

| Item | State |
|---|---|
| Ideas and memos follow-ups | Server-mode storage for ideas and memos, the Desktop UI for the backlog routes the local API serves since 0.34, OS-scheduled reminders, stored attribution on proposals and live calendar subscriptions are candidates after 0.29.0. None has a date. |
| Later | Server auto-update, multi-replica coordination, richer relation navigation, scheduled digest/merge for proposals. No dates committed. |

## Release history

| Release | Theme |
|---|---|
| [0.34.1](release-0.34.1.md) | Console project handoffs and search scope |
| [0.34.0](release-0.34.0.md) | Corporate server, training datasets, the backlog in the agent loop, the web console; includes the unpublished 0.33 |
| [0.32.0](release-0.32.0.md) | Sessions and hooks, reflection and takeaways, unify (memory importers, identity map, embedding sidecar, graph export); includes the unpublished 0.29.1, 0.30 and 0.31 |
| [0.29.0](release-0.29.0.md) | Notes widget memos, ideas snooze/review/propose, session attribution |
| [0.28.0](release-0.28.0.md) | Ideas: an agent-first TODO layer |
| [0.27.2](release-0.27.2.md) | No console windows from background helpers |
| [0.27.1](release-0.27.1.md) | Review before retirement |
| [0.27.0](release-0.27.0.md) | Honest retrieval and index integrity |
| [0.26.3](release-0.26.3.md) | Connector checkpoint recovery, wider background budget |
| [0.26.2](release-0.26.2.md) | Native connector redirects, background run budget |
| [0.26.1](release-0.26.1.md) | Hidden Windows tasks, moved repositories |
| [0.26.0](release-0.26.0.md) | Ranking, budgets, time and identity |
| [0.25.0](release-0.25.0.md) | Second-brain correctness |
| [0.24.0](release-0.24.0.md) | Path provenance backfill |
| [0.23.0](release-0.23.0.md) | Desktop git sync, machine provenance, onboarding |
| [0.22.2](release-0.22.2.md) | Postgres migration and provenance fix |
| [0.22.1](release-0.22.1.md) | `sync --watch` and the three-machine proof |
| [0.22.0](release-0.22.md) | PII untrack, legacy profile removal, auto-sync |
| [0.21.0](release-0.21.md) | Consolidation, review routes, multi-machine hardening |
| [0.20.0](release-0.20.md) | State provenance, server review, pin/unpin, LvEF exchange, graph surprises |
| [0.19.0](release-0.19.md) | Python extraction, graph analytics, tags and snooze |
| [0.18.0](release-0.18.md) | Code graph, one MCP, durable memory |
| [0.17.0](release-0.17.md) | One MCP surface, engram-compatible memory |
| [0.16.0](release-0.16.md) | Memory quality |
| [0.15.0](release-0.15.md) | Correctness, multi-writer, one protocol |

## Verification

CI (`ci.yml`) runs four free-tier jobs on GitHub-hosted runners: `test` (gofmt, vet, `go test`,
builds, JS syntax, Compose config), `postgres` (integration tests against `postgres:16-alpine` with
skip guards), `race` (`go test -race`, pushes only), and `release-check` (GoReleaser snapshot and
asset/manifest validation). Release (`release.yml`) runs GoReleaser on `v*` tags, writes
`checksums.txt` and `release.json`, signs the manifest, and never overwrites an existing release.

For a local check:

```sh
go test ./...
go vet ./...
gofmt -l .
```

The retrieval metric run (`brain eval`) is local, not a CI gate. Postgres integration tests need
`BRAIN_TEST_DATABASE_URL`.

## Security boundary

- Public repository: product code, docs, templates, installers and tests only.
- Private repository or local data directory: brain content and approved mail/connector data.
- Never commit secrets, tokens, passwords, indexes, databases or backups.
- Connector and server credentials resolve from the environment or the OS secret store at runtime;
  they are never written to `brain.yaml`.

See [security.md](security.md) for the full model.
