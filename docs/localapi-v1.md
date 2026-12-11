# Local control API contract (`localapi-v1`)

The authenticated loopback API served by `brain agent` is a frozen wire
contract. The machine-readable schema is
`internal/adapters/localapi/openapi.json` and declares
`"x-contract": "localapi-v1"`. The documented operation set is pinned by
`internal/adapters/localapi/testdata/localapi-v1.operations`.

## Transport, Host and authentication

- The listener is IPv4 loopback only on an ephemeral port. The `Host` header
  must be exactly `127.0.0.1:<port>` from `agent/runtime.json`; `localhost`,
  `[::1]`, other ports, suffixes and DNS names are rejected with `403`.
- Every request must carry exactly one `Authorization: Bearer <token>` header.
  Missing, duplicate or wrong credentials return `401` with
  `WWW-Authenticate: Bearer`.
- Any `Origin` or `Referer` header, including an empty one, returns `403`.
  There is no CORS support, no preflight handling and no browser mode.
- JSON request bodies must use `Content-Type: application/json`, are limited to
  1 MiB and reject unknown fields. Requests and responses are never logged.
- Local-only: this contract does not describe server mode, which has its own
  authenticated HTTP API.

## Error envelope

Every error response is JSON:

```json
{"error":{"code":"method_not_allowed","message":"method is not allowed for this endpoint"}}
```

| Status | Codes | Meaning |
| --- | --- | --- |
| 400 | `validation`, `invalid_json`, `confirmation_required`, `unsupported` | Invalid input, missing explicit confirmation, or a capability the current mode cannot serve. |
| 401 | `unauthorized` | Bearer token missing, duplicated or wrong. |
| 403 | `forbidden` | Host, `Origin` or `Referer` rejected, or the write targets a protected project or glob. |
| 404 | `not_found` | Unknown route, connection, schedule, run, record or proposal. |
| 405 | `method_not_allowed` | Wrong method; `Allow` lists the supported methods. |
| 409 | `conflict`, `duplicate`, `merge_stale` | Resource busy, conflicting with existing data, a stale record or state revision, an exact duplicate record, or a merge plan/rollback whose files changed since it was shown. |
| 413 | `body_too_large`, `limit_exceeded` | Request body or a record field exceeds the configured limit. |
| 415 | `unsupported_media_type` | Body is not `application/json`. |
| 500 | `internal_error`, `unavailable` | Sanitized failure; never contains internal text. |

An unregistered `project` selector is `400 validation`, not `404`: project ids,
aliases and paths follow the engine's resolution rules, and a typo is invalid
input rather than a missing record.

`code` is stable and safe to branch on. `message` is diagnostic only; do not
parse it. Clients must tolerate future codes by falling back to the HTTP status.
Method mismatches are always `405` with an `Allow` header (for example
`Allow: GET, PUT`), never `400`.

A refused compare-and-swap carries structured data: `409` with
`code: "conflict"` and `error.current_revision` set to the revision that is
stored now. A record file the engine cannot read (git conflict markers,
malformed frontmatter, an idea id stored in two projects) is also `409
conflict`, but carries the additive `error.problem: {path, reason}` instead,
with `path` relative to the data directory (forward slashes). Branch on
`error.problem`: such a file needs a manual fix in git, and a refetch and retry
cannot succeed. A stale memo `PATCH` additionally carries `error.memo`, the
stored memo, so the client can resolve the conflict without another read.
A takeaway route refusal carries the additive `error.reason`: the stable
takeaway code behind a `400 validation` (see Takeaway routes).

## Route table

Every operation of `localapi-v1`, pinned by `testdata/localapi-v1.operations`
and by a test that reads this table. `1.x` may add rows; it may never remove or
rename one.

| Method | Path |
| --- | --- |
| `GET` | `/v1/health` |
| `GET` | `/v1/connections` |
| `POST` | `/v1/connections` |
| `GET` | `/v1/connections/{id}` |
| `PATCH` | `/v1/connections/{id}` |
| `DELETE` | `/v1/connections/{id}` |
| `POST` | `/v1/connections/{id}/credentials/{field}` |
| `POST` | `/v1/connections/{id}/test` |
| `POST` | `/v1/connections/{id}/run` |
| `GET` | `/v1/runs` |
| `GET` | `/v1/runs/{id}` |
| `POST` | `/v1/runs/{id}/cancel` |
| `GET` | `/v1/runs/{id}/log` |
| `GET` | `/v1/schedules` |
| `PUT` | `/v1/schedules/{connectionId}` |
| `GET` | `/v1/projects` |
| `GET` | `/v1/projects/{id}/state` |
| `PUT` | `/v1/projects/{id}/state` |
| `POST` | `/v1/projects/{id}/state/review` |
| `POST` | `/v1/projects/adopt` |
| `POST` | `/v1/projects/{id}/paths` |
| `GET` | `/v1/records` |
| `GET` | `/v1/records/{id}` |
| `PATCH` | `/v1/records/{id}` |
| `POST` | `/v1/records/{id}/trash` |
| `POST` | `/v1/records/{id}/restore` |
| `POST` | `/v1/records/{id}/review` |
| `GET` | `/v1/ideas` |
| `POST` | `/v1/ideas` |
| `GET` | `/v1/ideas/brief` |
| `GET` | `/v1/ideas/review` |
| `GET` | `/v1/ideas/ical` |
| `GET` | `/v1/ideas/{id}` |
| `PATCH` | `/v1/ideas/{id}` |
| `DELETE` | `/v1/ideas/{id}` |
| `POST` | `/v1/ideas/{id}/restore` |
| `POST` | `/v1/ideas/{id}/snooze` |
| `GET` | `/v1/ideas/plan` |
| `POST` | `/v1/ideas/{id}/start` |
| `POST` | `/v1/ideas/{id}/release` |
| `POST` | `/v1/ideas/{id}/confirm` |
| `POST` | `/v1/ideas/{id}/accept` |
| `POST` | `/v1/ideas/confirm` |
| `POST` | `/v1/ideas/accept` |
| `GET` | `/v1/memos` |
| `POST` | `/v1/memos` |
| `GET` | `/v1/memos/{id}` |
| `PATCH` | `/v1/memos/{id}` |
| `DELETE` | `/v1/memos/{id}` |
| `POST` | `/v1/memos/{id}/restore` |
| `GET` | `/v1/sessions` |
| `GET` | `/v1/sessions/{id}` |
| `GET` | `/v1/sessions/{id}/events` |
| `GET` | `/v1/takeaways` |
| `POST` | `/v1/takeaways/{id}/status` |
| `POST` | `/v1/takeaways/{id}/feedback` |
| `GET` | `/v1/graph` |
| `GET` | `/v1/search` |
| `GET` | `/v1/review` |
| `POST` | `/v1/review/fix` |
| `GET` | `/v1/quarantine` |
| `POST` | `/v1/quarantine/{id}/review` |
| `GET` | `/v1/proposals` |
| `GET` | `/v1/proposals/{project}/{id}` |
| `POST` | `/v1/proposals/{project}/{id}/promote` |
| `POST` | `/v1/proposals/{project}/{id}/dismiss` |
| `POST` | `/v1/proposals/{project}/{id}/snooze` |
| `DELETE` | `/v1/proposals/{project}/{id}/snooze` |
| `GET` | `/v1/catchup` |
| `POST` | `/v1/merge/plan` |
| `POST` | `/v1/merge/apply` |
| `POST` | `/v1/merge/rollback` |
| `POST` | `/v1/digest` |
| `GET` | `/v1/journal` |
| `GET` | `/v1/hooks` |
| `GET` | `/v1/sync` |
| `POST` | `/v1/sync` |
| `GET` | `/v1/settings` |
| `PUT` | `/v1/settings` |
| `POST` | `/v1/engine/update` |
| `POST` | `/v1/shutdown` |

