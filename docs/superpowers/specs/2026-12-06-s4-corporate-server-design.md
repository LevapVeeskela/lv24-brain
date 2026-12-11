# S4 — Corporate server: super-admin, private visibility, machines, server parity — design

- Date: 2026-12-06
- Status: **approved by the owner 2026-12-06** (program decisions Q1–Q10, recommended answers); the open questions at the end of this file proceed on their recommended defaults until the owner says otherwise
- Scope: engine and server 0.33
- Program: `2026-12-06-program-overview-and-audit.md`
- Uses the domain types of S1 (session, machine) and S2 (takeaway). The web interface is S5.

## 1. Intent

Server mode exists and is sound, but it is a shared project store: it has no notion of whose
session something is, does not know which machines connect to it, and lets every member of a
project read everything in it. The corporate variant needs three things on top: the server
remembers machines and sessions, ordinary users see only their own sessions and knowledge while
admins and super-admins see everything, and the record kinds the rest of this program adds work
on the server too.

## 2. Goals, non-goals, anti-goals

Goals

- G1. Role `superadmin` above `admin`, with a defined split of powers.
- G2. A `visibility` on every record and session: `private`, `project`, `org`.
- G3. Machine registry: enrolment, per-machine token, last seen, revoke.
- G4. Work sessions and their events stored on the server, owned by a user and a machine.
- G5. Takeaways, relations and proposals in Postgres, so reflection, review and the graph work
  in server mode.
- G6. A settings store editable at runtime, and a capture policy pushed to clients.
- G7. Reads of another user's private data by an admin are recorded and visible to that user.
- G8. A graph route with access filtering, a log route, and LvEF export/import over the API.
- G9. Existing deployments upgrade without losing access: old rows behave as they do today.

Non-goals

- Several organisations on one server, billing, multi-replica operation.
- Ideas and memos on the server (still candidates; see §11).
- SCIM. Group-to-role mapping through OIDC stays the provisioning path.

Anti-goals

- A private record returned to someone who is not its owner through any route: lists, search,
  graph, SSE events, revisions, export.
- An admin action on user data that leaves no audit row.
- A migration that changes who can read an existing record.

## 3. Current state (evidence)

| Topic | Today |
|---|---|
| Roles | `admin`, `member`, `viewer` (`internal/domain/user.go:9-11`); project roles `viewer`, `member`, `maintainer` (`internal/domain/access.go:16-18`) |
| Enforcement | `internal/adapters/httpapi/authz.go:15-27`: token scope, then global role, then project ACL; admins bypass membership (`:151-152`) |
| Ownership | `created_by` on notes, decisions, attempts, handoffs (migration `0005`); it gates edit and delete only (`handlers_knowledge.go:554-580`). Any member of an open project reads every record |
| Machines | None. `sessions` tables are refresh-token sessions |
| Server kinds | notes, decisions, attempts, handoffs, state, review, raw items. `unsupported`: ideas, memos, journal, prompts, consolidate, merge. Absent: relations, proposals, code graph (`internal/adapters/httpapi/store.go:201-296`) |
| Audit | `audit_events`, read by `GET /v1/audit` (admin), retention 180 days |
| Settings | Environment variables only (`internal/server/config.go`) |
| Auth | Local accounts, HS256 access JWT, rotating refresh, API tokens with scopes and project allow-lists, OIDC with group-to-role mapping. Bootstrap admin from the environment. No CLI OIDC flow |
| Deploy | Compose: server + Postgres 17. No TLS service, no backup job; OIDC mapping variables are not passed through (program file F2) |
| Tests | About 317 test functions over the server packages |

## 4. Roles