## Git sync (desktop 0.23)

`GET /v1/sync` reports the data repository state without changing it:
`provider`, `branch`, `ahead`, `behind`, `changed`, `dirty`, `unmerged`,
`conflicts`, `conflict_records`, `recovered`, `reindexed` and
`last_synced_revision`. It is the same shape as `brain sync --status --json`.

`POST /v1/sync` with `{"push":false|true}` runs the same use case as
`brain sync` (commit, rebase, optional push). A clean sync returns `200` with
the new status. Unmerged paths return `409 sync_conflict`; refresh the GET route
to read them. The route is unavailable in local mode without a sync provider
and returns the sanitized error envelope.

## Memory routes (desktop 1.2)

The memory routes expose the curated record zone, ranked search, project state,
the review queue and catchup. They are read-only except the state write, the
explicit proposal promote/dismiss calls, the safe review fix, the quarantine
review and the reversible record trash/restore.

- Field names are `snake_case` and follow the engine's search-v2 and MCP
  contract (`match_reasons`, `next_cursor`, `has_more`). The older routes
  predate that convention and keep their frozen `camelCase` fields.
- `project` is optional on `/v1/records`, `/v1/search` and `/v1/review`: omitting
  it (or passing `all_projects=true`) reads every project the API serves. The
  agent's project allowlist bounds that scope; a non-empty allowlist with
  several projects requires an explicit `project`, and a project outside the
  allowlist is `400 validation`. Named selectors are resolved to their
  canonical project id before the allowlist is checked.
- An all-projects listing returns the global newest page, not one page per
  project. Every row already carries `project_id`; an all-projects review sets
  `project_id` to `*`, lists its scope in `project_ids` and sets
  `all_projects: true`, and its findings and due reviews carry their own
  `project_id`. The aggregate review caps findings and due reviews at 1000 and
  proposal candidates at 100; `findings_truncated`, `due_reviews_truncated` and
  `proposals_truncated` report that a list hit its cap.
- Raw-zone text is never returned. `/v1/search` refuses `kind=dump` and
  `kind=item`, `/v1/records` lists curated records only, and every response
  string passes through the handler redactor.

### Records

`GET /v1/records` lists records newest first. Filters: `kind` (repeated or
comma-separated note/decision/attempt/handoff), `status`, `scope`, `subtype`,
`topic`, `since`, `due_review`. A row carries `id`, `project_id`, `kind`,
`title`, `status`, `path`, `permalink`, the classification, `tags` (notes only;
omitted for every other kind), `created_at`, `updated_at`, `validity`,
`provenance` and `review`. `path` is the logical data-directory path
(`projects/<project>/<dir>/<id>.md`); the record id is the stable file stem even
when the physical file also carries a date and slug.

`provenance` carries `origin`, `trust`, `reviewed`, `quarantined` and
`needs_review`, plus the optional session attribution: `session` and `harness`
name the writer that created the record (0.29 agent writes and session hooks),
and `lastSession`/`lastHarness` name the writer of the last content-changing
`topic_key` upsert. Empty attribution is omitted, so imports, hand-written
records and human CLI writes keep the pre-0.29 shape and an old client stays
compatible.

`GET /v1/records/{id}?project=&max_tokens=&history=` adds the `body` bounded by
`max_tokens` (default 4000, 1–32000) with `body_truncated` and `body_tokens`,
`links` (resolved `[[...]]` references), `backlinks`, typed `relations` and,
with `history=1`, the timeline of the same kind around the record (oldest
first, superseded records included). The row also carries the note `tags`. A
relation row carries `target_kind` when the target is still live, so a client
can deep-link it. An unknown record id returns `404`; an unregistered project
selector returns `400`.

`POST /v1/records/{id}/trash?project=` and `.../restore?project=` move a record
through the same lifecycle use case as `brain record trash` and
`brain record restore`. Both return the record row, never delete a file, and
are reversible. An unknown live record is `404`; a hand-written note without an
id marker is `400 validation` because it is listed but not addressable. A trash
or restore move takes no compare-and-swap; the record keeps its ID and file, and
a restore after an edit brings back the edited text. A restore of a record promoted
from a proposal is `409 conflict` when another live record already holds that
proposal (it was reopened and promoted again); nothing is restored.

`PATCH /v1/records/{id}?project=` edits the text of one record in place. The
request is `{title?, body?, tags?, expected_updated_at?, allow_duplicate?}` and
at least one of `title`, `body` and `tags` must be present. `body` is the note
text, the decision context, the attempt result or the handoff summary; a
handoff has no title, so `title` on one is `400 validation`. `tags` is a note
field and replaces the stored list; the edited detail and every later record
row carry the normalized list. The ID, kind, project, file path,
`created_at`, provenance, validity, relations, review state and classification
never change, the previous body is kept in the record's bounded history, and an
unreviewed record stays unreviewed.

`expected_updated_at` is the `updated_at` the client read. When it is present
the write is a compare-and-swap inside the record lock: a stale value returns
`409` with `error.current_revision` naming the stored revision, and nothing is
written. Omitting it keeps last-write-wins. `allow_duplicate: true` accepts text
that another live record of the same project and kind already holds; without it
an exact duplicate is `409` with code `duplicate`. The response is the edited
record with its body, links, relations and validity.

`POST /v1/records/{id}/review?project=` marks one record reviewed and
optionally replaces its `trust` (`verified`, `stated`, `inferred`) through the
same provenance-only use case as `brain record review <id>` and the quarantine
review: the body, ID, kind, classification and review date are untouched, the
write is journalled, and an unknown origin stays quarantined. The request is
`{reviewed?, trust?, expected_updated_at?}`; an omitted body reviews the
record, and `reviewed` must be `true` when present because a review clears a
quarantine and never re-arms one. The record id is unambiguous inside its
project, so no kind is sent; `project` may be omitted when the API's allowlist
pins exactly one project, and is `400 validation` otherwise. The response is
the record summary after the review (`provenance.reviewed`, `provenance.trust`
and `provenance.quarantined`). The route is idempotent: reviewing an already
reviewed record that keeps its trust writes nothing. `expected_updated_at`
makes the write a compare-and-swap: a stale value returns `409` with
`error.current_revision` and writes nothing.

Edit refusals keep their typed envelopes: `400 validation` (empty patch, bad
timestamp, handoff title, empty decision/attempt title), `403 forbidden` (protected
project or glob), `404 not_found`, `409 conflict` (stale revision) or
`409 duplicate`, and `413 limit_exceeded` (title/body/tags over the configured
write limits). Changing a decision status and linking a supersede chain remain
`brain record status` and `brain record supersede`; the PATCH route never
changes them. The local and git stores implement the edit; a server-backed store
reports `400 unsupported` until it has the same use case.

### Search

`GET /v1/search?q=&project=&kind=&limit=&cursor=&mode=&min_score=&explain=`
returns the search-v2 shape: `query`, `relaxed`, an optional `notice`, `hits`
(`id`, `kind`, `title`, `preview`, `score`, `match_reasons`, optional
`explain`, validity) and the page fields. `mode` is `all` or `any`; `min_score`
is between 0 and 1; `explain` adds the weighted signal contributions.

### Projects and provenance

`GET /v1/projects` returns `id`, `name`, optional `paths` and the optional
`path_provenance` map (`path -> machine id`). The desktop uses it to show which
machine registered each checkout path; a registry written by an older engine
omits both fields.

### State and CAS

`GET /v1/projects/{id}/state` returns the state fields plus `revision`, an
opaque value derived from the last update (`"none"` before the first write).

`PUT /v1/projects/{id}/state` changes only the given fields; an empty string or
array clears one and omitting a field keeps it. `fresh_until` is an RFC3339
time, `""` to clear it, or omitted to keep it. When `expected_revision` is set,
the write is a compare-and-swap: it runs inside the store's atomic state update
and a mismatch returns `409` with `error.current_revision` and writes nothing.
Omitting `expected_revision` keeps the CLI's last-write-wins behaviour.

The state row of `GET` and `PUT` carries `provenance` (`origin`, `trust`,
`reviewed`, `quarantined`, `needs_review`) like a record row.

`POST /v1/projects/{id}/state/review` marks the project state reviewed and
optionally replaces its `trust`, through the same provenance-only use case as
`brain state review`. The request is
`{reviewed?, trust?, expected_revision?}`; an omitted body reviews the state,
and `reviewed` must be `true` when present. `expected_revision` makes the write
a compare-and-swap inside the store's atomic state update: a stale value
returns `409` with `error.current_revision` and writes nothing. A review
changes provenance only, so the revision does not move and a repeated call
with the same `expected_revision` is an idempotent no-op. The response is the
state with its `revision` and `provenance`.

### Review

`GET /v1/review?project=` is read-only: `findings` (severity, message, why,
next, confirm, evidence, fixable, fix, ordered error → warn → info),
`due_reviews`, a `proposals` summary (pending count and up to 20 candidates) and
`quarantined_count`.

`POST /v1/review/fix?project=` applies exactly the safe repairs of
`brain review --fix` and nothing else: it adopts the next action of a later
handoff (`set_next_action`) and removes open questions a later record answers
(`drop_question`), keeping the removed questions in a review note. Semantic
repairs are never planned or applied.

- The default is a dry run: `dry_run` defaults to `true` and the response lists
  the target `findings`, the exact `changes` and the stored `state` unchanged.
- Writing requires the explicit `apply: true`. `dry_run: true` with `apply:
  true` is `400 validation`; `dry_run: false` without `apply` is `400
  confirmation_required`.
- `kinds` optionally narrows the fix to named finding kinds. The response is
  the `findings` targeted, the `changes` (`kind`, `action`, `field`, `value`,
  `evidence`) and the resulting state.

### Quarantine

`GET /v1/quarantine?project=&limit=&cursor=` is the review inbox: records that
are excluded from trusted context because they are unreviewed external writes
(`reason: unreviewed`) or carry an origin this engine does not know
(`reason: unknown_origin`). Rows carry `id`, `kind`, `project_id`, `title`,
`reason`, `origin`, `trust`, `created_at` and `age_seconds`. Bodies are never
returned here.

`POST /v1/quarantine/{id}/review?project=` marks one record reviewed and
optionally replaces its `trust` (`verified`, `stated`, `inferred`), mirroring
`brain record review <id>`. Reviewing an unknown origin does not clear its
quarantine: review cannot repair a malformed origin, which still needs a hand
edit. The review call is idempotent and takes no compare-and-swap; the record
edit route is the one place that exposes `expected_updated_at`.

### Proposals and promotion

`GET /v1/proposals?project=&status=&kind=&limit=&cursor=&include_body=&include_snoozed=&max_tokens=`
lists candidates with `source_stale`, `source_orphan`, `local_only` and a
diagnostic `source_health`. Proposal bodies stay out of the list by default.
With `include_body=true` each item carries the redacted candidate text as
`body` with `body_truncated`, `body_tokens` and `max_tokens` (1–2000, default
600). One page shares a 16000-token body budget; an item past it is returned
with `body_omitted: true` instead of silently shrinking the page.

A candidate hidden by an active snooze is omitted from the default listing.
Pass `include_snoozed=true`, or an explicit `status` filter, to see it; every
row then carries `snoozed` and, when set, `snoozed_until`. The pending count of
`GET /v1/review` excludes snoozed candidates and reports them as
`snoozed_count` instead.

`GET /v1/proposals/{project}/{id}?max_tokens=` returns one candidate with its
bounded redacted body (1–32000, default 600), `snoozed`, `snoozed_until` and
`updated_at`.