| Capability | viewer | member | admin | superadmin |
|---|---|---|---|---|
| Read `project`/`org` records where the project ACL allows | yes | yes | yes | yes |
| Read own private records and sessions | — (a viewer writes nothing) | yes | yes | yes |
| Write records, own sessions, own takeaways | no | yes | yes | yes |
| Share own private record to a project | no | yes | yes | yes |
| Read other users' private records and sessions | no | no | yes, audited | yes, audited |
| Manage users with role viewer/member; revoke their machines and tokens | no | no | yes | yes |
| Manage projects and project ACL | no | no | yes | yes |
| Read the audit log and server logs | no | no | yes | yes |
| Create, change or remove an admin or superadmin | no | no | no | yes |
| Change server settings and capture policy | no | no | no | yes |
| Run dataset jobs (S6) | no | no | no | yes |
| Delete a user's data; legal hold | no | no | no | yes |

Rules: the last superadmin cannot be demoted or disabled (extends `ErrLastAdmin`). The bootstrap
account from the environment becomes `superadmin`; on upgrade, the oldest enabled admin is
promoted once if no superadmin exists, and the event is audited. API token scopes gain
`superadmin`; a token can still only narrow its owner's rights.

## 5. Visibility

`visibility` is a column on every knowledge table and on `work_sessions`:

| Value | Who reads |
|---|---|
| `private` | The owner (`created_by`), admins and superadmins (audited, §9) |
| `project` | Today's rule: global role plus project ACL |
| `org` | Any authenticated user, regardless of project ACL |

- Migration `0013` adds the column with default `project` and backfills existing rows to
  `project`, so nothing changes for a current deployment. Rows with `created_by = ''` stay
  `project`.