`POST /v1/proposals/{project}/{id}/snooze` hides a pending or stale candidate
until `{until}` names: an RFC3339 time, a calendar date or a positive duration
(`7d`). `until: null` (or `""`) clears the snooze, as does
`DELETE /v1/proposals/{project}/{id}/snooze`. Snoozing changes no lifecycle
status, body or source data; a repeated identical call writes nothing and is
idempotent. `expected_updated_at` makes the write a compare-and-swap: a stale
value returns `409` with `error.current_revision` and writes nothing. Snoozing
a promoted or dismissed proposal, or a value that is not in the future, is
`400 validation`. The receipt carries `project_id`, `proposal_id`, `status`,
`snoozed`, `snoozed_until` and `updated_at`.

`POST /v1/proposals/{project}/{id}/promote` and `.../dismiss` mirror
`brain promote`: nothing is ever promoted automatically, `as`/`status`/`title`
override the created record, `force` allows a stale or orphaned source and
`yes` confirms a local-only source. Both are idempotent: a repeated promotion
returns the same record with `already: true`, a repeated dismissal returns
`already: true` and `dismissed: true`. A terminal proposal never changes state
again: dismissing a promoted proposal is a no-op receipt (`already: true`,
`dismissed: false`) and promoting a dismissed one returns `409`.

Agent-proposed ideas (MCP `brain_idea(action=propose)`) use the same routes
with `kind: idea` (also a valid `kind` filter). Their `connection_id` is
`agent`, `rule` is `agent-propose`, and they are never stale, orphaned or
local-only. The body renders the `Title`, `Due` (`YYYY-MM-DD` or RFC3339),
`Priority` and `Body` sections. Promoting one creates an idea and the receipt
reports `record_kind: idea` with the idea id; the idea's `source` is
`{type: proposal, id: <proposal id>}`. `as` cannot convert an idea proposal to
another kind or another proposal to an idea. Dismissing creates nothing.

### Catchup

`GET /v1/catchup?project=&since=&include_unreviewed=&limit=` reports what
changed since the latest handoff (or `since`, or a seven-day default):
`since_source` (`handoff`, `explicit`, `default`), the state and whether it
changed, the new notes/decisions/attempts/handoffs as record rows, journal
lines (commit branch/head/subject only) and `quarantined_count`.

### Merge, digest, paths and journal

- `POST /v1/merge/plan` with `{"project","survivor","duplicates":[]}` plans a
  two-phase merge without writing. The plan reports `survivor`, `duplicates`,
  `already_merged`, `links`, `merged_from`, `conflicts`, `changed`,
  `fingerprint` and the opaque `plan_id`.
- `POST /v1/merge/apply` with `{"plan_id"}` re-plans the request and refuses a
  changed fingerprint before writing: `409` with `code: "merge_stale"`,
  `merge_stale` is also returned when the store sees a changed file. On success
  `plan_id` becomes the token for the rollback route and `files` lists every
  touched data-directory-relative path.
- `POST /v1/merge/rollback` with `{"plan_id"}` restores an applied merge byte
  for byte; it also accepts the `manifest` path. A file changed after the merge
  is `409 merge_stale` and is not overwritten. An absorbed record whose proposal
  another live record now holds is `409 conflict`, checked before any write.
- `POST /v1/digest` with `{"project","write"}` returns `generated_at`, `since`,
  `dry_run`, `projects` (activity counts, latest handoff, proposed decisions,
  open questions, blocked items and findings) and, when `write` is true,
  `written_to` with `digests/YYYY-MM-DD.md` under the data directory. It is a
  dry run by default.
- `POST /v1/projects/adopt` with `{"apply"}` reports per-path ownership
  (`owned`, `stamped`, `missing`) and only writes with `apply: true`. It is
  refused with `400 validation` while the API is limited to a project
  allowlist, because adoption spans every project.
- `POST /v1/projects/{id}/paths` with `{"path"}` registers an absolute checkout
  path, stamps its machine owner and returns the project. Re-adding a path is a
  no-op.
- `GET /v1/journal?project=&limit=` returns `items`, `limit` and `has_more`
  newest first; the project scope follows the same allowlist rules as the
  memory routes.
- `GET /v1/hooks` returns one `HookStatus` per agent host (`claude`, `codex`,
  `opencode`): installed state, Codex trust and last-run log entry.

## Ideas routes (desktop 1.8)

The ideas routes are additive to `localapi-v1` and use snake_case JSON. An idea
id is globally unique; `project` is a resolver, not part of the identity. The
literal `/v1/ideas/brief`, `/v1/ideas/review`, `/v1/ideas/ical`, `/v1/ideas/plan`,
`/v1/ideas/confirm` and `/v1/ideas/accept` paths are matched before `/v1/ideas/{id}`. Because the Ideas page, the session brief and the session hook
are global by design, these routes are not bounded by the agent's `--projects`
memory allowlist; the bearer token and loopback rules still apply. The backlog
owner routes (since 0.33: `plan`, `start`, `release`, `confirm`, `accept` and the
bulk `confirm`/`accept` forms) follow the same rule: the handler's project
allowlist does not bound them either.

`GET /v1/ideas` query: `project`, `status` (repeated or comma-separated),
`tags` (also accepted as `tag`; repeated or comma-separated, exact
case-insensitive AND), `due_before`, `due_after` (RFC3339; the upper bound is
exclusive), `q` (case-insensitive substring), `limit` (default 100, max
1000) and the additive `problems` (default `true`; `problems=false` or `0`
skips the problem-row scan for pollers such as the desktop reminders and
returns an empty `problems`). An omitted `project` lists every registered project and omits
`project_source`; an explicit selector resolves like every other route and
reports `project_source: "explicit"`. `total` counts matches before `limit`.
`problems` carries every unparsable or conflicted idea file (`path`, `kind`,
`reason`); such a file is reported, never rewritten or dropped, and the other
ideas stay usable. An idea id found in two project directories is a problem
row in both (`duplicate id in projects a, b`) and is not listed as an idea.

Idea rows carry three optional, read-only objects (additive, engine 0.33), present
only when the idea has them: `claim` `{session, harness, machine, at, holder, stale}`
on a doing idea that was started, `completion` `{session, harness, commit, by, confirmed}`
on a done idea (`by` is `owner` or `agent`), and `deferred` `{session, harness, why, seen,
last_seen_at}` on an idea an agent deferred. `PATCH` does not set them; they are written by
`brain idea start|release|done|defer|confirm|accept`, `brain_idea` and, since 0.33, the owner's
backlog routes below. A status edit
through `PATCH /v1/ideas/{id}` clears a claim when the idea leaves `doing`, clears the
completion when it leaves `done`, and records `done` as `{by: owner, confirmed: true}`.