- Defaults for new rows come from the settings store (§7): `visibility.sessions` (default
  `private`, cannot be `org`), `visibility.takeaways` (default `private`),
  `visibility.knowledge` (default `project`; a corporate deployment that wants "users see only
  their own" sets it to `private`). A client may ask for a narrower visibility than the default,
  never a wider one than its role allows.
- Sharing: `POST /v1/records/{kind}/{id}/share {visibility}` by the owner or an admin; widening
  is audited; narrowing by an admin is allowed and audited.
- One place enforces reads: a `visibilityFilter(actor)` applied in the store layer to every list,
  get, search, graph, revision and SSE path. A table-driven test walks every read route with
  three actors (owner, other member, admin) and three visibilities.
- Project state stays project-level; it has no private form.

## 6. Machines and sessions

### 6.1 Machines

```sql
-- 0014
CREATE TABLE machines (
  id          TEXT PRIMARY KEY,           -- the client's machine ULID (S1 §4.1)
  user_id     TEXT NOT NULL REFERENCES users(id),
  name        TEXT NOT NULL,              -- display name, default the host name
  os          TEXT, arch TEXT, engine_version TEXT,
  status      TEXT NOT NULL DEFAULT 'active',   -- active | revoked
  first_seen  TIMESTAMPTZ NOT NULL, last_seen TIMESTAMPTZ NOT NULL
);
ALTER TABLE api_tokens ADD COLUMN machine_id TEXT REFERENCES machines(id);
```

Enrolment: `brain login --server <url>` signs the user in and registers the machine in one step,
then stores a machine-bound API token in the OS secret store. Two sign-in paths: local account
(password prompt, as today) and a device flow for OIDC deployments — the CLI prints a URL and a
short code, the user approves in the browser, the CLI polls
(`POST /v1/auth/device`, `POST /v1/auth/device/token`). This closes the "no CLI OIDC flow" gap.

Every request with a machine-bound token updates `last_seen` (at most once a minute per machine)
and the reported engine version. Revoking a machine revokes its tokens. One user can have many
machines; a machine id seen under a second user is refused with `machine_owned`.

Routes: `GET /v1/machines` (own; admins all, filter by user), `PATCH /v1/machines/{id}` (rename),
`POST /v1/machines/{id}/revoke`.

### 6.2 Work sessions

```sql
-- 0015
CREATE TABLE work_sessions (
  id TEXT PRIMARY KEY,                     -- S1 session id
  user_id TEXT NOT NULL, machine_id TEXT NOT NULL, project_id TEXT,
  harness TEXT NOT NULL, native_id TEXT NOT NULL,
  status TEXT NOT NULL, started_at TIMESTAMPTZ NOT NULL, ended_at TIMESTAMPTZ,
  end_reason TEXT, git JSONB, counters JSONB, model TEXT, capture TEXT,
  outcome TEXT, outcome_note TEXT, summary TEXT,
  visibility TEXT NOT NULL DEFAULT 'private',
  updated_at TIMESTAMPTZ NOT NULL
);
CREATE TABLE session_events (
  session_id TEXT NOT NULL REFERENCES work_sessions(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL, at TIMESTAMPTZ NOT NULL, event TEXT NOT NULL, data JSONB,
  PRIMARY KEY (session_id, seq)
);
```

Routes: `PUT /v1/sessions/{id}` (idempotent upsert by the owning machine),
`POST /v1/sessions/{id}/events` (batch, idempotency key, same limits as S1 §4.3),
`GET /v1/sessions` (filters: user, machine, project, harness, status, since; a member is always
filtered to self), `GET /v1/sessions/{id}`, `GET /v1/sessions/{id}/events`,
`GET /v1/sessions/{id}/records` (records attributed to the session).

The hook path in server mode: `brain session event` posts to these routes with the machine token
and falls back to the outbox (S1 §6.6). Events are uploaded only at the capture level the policy
allows (§7); at `metadata` the server receives the same counters and hashes as the local log.
Transcripts (`full`) upload to `POST /v1/sessions/{id}/transcript` as a redacted, gzip-compressed
body capped at 20 MiB, stored on the `brain_data` volume, not in Postgres.

The link between records and sessions already exists: the `session` column from migration `0011`.
The server now checks that a write naming a session comes from that session's user.

## 7. Settings and policy

```sql
-- 0016
CREATE TABLE server_settings (key TEXT PRIMARY KEY, value JSONB NOT NULL, updated_by TEXT, updated_at TIMESTAMPTZ);
```

A closed, typed set of keys; unknown keys are refused. Environment variables keep the secrets and
the boot-time values (database, JWT key, OIDC client); the settings store holds what an operator
changes at runtime:

| Key | Default | Meaning |
|---|---|---|
| `visibility.sessions` / `.takeaways` / `.knowledge` | `private` / `private` / `project` | §5 |
| `capture.level` | `metadata` | Level for clients; `capture.enforce: true` makes it binding |
| `capture.transcript_upload` | `false` | Whether `full` transcripts may be uploaded |
| `reflection.mode`, `reflection.worker` | `agent`, off | S2 on the server |
| `retention.audit_days`, `.revisions_days`, `.session_events_days`, `.transcripts_days` | 180, 90, 90, 30 | Replaces the env defaults when set |
| `datasets.enabled`, `datasets.require_user_consent` | `false`, `true` | S6 |
| `access.audit_admin_reads` | `true` | §9; only a superadmin can turn it off, and doing so is audited |

Routes: `GET /v1/settings` (admin reads), `PUT /v1/settings/{key}` (superadmin).
`GET /v1/policy` (any authenticated client) returns the capture and reflection values a client
must apply; the CLI fetches it at session start and caches it for 24 h.

## 8. Parity for program kinds

| Kind | Migration | Routes |
|---|---|---|
| Relations | `0017 relations(from_kind, from_id, to_kind, to_id, type, status, verdict JSONB, created_by, …)` | `GET/POST /v1/relations`, `POST /v1/relations/{id}/judge` |
| Takeaways | `0018 takeaways(...)` mirroring S2 §4 | `GET/POST /v1/takeaways`, `POST /v1/takeaways/{id}/status`, `POST /v1/takeaways/{id}/feedback`, `POST /v1/reflect/prepare`, `POST /v1/reflect/submit` |
| Proposals | `0019 proposals(...)` owned by a user; replaces the machine-local folder in server mode | `GET /v1/proposals`, `POST /v1/proposals/{id}/promote`, `POST /v1/proposals/{id}/reject` |

`httpclient` implements the matching ports so the CLI and MCP tools of S1 and S2 work unchanged
in server mode. The reflection worker (S2 §6) can run inside the server process when
`reflection.worker` is set; the provider key is an environment secret.

The server's full-text column covers takeaways and session summaries; search applies the
visibility filter before ranking and before `LIMIT`.

**Amendment 2026-12-11 (WP5).** In 0.33 reflection is orchestrated by the client over the
ports: `brain reflect prepare` reads sessions through the session routes and `submit` writes
takeaways through `/v1/takeaways`. The routes `POST /v1/reflect/prepare` and
`POST /v1/reflect/submit` and the in-server worker are deferred until a server-side consumer
exists (the console or a worker); `reflection.worker` is stored and not read. The server
enforces `reflection.mode` on the declared origin of a takeaway, which is advisory against a
client that misstates it. Takeaway search is `GET /v1/takeaways?query=`. Rights on a shared
takeaway: its text is changed by the owner or an admin; its status by the owner, a maintainer
of its project or an admin; votes are one per user. Actor and time fields are always stamped
by the server.

## 9. Audit of reads

```sql
-- 0016
CREATE TABLE access_audit (
  id BIGSERIAL PRIMARY KEY, at TIMESTAMPTZ NOT NULL,
  actor_id TEXT NOT NULL, subject_user_id TEXT NOT NULL,
  entity_kind TEXT NOT NULL, entity_id TEXT, action TEXT NOT NULL, route TEXT, reason TEXT
);
```

A row is written whenever an admin or superadmin reads data that is private to another user:
one row per request and subject user for lists (with the count), one per entity for detail reads.
`GET /v1/access-audit/mine` lets a user see who looked at their data; `GET /v1/access-audit`
(admin) lists all. Admin detail reads accept an optional `X-Access-Reason` header; the setting
`access.require_reason` makes it mandatory.

## 10. Graph, logs, exchange

- `GET /v1/graph?scope=me|user:<id>|project:<id>|org&kinds=&since=&until=&limit=` returns the JSON
  of S3 §7. `scope=me` is the default. `user:<id>` for another user and `org` need admin and
  write access-audit rows. Admin scopes add user and machine nodes (`user → session`,
  `machine → session`). The node cap is enforced after the visibility filter.
- `GET /v1/logs?level=&since=&q=` (admin): the last N structured log records of the server
  process from an in-memory ring (default 5,000 records), redacted like file logs.
  `GET /v1/logs/stream` is the SSE form, using the existing ticket scheme.
- `GET /v1/hooks/health` (admin): per machine, the last hook event time and the last error
  reported by the client, so an operator sees whose capture is broken.
- `POST /v1/export` and `POST /v1/import` (superadmin; a member may export `scope=me`): LvEF
  bundles built on the server. Today the CLI already exports and imports in server mode by
  listing through the API, for notes, decisions, attempts and handoffs only; these routes add the
  kinds of this program and a whole-organisation bundle. Export applies the visibility filter of
  the caller.

## 11. Deferred

Ideas and memos on the server; multi-replica coordination; server auto-update; SCIM; per-field
encryption at rest; object storage for transcripts other than the local volume.

## 12. Security

- The visibility filter lives in the store layer, not in handlers, and is covered by the
  route-walking test of §5.
- SSE revision events carry only ids and kinds; a client that receives an id it cannot read gets
  `404` on fetch. Private records emit events only to their owner's and admins' streams.
- Machine tokens are stored hashed like other API tokens; enrolment and revocation are audited.
- The device flow uses a short-lived code (10 minutes), single use, bound to the polling client.
- Transcript upload is refused unless both the policy and the client's capture level allow it.
- Rate limits: session events 600 per minute per machine; device-flow polling 1 per 5 s.

## 13. Acceptance

1. After upgrade from schema 11, every existing route returns the same rows to the same users
   (golden test over a fixture database).
2. With `visibility.knowledge: private`, member A's note is absent for member B on list, get
   (`404`), search, graph, revisions and SSE; an admin reads it and one `access_audit` row
   appears; A sees that row under `/v1/access-audit/mine`.
3. A member calling `GET /v1/sessions?user=<other>` receives only their own sessions.
4. `brain login --server` enrols a machine; the machine appears in the list with `last_seen`;
   revoking it makes the next hook call fail with `401` and the client queues to the outbox.
5. An admin cannot create or demote an admin; a superadmin can; the last superadmin cannot be
   removed.
6. `PUT /v1/settings/capture.level` by an admin is `403`; by a superadmin it changes what
   `GET /v1/policy` returns.
7. `brain_reflect` and `brain_session` work against a server with the same results as locally.
8. `GET /v1/graph?scope=org` as a member is `403`; as an admin it returns user and machine nodes.
9. Postgres integration tests cover every new migration forward from 11.

## 14. Work packages

| WP | Content | File zone | Depends on |
|---|---|---|---|
| WP1 | `superadmin` role, capability table, last-superadmin guard, bootstrap promotion, token scope; migration 0012 | `internal/domain/user.go`, `internal/domain/access.go`, `internal/adapters/httpapi/authz.go`, `internal/adapters/postgres/users.go` | — |
| WP2 | Visibility column, store-layer filter, share route, route-walking test; migration 0013 | `internal/adapters/postgres/knowledge*.go`, `internal/adapters/serverstore`, `internal/adapters/httpapi/handlers_knowledge.go` | WP1 |
| WP3 | Machines, machine-bound tokens, `brain login --server`, device flow; migration 0014 | `internal/adapters/httpapi/handlers_machines.go`, `internal/auth`, `cmd/brain/login.go`, `internal/adapters/httpclient` | WP1 |
| WP4 | Work sessions and events, transcript upload; migration 0015; `httpclient` session store | `internal/adapters/postgres/sessions_work.go`, `internal/adapters/httpapi/handlers_sessions.go`, `internal/adapters/httpclient/sessions.go` | WP2, WP3, S1 WP1 |
| WP5 | Relations, takeaways, proposals on the server; reflection routes; migrations 0017–0019 | `internal/adapters/postgres/{relations,takeaways,proposals}.go`, `internal/adapters/httpapi/handlers_{relations,takeaways,proposals}.go`, `internal/adapters/httpclient` | WP2, S2 WP3 |
| WP6 | Settings store, policy route, client policy cache, read audit; migration 0016 | `internal/adapters/postgres/settings.go`, `internal/adapters/httpapi/handlers_settings.go`, `internal/adapters/httpapi/accessaudit.go`, `internal/app/policy.go` | WP2 |
| WP7 | Graph route, logs ring and routes, hook health; Compose and `.env.example` fixes (F2), reverse-proxy and backup examples | `internal/adapters/httpapi/handlers_graph.go`, `internal/server/logring.go`, `deploy/` | WP5 |
| WP8 | LvEF export/import over the API | `internal/adapters/httpapi/handlers_exchange.go`, `internal/exchange` | WP2 |
| WP9 | OpenAPI, `docs/deploy.md`, `docs/security.md`, `docs/runbook.md`, docs site server pages (en/ru/zh) | `internal/adapters/httpapi/openapi.json`, `docs/` | all |

WP1 runs alone. WP2 and WP3 then run side by side (WP3 does not touch knowledge tables).
`api.go` and `openapi.json` are shared: each WP adds its routes with single-line edits, and WP9
owns the final consistency pass.

## 15. Open questions

- Q-S4-1. Default of `visibility.knowledge` on a new server: `project` (today's behaviour,
  recommended) or `private` (the strict reading of the owner's brief).
- Q-S4-2. Is one superadmin enough, or should the server require two before it lets the first
  one change `access.audit_admin_reads`?
- Q-S4-3. Should viewers have private space at all? Recommended: no; a viewer cannot write.