`POST /v1/ideas` creates one idea. `title` is required; `body`, `project`,
`status`, `priority`, `due_at`, `due_date`, `remind_before_minutes`, `tags`,
`source`, `completion_note` and `parse_due` are optional. `due_at` and `due_date` are
mutually exclusive; send one or neither. `parse_due: true` (additive) takes a
trailing natural-language date phrase off the title when neither due field is
sent: `"Call Bob fri 9:00"` becomes `"Call Bob"` due Friday 09:00 in the
engine's local zone. The grammar is en + ru (`today`, `tomorrow`, weekdays,
`next week`, `in N d|h|w`, `сегодня`, `завтра`, `послезавтра`, `пн..вс`,
`через N дн|ч|нед`, optional `HH:MM` or `H`). Only a trailing phrase is taken;
an ambiguous phrase or a title that is only a date leaves the title unchanged
with no due, and an explicit due always wins. The response is `201` with
`{idea, project_source}` and the body is included. An unknown `project` is
`400 validation` (never created), a protected project is `403`, and a field
over the configured write limit is `413`. `completion_note` is validated like
a record text field: valid UTF-8, no NUL. It is normally set with `done` or
`dropped`; a create with `status: done` is also an explicit writer action and
stamps `completed_at`.

`GET /v1/ideas/{id}` returns `{idea}` with `body`. An unknown id is `404`; a
problem file (including a duplicated id) is `409` with `error.problem`
`{path, reason}` and the same text in the message, and is never returned as a
zero idea.

`PATCH /v1/ideas/{id}` accepts the mutable fields plus `clear_due`,
`clear_reminder`, `clear_tags`, `project`, `completion_note` and
`expected_updated_at`. An omitted field is unchanged; setting `due_at` or
`due_date` clears the other; `clear_due` removes both. `status` follows the
record transitions, moving to `done` stamps `completed_at`, and reopening via
`status: open` clears `completed_at` and the completion note. `completion_note`
is validated like a record text field (valid UTF-8, no NUL). An empty
`completion_note` clears it. `expected_updated_at` is the `updated_at` the
client read; a stale value is `409` with `error.current_revision` and writes
nothing. The response is `{idea}` with the body; `project_source` is added only
when the request moved the idea.

`DELETE /v1/ideas/{id}` moves the file to the project trash (soft delete) and
returns `{"id":"...","trashed":true}`. `POST /v1/ideas/{id}/restore` reverses
it and returns `{idea}`. A missing live id is `404`; a restore that would
collide with a live file is `409` and never overwrites it. A problem file stays
untouched and is `409` with `error.problem`; so is a `PATCH` of one.

`POST /v1/ideas/{id}/snooze` takes `{until, expected_updated_at?}` and moves the
due, keeping its shape. `until` is a natural-language phrase (`tomorrow`,
`fri 9:00`, `next week`, `in 3 days`, `завтра`), `YYYY-MM-DD` or RFC3339. An
all-day idea stays all-day (its `due_date` becomes the parsed date); a timed
idea stays timed and keeps its time of day when `until` has none; an idea with
no due takes the parsed shape. The reminder lead is unchanged and the status is
never changed to `done`. A `done` or `dropped` idea, an empty or unparsable
`until` and a malformed `expected_updated_at` are `400`; an unknown id is `404`;
a stale `expected_updated_at` is `409` with `error.current_revision`, and a
problem file is `409` with `error.problem`. The response is `{idea}`.

`GET /v1/ideas/brief?project=&scope=current|all&max=` returns exactly the
session block the CLI, MCP, API and session hook share:
`{text, ideas, open, due_today, muted}`. `max` is 1–10 (default 3) and the
700-character budget is fixed. Body text never enters `text`.

`GET /v1/ideas/review?project=&stale_days=` (additive, engine 0.29) returns the
read-only weekly review `{stale_days, overdue, stale, undated, old_someday,
problems}`; every section is an array of idea rows without bodies. Each idea
appears only in the first section it matches: `overdue` (open or doing, past
due by the shared due rule), `stale` (open or doing, `updated_at` at least
`stale_days` ago), `undated` (open or doing, no due) and `old_someday` (someday,
untouched for 30 days). `project` omitted reviews every project; `stale_days` is
1-365 (default 14), anything else is `400`. The route never changes a status;
done and dropped ideas never appear.

`GET /v1/ideas/ical?project=&include_done=1&status=&tags=&q=` returns
`Content-Type: text/calendar; charset=utf-8` with one `VEVENT` per dated idea:
`DTSTART;VALUE=DATE:YYYYMMDD` for all-day ideas, a UTC `DTSTART` for timed
ideas, `SUMMARY` from the title, `UID` from the id and a due-time `VALARM` plus
an optional lead `VALARM` from `remind_before_minutes`. This is a file export,
not a live subscription. Without `status`, the
export covers open, doing and someday ideas, plus done ideas when
`include_done=1`. An explicit repeated/comma-separated `status` overrides that
default (and `include_done`); `tags`/`tag` and `q` use the same list filters as
`GET /v1/ideas`. Dropped ideas are terminal and are never exported, even when
named explicitly.

### Backlog routes (since 0.33)

The local API caller is the owner (S9 D8): these routes act as `brain idea` without a session.
No body accepts `session_id` or `harness`; an unknown field is `400 invalid_json`, so nobody acts
as an agent through the local API. Bodies are JSON objects (`{}` when empty). Ids are global, as
on every idea id route. Trust model: these routes give no more than `brain idea` without a
session already gives to any process of the same user; the MCP refusal of confirm and accept is
a rule for agents, not a security boundary.

`GET /v1/ideas/plan?project=` returns the data of `brain plan --json` for one project. `project`
is required (the local API has no working directory to resolve a default from): omitted is
`400 validation` with `project is required`; unknown is `400 validation`: `{project_id, project_source,
in_work, next, next_count, later, from_agents, unconfirmed, inbox_idea_proposals, next_action,
active, stuck}`. `in_work` are doing ideas, oldest claim first, each with its `claim` (holder,
`at`); `next` are the first three open ideas and `next_count` counts all of them; `later` counts
someday ideas; `from_agents` are deferred ideas awaiting acceptance; `unconfirmed` are agents'
completions awaiting confirmation; `inbox_idea_proposals` is the pending idea-proposal count
(`null` without a proposal queue); `stuck` are doing ideas with a claim older than three days.
Rows carry no body. A list filter for awaiting items is not added: `from_agents` and
`unconfirmed` list every such idea of the project.

`POST /v1/ideas/{id}/start` takes `{take_over?}`. The owner takes the idea: `doing`, with an
owner claim (`claim.holder: "owner"`, no session). A live claim of an agent is `409 conflict`
whose message names the holder, unless `take_over: true`; a stale claim never blocks. A done or
dropped idea is `400 validation`; an unknown id is `404`. The response is `{idea,
previous_claim?}`; `previous_claim` is the claim a take-over replaced.

`POST /v1/ideas/{id}/release` takes `{}`. The owner releases any claim, also a live one; the
status goes back to the claim's `from` (`open` or `someday`). An unclaimed idea is
`400 validation`. The response is `{idea}`.

`POST /v1/ideas/{id}/confirm` and `/accept` take `{}` and return `{idea}`. Confirm sets
`completion.confirmed` on a done idea an agent completed; accept marks an agent's deferred (or
other unreviewed agent) idea reviewed (`provenance.reviewed: true`), so it leaves `from_agents`
and the session blocks may list it. A second call is idempotent: an idea already in the target
state (done with nothing to confirm; reviewed or written by a person) is `200` unchanged. An idea
that cannot reach it (confirm of an idea that is not done; accept of a done or dropped
unreviewed idea) is `400 validation` with the reason; an idea of a protected project
(`limits.protected_projects` or `limits.protected_globs`) is `403 forbidden`; an unknown id is `404`.

`POST /v1/ideas/confirm` and `POST /v1/ideas/accept` are the bulk forms: `{"ids": [...]}`, or
`{"project": "<id>", "all": true}` for every eligible idea of the project; both or neither, or
`project` without `all`, is `400 validation`. A bulk call is not all-or-nothing and reports per
id: each id is changed or skipped on its own. The response is `{changed, skipped}`: `changed` are
the updated rows, `skipped` lists `{id, reason}` for ineligible or unknown ids and, with the reason
`protected`, for an idea of a protected project; the other ids are still changed. So a repeated
bulk call, or one whose every id is protected, is a `200` with nothing changed. `all` naming a
protected project is refused up front with `403 forbidden` and writes nothing.

Ideas are local/git mode only. A store without the idea capability (server
mode) returns `400 unsupported` for every ideas route, the backlog routes included.

## Memo routes (Notes Widget)

Memos are personal scratch notes (`kind: memo`), one file per memo like ideas.
The routes are additive to `localapi-v1`, use snake_case JSON and follow the
ideas rules: the id is globally unique, the routes are not bounded by the
`--projects` memory allowlist, and the bearer token and loopback rules still
apply. Memo bodies are never logged.

`GET /v1/memos` query: `project`, `idea`, `record`, `pinned` (`1` or `0`;
omitted lists both), `q` (case-insensitive substring over title and body),
`status` (`active`, the default, or `trashed`), `limit` (default 100, max 200)
and `cursor`. The response is `{items, total, next_cursor?, problems}`: `items`
are memo rows with their body, `total` counts matches before paging, and
`next_cursor` is present only when another page exists. The cursor is opaque
and bound to the filters (not to `limit`); reusing it with other filters is
`400`. `problems` carries every unparsable or conflicted active memo file
(`path`, `kind`, `reason`); a trashed listing has none.

`POST /v1/memos` body: `body` (required; may be empty when `title` is set),
`title`, `project_id`, `idea_id`, `record_id`, `pinned` and `create_personal`.
The memo is written as `author: human`; `source` is `desktop` when the request
carries `X-Brain-Client: desktop` and `api` otherwise. Without `project_id` the
memo goes to the anchored idea's project, else to the `personal` project. That
project is never created implicitly: without `create_personal: true` the
request is `400 validation` with `memo.project: personal project does not exist;
confirm creation`. The response is `201` with `{memo}`. Unknown fields are
`400 invalid_json`; a protected project is `403`. A field over the memo limits
(body 64 KiB, title 200 characters) is `400 validation`. Only an operator who
lowers `limits.max_body_bytes` or `limits.max_title_chars` below those caps
gets `413 limit_exceeded`, as for ideas; `413 body_too_large` is the request
body cap (1 MiB) alone. `PATCH` follows the same rules.

`GET /v1/memos/{id}` returns `{memo}` with the body. An unknown or trashed id is
`404`; a problem file is `409` with `error.problem` and is never returned as a
zero memo.

`PATCH /v1/memos/{id}` body: `expected_updated_at` (required, the `updated_at`
the client read) plus at least one of `title`, `body` and `pinned`. The API
never overwrites a memo blindly. A stale revision is `409 conflict` with
`error.current_revision` and `error.memo`, the stored memo, and writes nothing;
`error.memo` is omitted only when the engine cannot re-read the memo. A
problem file is `409` with `error.problem`. The response is `200` with `{memo}`.

`DELETE /v1/memos/{id}` moves the file to the project trash and returns `204`
with no body. There is no purge route. `POST /v1/memos/{id}/restore` reverses
it and returns `{memo}`; a restore that would collide with a live file is `409`.

Memos are local/git mode only. A store without the memo capability (server
mode) returns `400 unsupported` for every memo route.

## Session routes (0.32)

Session records are the work sessions the agent hooks write
(`projects/<project>/sessions/<id>.md`). The three routes are read-only,
additive to `localapi-v1`, snake_case, and behind the same bearer token,
loopback and `--projects` allowlist rules as the memory routes. Unlike memos
they are bounded by the allowlist: a session of a project outside it is `404`.
Session ids are checked with the session id grammar before any path is built;
a malformed id is `400 validation`. Event text is never logged.

`GET /v1/sessions` query: `project`, `harness`, `machine` (machine id or
name), `status` (`open`, `closed`, `abandoned`), `since` (duration, date or
RFC 3339), `limit` (default 50, max 200) and `cursor`. The response is
`{items, total, next_cursor?, problems}`: `items` are session rows (metadata,
git, counters, `outcome`, plus `outcome_note` when a reflection set one; no
summary), newest first, and `problems` lists unreadable
session files. Under a multi-project allowlist `project` is required.

`GET /v1/sessions/{id}` returns `{session}`: the row plus `summary`.

`GET /v1/sessions/{id}/events` returns `{session_id, capture, items, total,
next_cursor?}`: this machine's event log of the session in append order
(`limit` default 200, max 1000). Each item holds only what the session's
capture level stored, redacted at write time: at `metadata` there is no prompt
text, tool target or output. A session recorded on another machine has an
empty log here.

Sessions are local/git mode only; server mode returns `400 unsupported`.

## Takeaway routes (S2)

Takeaways are the evidenced lessons agents draw from their sessions
(`projects/<project>/takeaways/<id>.md`, `global/takeaways/<id>.md`; see
[reflection.md](reflection.md)). The three routes are additive to
`localapi-v1`, snake_case, behind the same bearer token, loopback and
`--projects` allowlist rules as the memory routes, and local/git mode only
(server mode returns `400 unsupported`). Takeaway ids are checked with the
takeaway id grammar (`tk-…`) before the use case runs; a malformed id is
`400 validation`.

**Trust rule.** The local API treats its caller as a person, like the memo
writes and the quarantine review: a status change is made with reviewer
`human` (an accept sets `reviewed: true`, `trust: verified`). The reviewer and
the origin are never read from a body; a body naming them is refused as
invalid JSON (unknown fields are rejected). There is no route that submits
takeaways or promotes one: agents submit through `brain_reflect` or
`brain reflect submit`, and promotion is `brain takeaway promote`.

`GET /v1/takeaways` query: `project`, `include_global` (with `project`, adds
the global takeaways), `polarity` (`positive`, `negative`), `status`
(`proposed`, `accepted`, `rejected`, `retired`), `scope` (`project`,
`harness`, `global`; the three filters are trimmed and lower-cased) and `limit`
(default 50, max 500). The response is
`{takeaways, problems}`: rows newest first without the body, and `problems`
lists unreadable takeaway files. Trigger and recommendation are agent-written:
render them as data. Under an allowlist rows of other projects are dropped
(global rows stay), an omitted `project` binds to a single allowed project,
and a wider allowlist requires `project`.

`POST /v1/takeaways/{id}/status` body: `{"status": "accepted"|"rejected"|"retired",
"reason"?: "<one line>", "project"?: "<selector>"}`. Allowed transitions are
proposed to accepted or rejected and accepted to retired. The response is
`{takeaway, previous, reason?, warning?}`: when the change is stored but the
journal line fails, the answer is still `200` with the additive `warning`.

`POST /v1/takeaways/{id}/feedback` body: `{"helpful": true|false, "session_id"?,
"harness"?, "project"}`. `project` is required unless the API serves exactly
one project; `session_id` and `harness` name the voting session and are passed
together or not at all. The caller is a person, so the session is optional here;
a vote without it is not bounded by the per-session vote rule (agents vote
through `brain_reflect` or `brain reflect feedback`, which require the pair).
The response is `{id, project_id, helpful: {up, down}}`.

A stable takeaway or reflection refusal is `400` with `code: "validation"`, the
stable code in the additive `error.reason` field and at the start of the
message, for example
`{"error":{"code":"validation","reason":"invalid_transition","message":"invalid_transition: …"}}`.
Codes include `invalid_transition`, `unknown_status`, `invalid_id`,
`invalid_reason`, `session_mismatch` and `invalid_session`. An unknown id is
`404 not_found`; an unreadable file is `409 conflict` with `error.problem`.

## Knowledge graph route (S3)

`GET /v1/graph` exports the knowledge graph of curated memory: the same JSON
document as `brain graph export --format json`, validated by
[`docs/schemas/knowledge-graph.schema.json`](schemas/knowledge-graph.schema.json)
(vocabulary, id rules and exclusions: [graph-export.md](graph-export.md)). The
route is additive to `localapi-v1`, read-only and behind the same bearer
token and loopback rules as the memory routes.

Query: `project` (id, alias or path), `kinds` (comma-separated or repeated
node kinds: `project`, `note`, `decision`, `attempt`, `handoff`, `idea`,
`session`, `takeaway`, `tag`), `since` (`24h`, `7d`, `2w`, a date or an
RFC3339 time) and `limit` (node cap, default 2000, max 5000; `0` is `400`).
The edge cap is 4 × `limit`. The response is `{nodes, edges, truncated,
stats}`; when the node cap cuts, nodes are ranked by degree, then recency,
then id, and `stats.total_nodes` holds the uncut count; when the edge cap
cuts, edges are ranked by the sum of their end degrees, then `from`, `to`,
`type`. Either cut sets `truncated` and counts the dropped edges in
`stats.cut_edges`. In server mode a requested `session` or `takeaway` kind is
listed in `stats.unavailable_kinds`. The objects are open: ignore keys you do
not know. Labels are record text cut to 80 characters: render them as data.

Project scope: without `project` every project is exported and record,
session and takeaway ids are qualified as `<project>/<id>`. Under a
`--projects` allowlist an explicit project outside it is `400 validation`, an
omitted `project` binds to a single allowed project, and a wider allowlist
exports exactly the allowed projects. An unknown project is `404 not_found`.
A token limited to one project never sees nodes or edges of another project,
but its `stats.dangling_edges` count includes links into other projects (a
count only, no ids).

## Pagination and size caps

- List routes return `items` (`hits` for search) plus `page`, `page_size`,
  `has_more` and, when another page exists, `next_cursor`.
- A cursor is opaque and bound to the query that issued it: reusing it with a
  different project or filter returns `400`. Cursors are additive; a client
  that loses one restarts from the first page.
- Caps: records `limit` 1–200 (window 1000), search 1–100 (window 200, the
  index hit cap), proposals 1–200 (window 200), catchup 1–100, quarantine
  1–200 (window 1000), record `max_tokens` 1–32000, proposal list `max_tokens`
  1–2000 (page budget 16000 tokens), proposal detail `max_tokens` 1–32000. A
  cursor beyond its window returns `400` instead of a silently empty page.
- An all-projects page stays one page: the handler asks for the same bounded
  scan across the allowed projects, merges it newest first (search by score)
  and slices once.
- No endpoint returns raw-zone bodies, secret fields or internal error text.

## Memory route dependencies

The memory routes answer `500 unavailable` when the engine was started without
the use-case bundle (for example a connection-only control process). They are
served by `brain agent` in local and git mode.

## Jobs, run IDs and the run list

- `POST /v1/connections/{id}/run` returns `202` with
  `{"jobId":"<opaque-id>"}`. The job ID addresses the queued/running job in the
  current agent process.
- `GET /v1/runs/{id}` and `GET /v1/runs/{id}/log` accept a current-process job
  ID or a persisted run ID. Persisted runs remain addressable after a restart;
  job IDs do not outlive the process. Unknown or expired IDs return `404`.
- IDs are opaque path segments. Do not parse them, derive ordering from them or
  reuse them across engines; escape them as a single URL path segment.
- `GET /v1/runs` returns summaries newest first. `limit` defaults to `50` and
  must be between `1` and `500`; anything else returns `400`. The server never
  returns more than 500 runs, and v1 has no cursor or pagination token.
- A run row keeps the frozen `connectionId` and adds the snake_case
  `connection_id` with the same value, plus `project_ids` from the connection
  record when it is known. `actor` is reserved: run records do not persist who
  triggered a run, so the field is omitted rather than guessed.
- Run views and logs exclude error text and credential-bearing fields; logs are
  redacted by both the ingestion host and the handler.

## Canceling jobs

`POST /v1/runs/{id}/cancel` requests cancellation of a queued or running job.
A `202` with `{"status":"canceling"}` means the request was accepted, not that
the job has already stopped: a running job stops at its next cancellation
checkpoint (for example between source reads), so clients should keep watching
`GET /v1/runs/{id}` until the run is no longer `running`.

- Unknown, expired and persisted-only run IDs return `404`; the endpoint only
  cancels jobs in the current agent process.
- A job that already finished returns `409` with the `conflict` code.
- Canceling a queued job skips it before it starts.
- A canceled run is reported as `partial` with `stats.truncated: "canceled"`.
  The same representation is used for a canceled queued job that never produced
  a connector run record. Clients must not infer cancellation from item counts.

## SSE log snapshot

`GET /v1/runs/{id}/log` returns `200` with `Content-Type: text/event-stream`,
`Cache-Control: no-cache, no-transform` and `X-Accel-Buffering: no`.

- The endpoint streams a bounded snapshot of the lines currently available for
  that ID. It is not a follow/tail stream: it closes when the snapshot is
  exhausted, and reconnecting returns a fresh snapshot. There is no
  `Last-Event-ID` replay and no terminal `event: done`.
- Each line is emitted as one unnamed event, `data: <line>`, with line breaks
  flattened. A line is capped at 4096 bytes.
- While waiting for lines the server sends the comment `: heartbeat`
  approximately every 15 seconds.
- At most 1000 data events are emitted. When the cap is reached the stream ends
  with `event: truncated` followed by `data: log line limit reached`. Clients
  must treat `truncated` as a possibly incomplete log, not as completion, and
  must ignore unknown event names.

## Desktop 1.2 gap closure

The 1.2 desktop gaps are served additively in this engine build: all-projects
records/search/review, bounded proposal bodies plus a proposal detail route, the
safe `review/fix` equivalent, the quarantine inbox and its review call,
reversible record trash/restore, generic record text editing, run
`connection_id`/`project_ids`, and relation `target_kind`. Run `actor` stays
omitted because run records do not persist a trigger; the field is reserved
rather than guessed.

The desktop repository is not changed by the engine. Its pinned contract copy is
refreshed from this file as described below; the desktop release that consumes
these additive fields must regenerate its types and keep refusing a contract
major it does not know.

## Desktop 0.21 gap closure

The 0.21 desktop gaps are served additively in this engine build: the record
review route (`POST /v1/records/{id}/review`), the state review route
(`POST /v1/projects/{id}/state/review`) and the state `provenance` block. Both
review writes are provenance-only, journalled and compare-and-swap capable;
record detail and list rows already carried `provenance` with `origin`,
`trust` and `reviewed`.

## Session attribution (0.29)

Session attribution is served additively on every `provenance` block: `session`
and `harness` for the writer that created a record, and `lastSession` /
`lastHarness` for the writer of the last content-changing `topic_key` upsert.
All four are optional strings and are omitted when empty, so imports, hand-written
records and human CLI writes keep the pre-0.29 shape. Records written before
0.29 stay readable and the folded defaults (`origin=human`, `reviewed=true`,
`trust=verified`) do not change. The attribution is informational: it never
gates a route and no existing value changes meaning.

## Compatibility rule

`localapi-v1` is additive-only:

- Allowed in 1.x: new endpoints, new optional response fields, new optional
  request fields, new error codes, new SSE event names and new values of a
  response enum (0.33 added the graph node kinds `user` and `machine` and
  `idea` in `stats.unavailable_kinds` to the shared graph schema, for the
  server's `GET /v1/graph`).
- Clients must ignore unknown JSON fields, skip unknown SSE events, treat an
  unknown enum value as opaque and fall back to the HTTP status for unknown
  error codes.
- Not allowed in 1.x: removing or renaming endpoints, fields, codes or headers;
  changing status codes, auth/Host/Origin rules, ID semantics, the 500-run cap
  or SSE framing; or changing the meaning of an existing value.
- Any such breaking change requires a new contract: document `info.version`
  `2.0.0`, `"x-contract": "localapi-v2"`, a new golden operation file and
  documentation (the OpenAPI specification version stays `3.0.3`).
  The desktop application pins the contract major it ships with (it must refuse
  a mismatched major rather than guess), so a breaking change ships only with a
  coordinated desktop release.

The operation set is tested against the golden file on every run:
`go test ./internal/adapters/localapi/...`. To deliberately accept a change,
regenerate the golden file, review the diff, and update the contract version if
the change is not additive:

```sh
UPDATE_LOCALAPI_CONTRACT=1 go test ./internal/adapters/localapi -run TestLocalAPIV1OperationSetIsFrozen
```

PowerShell: `$env:UPDATE_LOCALAPI_CONTRACT=1; go test ./internal/adapters/localapi -run TestLocalAPIV1OperationSetIsFrozen`.

## Desktop client copy

`lv24-brain-desktop` keeps a byte-identical copy of `openapi.json` at
`src/shared/api/openapi/localapi-v1.json` and generates its types from it. Do not
edit the desktop copy by hand; after an engine contract change run, from the
engine repository:

```sh
cp internal/adapters/localapi/openapi.json ../lv24-brain-desktop/src/shared/api/openapi/localapi-v1.json
cd ../lv24-brain-desktop && npm run api:generate && npm run api:check
```

PowerShell: `Copy-Item internal/adapters/localapi/openapi.json ../lv24-brain-desktop/src/shared/api/openapi/localapi-v1.json`
followed by `npm run api:generate` in the desktop checkout. Commit the contract
copy and the regenerated `src/shared/api/generated/schema.d.ts` together.
