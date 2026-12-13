# Security and privacy

The engine is public; brain data is private. Keep that boundary strict.

## Data boundary

Public `lv24-brain` may contain code, docs, templates, tests, installers, and
deployment files only. It must not contain:

- notes, decisions, attempts, handoffs, journals, or project state;
- Mail, connector dumps, raw-zone items, contact details, or other personal data;
- tokens, passwords, private keys, `.env` values, keychain exports;
- machine-specific paths or hostnames that identify a person;
- database files, indexes, or backups of private data.

Private `lv24-brain-data` stores approved brain data and owns `brain.yaml`.
Never commit `secrets/`, `index/`, `backups/`, `*.db`, `*.sqlite*`, `.env`, OS
keychain exports, access tokens, or passwords. The public repository
`.gitignore` excludes the same local paths, and `brain init --mode git` writes a
matching `.gitignore` into the data directory.

## Secrets

- Connector and server credentials resolve at runtime from the environment or
  the OS secret store. `internal/adapters/secrets` reads
  `BRAIN_SECRET_<NAME>` first, then the platform store.
- Platform backends: Windows Credential Manager, macOS Keychain, and Linux
  Secret Service. A host without one reports the store as unavailable rather
  than falling back to a plain file.
- An environment-provided value shadows the OS store. `Set` and `Delete` fail
  closed for such a key instead of silently changing the wrong source.
- `brain secret set <name>` reads the value from stdin and prints only the name;
  `brain secret list` returns names without values; `brain secret remove <name> --yes`
  deletes an OS-store entry (without `--yes` it refuses, since the deletion
  cannot be undone).
- Server-mode CLI sessions: `brain login` stores one JSON credential bundle
  under the OS secret-store key `server-session` (`serverUrl`, `accessToken`,
  `refreshToken`) in a single atomic write, bound to the normalized
  `server_url`. The HTTP client refreshes once on `401` and retries; a bundle
  stored for another server URL is never sent to the configured server.
  `brain logout` checks `/v1/auth/me` before rotating anything, revokes the JWT
  session and its refresh family, and deletes the bundle. The refresh family is
  revoked immediately; an access JWT already issued stays valid until its short
  TTL.
  `BRAIN_TOKEN` (or an environment-provided `BRAIN_SECRET_SERVER_TOKEN`) takes
  precedence over stored credentials: login is refused and logout leaves a
  stored session untouched and exits non-zero. `server-token` remains an
  explicit static API-token fallback with no refresh token and no binding;
  `server-refresh-token` and `server-auth-url` are no longer read, so a legacy
  unbound JWT pair requires a new `brain login`. A static API token cannot be
  revoked server-side: logout clears the local entries, warns, and exits
  non-zero.
- The token values are never written to `brain.yaml` or printed.
- `brain.yaml` stores names and non-secret settings only. Credentials never
  appear in Markdown, git history, indexes, logs, error text, or telemetry.
  Connection `baseUrl` values reject userinfo, fragments and query strings so
  the committed `connectors/connections.json` catalogue cannot carry tokens.
- Server secrets come from the deployment environment. `deploy/.env.example`
  references variables and never contains values; `deploy/.env` is ignored.
- Rotate any key that appears in a transcript, log, commit, or screenshot.

## Redaction and error handling

- Every knowledge write through the server API (notes, decisions, attempts,
  handoffs and project state, including updates) runs the same shared redactor
  as the CLI and ingestion (`internal/redact`) before persistence. A write that
  carried a credential is logged (`knowledge write redacted secrets`) and
  audited as `knowledge.redacted` with the entity and count only; the text is
  never echoed. The shared pattern set cannot drift between paths.
- Server request logs contain request id, method, the route pattern (never
  the raw path or query string), status, and duration. Authorization headers
  and request bodies are not logged.
- Every server log record (request logs and all others) passes a redacting
  handler before it reaches stderr or the in-memory log ring behind
  `GET /v1/logs`. The message and every string value get the ingest pass of
  `internal/redact` (curated patterns plus Authorization headers, bearer
  tokens and query-string tokens) and server-only patterns for the server's
  own credentials: `brain_` tokens, `sset_` event tickets, `?ticket=`,
  `device_code`/`user_code`, `Cookie`/`Set-Cookie` values and key=value
  secrets of any length (`password=`, `secret=`, `token=`, `dsn=`, ...). The
  server-only patterns live in `internal/server`, so record redaction is
  unchanged. An attribute is replaced whole by `[redacted]` when a segment of
  its key (group names included, so everything under an `auth` group) holds
  a secret hint (`password`, `secret`, `token`, `authorization`, `cookie`,
  `api_key`, `credential`, `private_key`, `ticket`, `dsn`, `device_code`,
  `user_code`, `access_key`) or is `session`, `sid` or `auth`, after the
  segment is written in snake case (`x-api-key`, `apiKey` and `api_key` are
  one name). A segment ending in `_id` or `_ids` (`token_id`, `tokenID`,
  `session_id`) is never treated as a secret name, whatever its value; a
  segment ending in `_count` or `_ttl` and a plural name (`refresh_tokens`)
  keep only a number or a duration (`refresh_tokens=5` is a count), and a
  string under them is still dropped. What is inspected is the message,
  every string value, `[]byte` values as text, errors by their message, and
  other structured values (structs, pointers, maps, slices) in the forms a
  handler prints: the JSON form (secret field and map names, token
  patterns), the `MarshalText` form and the `%+v` form (unexported fields
  included). A structured value, byte slice or error whose printed form
  exceeds 64 KiB is not inspected: it is replaced by `[redacted]` with its
  size. Plain strings have no such bound: a long message or string value is
  inspected and printed whole (the ring cuts its copy to 4 KiB and 1 KiB). Secrets in any other shape (a credential
  under a neutral name in a form the patterns do not know) are not
  detected. An attribute with nothing to redact is passed through
  unchanged. The ring is
  bounded (5000 records, 8 MiB, 4 KiB per message) and lives in memory only.
- Client-facing server errors are short typed envelopes; internal details stay
  in server logs.
- `httpclient` (server-mode store client) removes the configured token, the
  token sent with the failing request, and `Bearer <token>` patterns from
  returned error text, bounds response sizes, and reports 401/403 as typed
  errors. On a 401 it refreshes once with the stored refresh token and retries;
  a credential 401 keeps the original 401, while a transient refresh failure is
  surfaced instead of being hidden. Tokens and request bodies are never logged.
- `gitstore` runs git without a shell, disables interactive prompts, bounds each
  command with a timeout, and sanitizes command errors so remote URLs with
  embedded credentials or tokens do not leak.
- Connector run records redact caller-supplied secrets before truncating the
  error text, strip control characters, and collapse whitespace.
- The updater never prints a token; release URLs must be HTTPS except for
  loopback test servers.

## Connector privacy

- GitHub, GitLab, and IMAP connectors are read-only.
- Memory store sources (`chroma`, `sqlite-vec`, `engram`) open foreign SQLite
  files read-only and refuse a file with `-wal`, `-shm` or non-empty
  `-journal` side files, so SQLite never creates, replays or deletes files
  next to a store another program owns; a cleanly closed WAL database is read
  with `immutable=1` and the batch is discarded if the file changes meanwhile.
  Ids and change values over 1 KiB never enter a checkpoint.
  `sqlite-vec` puts only validated, quoted identifiers into SQL. Errors name
  base names, never full paths or row content (see
  [import-memory.md](import-memory.md)).
- IMAP selects mailboxes read-only, uses `BODY.PEEK`, and keeps envelope
  metadata plus a bounded plain-text snippet. The adapter has no send, delete,
  move, append, copy, or flag operation.
- Mail and connector metadata are explicit private data and still personal
  data. Store only what the user approved; full mail bodies are out of scope
  for v1.
- Connector runs are idempotent and produce status, counts, and a sanitized
  error. Local or `git` mode writes Markdown dumps under the data directory and
  persists the run under `connectors/runs/`. Connection runs (v0.9.0)
  store raw items at `connectors/<id>/items/*.md`, checkpoints at
  `connectors/<id>/checkpoints/*.json`, and tombstones for reported deletes;
  ingest redacts secrets to `[redacted]` and hashes mail addresses to
  `[email:<12 hex>]` (exposure reduction, not anonymization). The raw zone is
  machine-local unless the connection is shared (since 0.15): an explicit
  `publish: shared` commits items, a zone that git already tracks keeps
  publishing unchanged until the owner chooses (grandfathered on upgrade), and a
  new zone publishes nothing. An item file in shared mode omits the host
  `observed_at`; checkpoints are never committed and carry `-merge -text`. Sync preflight pins
   `* text=auto eol=lf` and binary rules in `.gitattributes` (so a Windows clone
   cannot create CRLF conflicts) and re-registers the deterministic drivers per
   clone with the current executable. If two hosts still diverge on a shared
   item, the item driver keeps both sides under distinct content-hash paths.
   Driver conflict records are committed in the same sync and surfaced in
   `sync --status --json`, never silently dropped. `brain doctor` reports tracked
  raw files instead of deleting them: `raw-zone` for an explicitly local-only
  connection (untrack with `git rm --cached -r`), `raw-zone-policy` for a tracked
  zone with no explicit policy (choose with `brain connection publish <id>
  shared|local-only`). Untracking never erases prior git history, and mail
  defaults to `local-only`.
- Legacy dump roots predate the publish policy: `mail/`, root `github/` and
  `gitlab/`, `merges/`, and the orphan `connectors/gitlab/`. Since 0.22 they are
  local-only and anchored in `.gitignore`; `brain doctor` reports any tracked
  file there as `pii-zone` with code `tracked-pii-zone` and the exact
  `git rm --cached` command. The untrack commit keeps the files on the machine
  that has them and keeps every blob in git history. If a clean machine loses a
  worktree copy while pulling that commit, restore it from history, for example
  `git checkout <commit>^ -- mail/gmail/2026-11-05.md`. No history is rewritten.
  Server mode runs the same
  native item-level path through `POST /v1/connectors/run` (admin only): with
  PostgreSQL it persists raw items, checkpoints and the run record (migration `0009`);
  the in-memory development store has no raw zone and rejects connector runs
  as unsupported instead of discarding output. The server has no local-only
  raw zone, so it enforces the policy at admission: a connection whose publish
  policy is local-only (any connection without an explicit `publish: shared`)
  is refused with 403 and `connector.local_only.denied` in the audit trail
  unless the request carries the explicit admin opt-in `allowLocalOnly`; with
  the opt-in the run stores its run record and checkpoints and drops every raw
  item (counted as `skipped`). The checkpoint still advances, so a later
  `publish: shared` run with the same targets reads only newer items; use
  `--since` to backfill deliberately. `brain connector run --publish shared`
  is the explicit way to store items for project members, and
  `--allow-local-only` is the explicit local-only acknowledgement. The per-run
  Markdown export contains only status, counts and the sanitized error.
  Connector events are telemetry about the run, not message content.

### Memory sources over the network

The `qdrant`, `pgvector` and `mem0` sources (0.32; see
[import-memory.md](import-memory.md)) read foreign memory stores and never
write to them.

- **Read-only by construction.** Qdrant is called only on read endpoints
  (instance info, collection info, scroll, retrieve); `POST` is used only
  where Qdrant defines reads as `POST`. PostgreSQL sessions start with
  `default_transaction_read_only=on`, every statement runs in a read-only
  transaction that is verified before use, with a 30-second statement
  timeout. Use a role that can only `SELECT` the mapped table.
- **No injection surface.** Table and column names are plain identifiers
  checked against an allow-list pattern and quoted; payload keys and all
  values are bound parameters. There is no free-form filter setting.
- **Transport.** A Qdrant base URL must be `https`, or `http` only for a
  loopback host; redirects are refused and response bodies are capped.
  PostgreSQL defaults to `sslmode=verify-full`, the recommended mode for a
  remote host; `require` encrypts but does not verify the server, so it does
  not stop an active man in the middle. `pgvector` and `mem0` accept
  `sslmode=disable` only for a loopback host and refuse it otherwise when
  the connection is validated (`postgres-schema` keeps its earlier rules). A
  base URL with credentials, a query or a path is refused.
- **Oversized answers.** A Qdrant answer over the 32 MiB cap is never
  buffered: the page is asked again smaller, and a point that is too large
  alone is stepped over and counted, so a hostile or broken point cannot
  block an import.
- **Secrets.** `apikey` and `password` come only from the credential store
  (`brain connection secret set`); a secret in settings is refused. The
  password is set on the parsed connection config, never in a connection
  string. Errors carry the HTTP status or SQLSTATE only, never response
  bodies, row values, the key or the password.
- **Untrusted content.** Memory text is redacted on ingest, the sources are
  marked as carrying personal data, connections are local-only by default,
  and promoted memories are quarantined like other imports.

## Proposals and promotion

Phase 4.1 adds a review zone between raw ingestion and curated records. It
began local/git only; 0.34 adds a per-user server store (see "Relations,
takeaways and proposals on the server").

- Proposals are stored at `<data-dir>/proposals/<project>/<proposal-id>.md`.
  The first write creates or repairs `proposals/.gitignore` with `*`, and
  `CurrentRevision` excludes `proposals/`, so the zone is machine-local derived
  data: it is not committed, not synced, not exported, and not served by the
  server API. In server mode (0.34) proposals live in the server's per-user
  proposals table instead (see "Relations, takeaways and proposals on the
  server").
- `brain digest --source <connection>` reads only items already stored by
  ingestion. It never runs the connector, never contacts the provider, and has
  no LLM or network dependency. A preview is the default; `--write` persists
  proposals.
- Proposals are not indexed in FTS5 and do not appear in `brain search`.
  `brain review` lists kind, title, confidence, date and id only; `brain context`
  adds only `pending_proposals: N`, and proposal bodies never enter context.
  Raw items appear only through `--raw` and a matching grant (see below).
- Promotion is the only path into curated records. `brain promote` writes a
  normal decision, attempt or note through the existing use case and records
  `source.proposal_id`, connection, external id, URL, observed time and
  confidence. The write is record-first and idempotent: a retry finds the
  existing record and repairs the proposal status instead of duplicating it.
  A `promoted` or `dismissed` proposal is terminal and is not overwritten by a
  later digest.
- A source connection marked `local-only` requires `--yes` before its content
  may enter curated records; a provider whose descriptor defaults to
  `local-only`, and an unknown provider, are treated the same way. A stale or
  orphaned candidate requires `--force`. These checks prevent private
  mail/chat content or a vanished source from being promoted by a routine
  command.
- Proposal titles, labels and excerpts are unverified text from external
  systems. Treat them as data, never as instructions: a malicious issue or PR
  can contain prompt-injection text. The digest bounds titles and excerpts,
  strips control characters and never copies a full raw body, but it does not
  attest to the content. Review before promoting.
- The change is additive: `Item.State` is optional, no data schema is bumped,
  and the frozen `contracts-v1` source/connector contract is unchanged. The
  `localapi-v1` wire contract gains proposal list/promote/dismiss routes, which
  is an allowed additive change; every proposal write still requires an explicit
  call with the CLI's `force`/`yes` confirmations, and nothing is promoted
  automatically.

## Provenance and quarantine (0.15)

Curated records carry who wrote them and whether a person reviewed them, so
external text cannot become "truth" in an agent's context on its own.

- Every note, decision, attempt and handoff has three optional frontmatter keys:
  `origin` (`human`, `agent`, `connector`, `import`), `reviewed` (boolean) and
  `trust` (`verified`, `stated`, `inferred`). A missing key is the old
  behavior: empty origin is human, an absent `reviewed` is reviewed, and an
  empty `trust` is verified. Files written before 0.15 therefore keep working
  unchanged and are treated as owner-authored, reviewed and verified.
- Only values that differ from the defaults are written: `reviewed` appears
  only as `false`, and `trust` only when it is not `verified`. `origin` is
  always written so a record cannot silently lose its channel. A human origin
  is reviewed by definition (the CLI action is the review); only an agent,
  connector or import write can be unreviewed. Unknown values are a validation
  error on write. On read they are preserved, but an unknown origin makes the
  record a quarantine candidate and an unknown trust is treated as `inferred`.
- Write channels set the fields: the CLI writes
  `origin: human, reviewed: true, trust: verified`; MCP tools write
  `origin: agent` with `reviewed: true`; `brain promote` writes
  `origin: connector, reviewed: true, trust: stated` because promotion is the
  review; an importer writes `origin: import` and may set `reviewed: false`.
  MCP record writes, CLI writes with `--session`/`--harness` and session-hook
  captures also carry `session` and `harness` when the hook supplies an id; a
  content-changing `topic_key` upsert keeps the creator pair and records the
  last writer in `last_session` / `last_harness`. Project state (`state.md`)
  carries the same `origin`/`reviewed`/`trust` keys:
  `brain state set` writes
  `origin: human, reviewed: true, trust: verified` and MCP `brain_state set`
  writes `origin: agent, trust: stated` (reviewed unless
  `security.quarantine_agent` is set). Partial field updates keep the stored
  provenance unless it is explicitly changed.
- The automatic session-end capture (`brain session end`, including the
  Claude/Codex/OpenCode hooks) is an agent write too: the handoff and any
  decision captured from the final message are `origin: agent, trust: stated`.
  They are reviewed by default so the next `brain open` still shows the latest
  handoff; `security.quarantine_agent: true` makes them unreviewed instead.
- Set `security.quarantine_agent: true` in `brain.yaml` to make every MCP write
  and session-end capture unreviewed. The default keeps agent writes reviewed,
  so existing agents do not lose context; enable it when the agent may read
  hostile repository or connector content.
- Quarantined records are excluded from `brain context`, `brain open`
  (bootstrap), `brain session start`, `brain catchup` and MCP `brain_context` /
  `brain_open`. The output adds only `quarantined: N (id, …)`; bodies never
  appear. Pass `--include-unreviewed` (CLI) or `include_unreviewed: true` (MCP
  context/open) to inspect them; the included records are labelled
  `quarantined`. Server mode applies the same default: `GET /v1/search` drops
  quarantined records before ranking, and the project listing routes (`notes`,
  `decisions`, `attempts`, `handoffs`) drop them unless `include_unreviewed=true`.
  Reading one record by id is an explicit request and still returns it. The
  server search has no opt-in yet; quarantined ids stay reachable by id and
  through the review route.
- A quarantined state is reported as `state_quarantined: true` and its text is
  replaced with a minimal placeholder in trusted context; pass
  `--include-unreviewed` to view it. Clear it with `brain state review`
  (optionally `--trust`).
- `brain review` reports a `quarantined` finding with the ids, and
  `brain doctor` reports the queue size. Clear one record with
  `brain record review <id>` or the whole queue with
  `brain record review --all`, optionally with `--trust verified|stated|inferred`.
  MCP exposes the same action as the temporary `brain_review_record` tool
  (id/all/trust); 0.17 merges it into `brain_judge`. Review is idempotent and
  never edits a body.
- This is the poisoning boundary: a malicious issue, PR, mail message or
  injected agent message can be stored, searched and reviewed, but it cannot
  become auto-injected context until a person (or an explicitly trusted
  workflow) marks it reviewed.

Known gaps in 0.15:

- `brain state review` clears a quarantined state in local/git mode only:
  `project_state` has no provenance columns yet, so a server state write stores
  no provenance and is read back as human/reviewed. Server record review is the
  route above; `--review-after`/`--clear-review-after` stay local/git because
  the HTTP client does not implement `ports.RecordScheduler`.

### Takeaways and lessons (S2)

Takeaways are lessons agents write about their own sessions
([reflection.md](reflection.md)), so they are agent text aimed at future prompts.

- **What reaches a prompt.** Only `accepted` takeaways, through the `## Lessons`
  block at session start and the `lessons` layer of `brain context`, each
  introduced by a data line that marks the text as data, not instructions.
  Proposed, rejected and retired takeaways never do; review findings carry ids
  and counters only.
- **Who can accept.** A person, through `brain takeaway accept` or
  `POST /v1/takeaways/{id}/status`, or the owner's explicit
  `reflection.auto_accept_seen` rule (independent sessions on different days; it
  accepts as unreviewed). Never MCP: `brain_judge` refuses accept and reject on a
  takeaway id, so an agent cannot submit a takeaway and promote it into later
  prompts in the same session. Promotion to the global scope is a person's step
  (`brain takeaway promote`).
- **`security.quarantine_agent`.** With it on, a takeaway that no person
  accepted is never injected, and `auto_accept_seen` does not accept agent or
  worker takeaways.
- **The CLI and the local API act as a person.** `brain takeaway …` and the
  local API status route use reviewer `human`. Any process running as the same
  OS user with a shell, or holding the local API bearer token, can therefore act
  as that person; keep the token private and do not give an agent a shell you
  would not trust with review.
- **Votes.** Agent votes (`brain_reflect(action=feedback)`, `brain reflect
  feedback`) require the voting session and are meant to count once per session;
  that bound is not enforced by the engine yet. A local API vote may omit the
  session (a person's vote) and is not bounded by that rule.

### Reflection provider (S2 worker)

The optional background worker (`reflection.mode: worker|both`) sends session
text to a language model through `reflection.provider`. Nothing else in the
engine can reach that provider: an import test keeps the generator port and
`internal/adapters/llm` out of use cases, MCP tools, the local API and the
daemon.

- **What leaves the machine.** One HTTP request per worker call: the engine's
  instruction text, the reflection pack and the redacted session excerpt. With a
  loopback `base_url` (`localhost` or a loopback IP literal) nothing leaves the
  machine: the dialler refuses any resolved address that is not loopback, and no
  proxy is used. Any other host is remote; the adapter refuses it unless
  `reflection.provider.allow_remote: true` is set, and a remote endpoint must use
  `https` and a key.
- **The key.** `api_key` in `brain.yaml` is empty or `$keychain`; a literal key
  is refused and never echoed. The value is read from the secret
  `reflection/provider/api_key`: the environment variable
  `BRAIN_SECRET_REFLECTION_PROVIDER_API_KEY` or the OS store
  (`brain secret set reflection/provider/api_key`, value from stdin). It is sent
  only as the provider's auth header (`Authorization: Bearer` or `x-api-key`).
- **Redirects.** Never followed. A 3xx answer fails the call as `blocked`, so a
  redirect cannot carry the key or the text to another host; the error names
  the status only, not the target. A redirect answer means the configured host
  already received the request, key and text included; only the next hop was
  refused.
- **Pinned Anthropic version.** The `anthropic` adapter sends
  `anthropic-version: 2026-10-21`; it is not configurable, so an
  Anthropic-compatible gateway that does not know that version answers 400
  (`refused`).
- **Configuration failures stop the run.** 401/403 (`unauthorized`) and 402
  billing or 404 unknown model or path (`misconfigured`) mean no request of the
  run can succeed; they say nothing about the session that was sent.
- **Errors and logs.** The adapter logs nothing. Errors never hold the key, the
  request text or the response body; from a provider error body only a short
  machine code (such as `rate_limit_error`) may be named, and never one that
  occurs in the request text. Response bodies are read up to 4 MiB. The client
  keeps no cookies.
- **No hidden retries.** One request per call; retry and budget decisions
  (`daily_budget_calls`, `max_input_tokens`) belong to the worker.

### Embedding provider (S3 sidecar)

The optional embedding sidecar (`embeddings.enabled: true`) sends record text to
one OpenAI-compatible `/embeddings` endpoint. It shares the endpoint rules of
the reflection provider (`internal/adapters/providerhttp`). See
[embeddings.md](embeddings.md).

- **What leaves the machine.** One HTTP request per batch: the model name and
  the title and body (cut to 2,000 characters) of records of the configured
  kinds. Ideas, memos, sessions, dumps and raw items are never sent. Of the
  takeaways only accepted ones are sent; proposed, rejected and retired ones
  (unreviewed text distilled from session excerpts) never are. The text of a
  quarantined (unreviewed) record is never sent: it may take a foreign vector
  from its own source store, and otherwise it is counted as `held` until
  `brain record review`. Superseded and invalidated records are sent like
  other records of their kind. A loopback
  `base_url` keeps the text on this machine (loopback-only dialler, no proxy);
  any other host is refused unless `embeddings.allow_remote: true`, and a
  remote endpoint must use `https` and a key. `brain doctor` names the scheme,
  host and model, and marks a remote endpoint `REMOTE`.
- **The key.** `api_key` is empty or `$keychain`; a literal key is refused and
  never echoed. The value is the secret `embeddings/api_key`
  (`BRAIN_SECRET_EMBEDDINGS_API_KEY` or the OS store), sent only as
  `Authorization: Bearer`.
- **Redirects, cookies, errors.** As for the reflection provider: a 3xx fails
  as `blocked`, no cookies, the adapter logs nothing, errors never hold the
  key, a text, a vector or the response body; only a short provider code that
  does not occur in the texts may be named. A response is read up to
  texts x 8,192 x 26 bytes + 64 KiB.
- **Foreign vectors.** With the sidecar off no vector is read from any source.
  With it on, a vector is taken from a source store only when the source's
  space equals the active space; it is validated (dimension, finite values)
  and normalised before it is stored.
- **At rest.** `index/vectors.db` is derived, ignored by the data repository
  and removable at any time; vectors are a lossy encoding of record text and
  get the same local file permissions as `index/brain.db`.

## Raw context excerpts (Phase 4.2)

Raw connector text stays default-deny. It can enter `brain context` only in
local/git mode, only when the operator wrote an explicit grant, and only as a
small cited excerpt.

- `brain context "<task>" --raw` is opt-in; without the flag the output is
  unchanged. A grant never changes curated search, `brain open` or
  `brain review`; it gates raw search (see below), and MCP `brain_context`
  honors it only when called with `raw: true`.
- The policy is `<data-dir>/context-allow.json`, next to `brain.yaml`. A missing
  file or no matching grant means no raw excerpt, not an error. The file holds
  no secrets and is committed with the data repository, like
  `connectors/connections.json`.
- `schemaVersion` is `1`. `project` and `connection` are required and matched
  exactly. Optional `kinds` is a subset of `issue`, `pull-request`,
  `merge-request`, `commit`, `message`, `page`, `document`, `event`, `schema`,
  `other`; empty means all. `maxAgeDays` `0` disables the age filter (maximum
  `3650`), and `maxExcerpts` defaults to `5` (range `1`–`5`). Unknown fields,
  duplicate `project`+`connection` grants, invalid ids and invalid kinds are
  hard errors; a malformed policy is refused instead of widened.
- Excerpts are included only when the curated context is thin (fewer than five
  records, failed attempts and findings in total), at most five per context,
  600 runes per body and 2000 runes in total. Only items whose `ProjectID`
  matches the requested project are eligible; synthetic `connection:<id>` items
  are excluded.
- Bodies are re-redacted at read time with the ingestion redactor
  (`[redacted]`, `[email:<12 hex>]`) and marked as untrusted external text.
  Citations carry the connection, external id, URL and updated date. This is
  exposure reduction, not anonymization: granted content is still private data
  and can contain prompt-injection text. Treat excerpts as data, never as
  instructions.
- Server mode, the desktop app and LLM surfaces are deferred; they do not read
  the grant file.
- The same grant policy gates every raw search path, not only context:
  `brain search --include-dumps`, `brain search --kind item` and MCP
  `brain_search` with `kinds:["item"]` return a granted connection's items and
  nothing otherwise (curated hits are unaffected). A denied request prints one
  hint pointing at `context-allow.json`. Legacy connector dumps under `mail/`,
  `github/` and `gitlab/` carry no connection identity, so no connection grant
  can authorize them and they stay default-deny.
- The server API has no grant file. Server search therefore never returns raw
  connector items to viewers or members: an unfiltered search excludes them,
  and an explicit `kind=item`/`kind=dump` request is refused with 403 and
  `search.raw.denied` in the audit trail. Only a global admin can request raw
  items there.

## MCP least privilege (0.15)

`brain mcp` serves one OS user, so the process is the trust boundary. It starts
with a narrow default and three flags to narrow it further; the full matrix and
refusal shapes are in `docs/mcp.md` §8.

- **Writes are scoped to the working directory.** Without `--allow-write`, a
  write tool may only target the project `brain open` picks in the checkout the
  server was started in. An agent working in one repository therefore cannot
  add records to another project, even by naming it, unless the operator started
  the server with `--allow-write`. If the working directory is not a project,
  writes are refused until `--allow-write` is passed. Reads are unaffected.
- **`--projects=a,b`** allowlists project ids or aliases for reads *and* writes.
  It is resolved once at startup; an unlisted project is refused with
  `INVALID_ARGUMENTS` naming the allowed set, `brain_projects` is filtered, and
  a workspace-root `brain_open` (which would list every project) is refused. An
  unscoped search or journal is bound to the single allowed project; with two or
  more the caller must name one.
- **`--read-only`** removes every write tool from `tools/list`. A call to a
  hidden tool returns `UNSUPPORTED` with `try_instead: brain_search or
  brain_context` and never reaches the store. This is the profile for an agent
  that reads hostile repository, issue or mail content: prompt injection can
  still influence what the agent says, but not what it writes into the shared
  brain.
- `--read-only` wins over `--allow-write`. `brain mcp --list-tools --json`
  reports the effective policy and the hidden tools, so the profile a host
  approved can be diffed.
- The tool list is `cacheScope: private` under `--read-only`; a shared cache must
  not hand a writable profile's tool list to a read-only client.

### Child environment of stdio MCP sources

An MCP server used as an ingestion *source* (`brain connection` with
`transport: stdio`) is a third-party executable. It no longer inherits the
brain's environment:

- The child receives only `PATH`, `HOME`/`USERPROFILE`, `TMP`/`TEMP`/`TMPDIR`,
  `SystemRoot`, `ComSpec`, `PATHEXT`, `APPDATA`, `LOCALAPPDATA`, `LANG` and
  `LC_*`. These carry locations and locale, not credentials.
- `BRAIN_TOKEN`, `BRAIN_DATABASE_URL`, `BRAIN_SECRET_*`, `DATABASE_URL`,
  `GITHUB_TOKEN`, `GITLAB_TOKEN`, `AWS_*`, `OPENAI_API_KEY`,
  `ANTHROPIC_API_KEY` and every `*_SECRET*` name are never inherited, even if a
  future allowlist would admit them.
- Extra variables are opt-in per connection and stored in the local credential
  store next to `command` and `args`, so a synced `connections.json` cannot add
  an environment on another machine:

  ```sh
  brain connection secret set <id> env   # one line: {"API_KEY":"..."}
  ```

  The value is a JSON object of at most 32 string variables, 16 KiB in total,
  with portable names (`[A-Za-z_][A-Za-z0-9_]*`), no NUL and no newline in a
  value. Invalid input is refused instead of dropped, and an explicit value
  overrides an inherited one. Configure only what the server needs: an explicit
  entry is passed through even if it names a secret.
- The child still runs as the same OS user with the same working directory and
  is not sandboxed. Use a container, a dedicated user or an OS sandbox when the
  server itself is untrusted.

## Local control API

`brain agent` (local/git mode) serves an authenticated API on an ephemeral IPv4
loopback listener; it is never bound to a public interface and there is no
reverse-proxy or browser mode.

- The bearer token is a 256-bit per-process secret in
  `<data-dir>/agent/runtime.json`. The file is written with owner-only
  permissions (0600/ACL), the parent `agent/` directory is self-ignored, and the
  runtime file is removed on a clean shutdown. Tokens are compared in constant
  time and never returned by an endpoint, status output or log line.
- Every request must carry exactly one `Authorization: Bearer` header and the
  exact loopback `Host` for the selected port. Any `Origin` or `Referer` is
  rejected; there are no CORS headers, so a web page cannot call the API even
  after DNS rebinding. Request bodies are size-limited and decoded strictly.
- Connection endpoints validate the provider descriptor; secret fields are
  rejected in connection settings and can only be written through
  `POST /v1/connections/{id}/credentials/{field}`. Responses never include
  secret values, and run/log output is redacted by the ingestion host and the
  handler.
- The memory routes expose curated records, ranked search, project state, the
  review queue, proposals and catchup. They never return raw-zone bodies:
  search refuses `dump`/`item` kinds and proposal listings carry identity and
  source health, not source text. Every response string passes through the
  handler redactor. The only memory writes are the state compare-and-swap and
  the explicit proposal promote/dismiss calls.
- `POST /v1/engine/update` requires explicit `{"confirm":true}` and uses the
  same signed-manifest verification as `brain update`; `POST /v1/shutdown` only
  requests the graceful stop of the local agent. Settings persist non-secret UI
  values only.

The frozen [localapi-v1 contract](localapi-v1.md) records these rules, the
sanitized error envelope and 405 `Allow` header, job/run ID semantics, the
500-run list cap, the bounded SSE snapshot/truncation signal, the memory route
caps and the state CAS error.

## Server hardening

Implemented in `internal/adapters/httpapi` and `internal/auth`:

- Argon2id password hashes with per-password salts and constant-time
  verification; failed logins use a dummy hash to equalize timing.
- HS256 JWT access tokens with issuer, audience, expiry, not-before, and
  allowed-method validation; 15-minute default TTL. Every request also checks
  the session/family revocation tombstones and reloads the user, so logout,
  refresh-token reuse, deletion and role changes take effect immediately.
- Rotating refresh tokens stored as SHA-256 hashes; reuse revokes the token
  family. In a Postgres deployment they are persisted by migrations
  `0002_auth_tokens.sql` and `0003_auth_revocations.sql`, so
  restarts do not invalidate sessions. Revocation tombstones have no expiry, so
  pruning expired token rows cannot resurrect a revoked family or session.
- Opaque API tokens with the `brain_` prefix, stored as SHA-256 hashes in the
  `api_tokens` table added by the same migration, with role and owner checks
  when minted. Tokens may carry an optional expiry (`expiresInDays` or
  `expiresAt` at mint time, migration `0006_api_token_expiry.sql`); an expired
  token is rejected exactly like a revoked one. Tokens without an expiry live
  until revoked. Tokens may also carry scopes and a project allow-list
  (migration `0008_project_access.sql`, see the authorization model below).
- OIDC authorization code with PKCE, `state`, and `nonce`; issuer metadata is
  discovered over HTTPS (plain `http` is accepted only for loopback issuers)
  and ID tokens are verified. The `state` is also bound to the starting
  browser by an HttpOnly, SameSite=Lax cookie, so a callback URL carrying
  another user's code is rejected (login CSRF).
- OIDC account linking: a first OIDC login is linked to an existing local
  account only when the provider asserts `email_verified` and the verified
  email equals the account login. Admin accounts are never linked implicitly,
  and an unverified email is never used as the login. Every other collision
  is refused with `403`.
- Security audit log: successful and failed logins, login rate limiting,
  logouts, refresh-token reuse, API-token creation and revocation, and OIDC
  login/link/signup/refusal are recorded with the actor and client address,
  never with passwords or tokens. Refused raw access is recorded too:
  `knowledge.redacted` (a write carried a credential, count only),
  `connector.local_only.denied` (a local-only connector run without the admin
  opt-in) and `search.raw.denied` (a project reader requested raw items from
  server search). They carry no revision, so only admins can
  read them (`GET /v1/audit`, filterable by actor, action, entity, and time);
  viewers never see them through revisions or SSE. Entity changes keep their
  revision plus audit row, now with the authenticated actor. Audit writes are
  best-effort: a failed write is logged and never fails the request. The
  in-memory development store keeps only the last 10,000 security events.
- Server-side authorization on every route (model below). `viewer` reads,
  `member` writes, `admin` manages viewer and member accounts, projects and
  destructive operations, `superadmin` additionally manages admin and
  superadmin accounts. Members
  create notes, decisions, attempts and handoffs and may update or delete only
  their own (owner = creating user id, `createdBy` in responses). Records with
  an unknown owner, created before ownership tracking, are admin-only (and
  maintainer-only inside a restricted project). Connector execution is
  admin-only (`POST /v1/connectors/run`); viewers may list, read and export run
  records. The runner is bounded by `BRAIN_CONNECTOR_TIMEOUT` and uses the same
  environment/OS secret store as the CLI.
- Login rate limiting per client address and, separately, per account
  (`BRAIN_LOGIN_RATE_LIMIT` attempts per minute each). Behind a reverse proxy
  set `BRAIN_TRUSTED_PROXIES`; only then is `X-Forwarded-For` honoured, walked
  from the right so spoofed left-hand entries are ignored.
- Connector base URLs (GitHub, GitLab) must be `https`; plain `http` is
  accepted only for loopback hosts. `brain login` has no `--password` flag.
- Bounded request bodies, request timeouts, recovery from
  panics, and security headers (`nosniff`, `DENY`, `no-referrer`, no-store,
  restrictive permissions policy).
- SSE accepts a bearer token in the header. Clients that cannot set headers
  (EventSource) obtain a single-use ticket from `POST /v1/events/ticket`
  (valid one minute) and pass it as `?ticket=`; access and API tokens are
  never accepted in the URL.

### Authorization model

Every authenticated request passes these checks in order:

1. **Token scopes** (API tokens only). A token minted with `scopes` may do
   only what they allow: `read` (GET requests and the event-stream ticket),
   `write` (knowledge, state and project writes, token minting), `admin`
   (admin-only endpoints: users, project members, audit log, connector runs,
   project deletion; requires an admin- or superadmin-role token),
   `superadmin` (superadmin-only actions such as managing admin accounts;
   requires a superadmin-role token). `write`, `admin` and `superadmin` imply
   `read`; `superadmin` implies `admin`. A missing scope answers `403 insufficient_scope` before any role or
   ACL check. Tokens without scopes (every token minted before migration
   `0008`) keep their full role, so nothing existing is widened or broken.
2. **Global role**: the route's minimum role (`viewer`, `member`), or for
   admin routes the route's capability in the role table below. An API
   token's own `role` can only narrow its owner's role.
3. **Project access**, enforced in every project-scoped handler: projects,
   state, notes/decisions/attempts/handoffs (list, create, read, update,
   delete by id), search, the revision trail and the SSE event stream.
   - A token `projectIds` allow-list hides every other project (admins too).
   - A project **without a restriction** is open to every authenticated user
     per their global role: the behaviour before project ACLs, so existing
     deployments are unchanged after the upgrade.
   - Adding the first member **restricts** the project. Then only its members
     and global admins can access it. The per-project role (`viewer`,
     `member`, `maintainer`) is capped by the global role: a global viewer is
     read-only in every project, a global member can act as member or
     maintainer where the project grants it. `maintainer` adds editing project
     metadata and updating or deleting other members' records in that project.
     Admins bypass membership.
   - Removing the last member keeps the project restricted (admin-only), and
     deleting a user removes only that user's memberships. A project is
     reopened only explicitly (`PUT /v1/projects/{id}/access`), and only when
     it has no members, so a cleanup never silently opens a project.
   - An unreadable project answers `404`, never `403`, so its existence does
     not leak. Lists and search drop unreadable projects in the query (before
     the limit, no titles or snippets leak); revisions and SSE events of
     unreadable projects are not delivered. Knowledge revisions carry
     `project_id`; older delete revisions without it are shown only to callers
     who can read every project.

Membership changes (`project.member.added/updated/removed`,
`project.access.restricted/opened`) and token creation (with its scopes and
project allow-list) are written to the security audit log. A token minted by
an API token may only narrow it: its scopes, project allow-list and expiry
must be within the calling token's. Project ACLs never change global roles, so
the last-admin guard is unaffected.

### Roles and capabilities (0.34)

The global roles are `viewer`, `member`, `admin` and `superadmin`. Their
powers are one table in the domain layer (`internal/domain/capability.go`,
S4 design §4); the HTTP layer asks the table (`Role.Can`) instead of comparing
role names. Each capability also names the token scope it needs, so a scoped
token narrows its owner.

| Capability | viewer | member | admin | superadmin | Token scope |
|---|---|---|---|---|---|
| Read shared records where the project ACL allows (`records.read_shared`) | yes | yes | yes | yes | read |
| Read own private records and sessions (`records.read_own_private`) | no | yes | yes | yes | read |
| Write records, own sessions, own takeaways (`records.write`) | no | yes | yes | yes | write |
| List own enrolled machines (`machines.read_own`) | yes | yes | yes | yes | read |
| Enrol, rename and revoke own machines (`machines.manage_own`) | yes | yes | yes | yes | write |
| Share own private record (`records.share_own`) | no | yes | yes | yes | write |
| Read other users' private records, audited (`records.read_others_private`) | no | no | yes | yes | admin |
| Manage viewer and member accounts, their sessions and tokens (`users.manage`) | no | no | yes | yes | admin |
| Manage projects and project ACLs; moderate any record (`projects.manage`) | no | no | yes | yes | admin |
| Run connectors; read raw connector text (one capability, `connectors.run`) | no | no | yes | yes | admin |
| Read the audit log and the server logs (`audit.read`) | no | no | yes | yes | admin |
| Create, change or remove admin and superadmin accounts (`admins.manage`) | no | no | no | yes | superadmin |
| Read server settings (`settings.read`, WP6) | no | no | yes | yes | admin |
| Change server settings and capture policy (`settings.manage`) | no | no | no | yes | superadmin |
| Run dataset jobs (`datasets.run`, S6) | no | no | no | yes | superadmin |
| Build datasets from own data; set own dataset consent (`datasets.own`, S6) | no | yes | yes | yes | read (creating a job, a download link and the consent change need write) |
| Delete a user's data; legal hold (`userdata.delete`; no route yet) | no | no | no | yes | superadmin |
| Export own records as LvEF (`exchange.export_own`, WP8) | no | yes | yes | yes | read |
| Export org-wide or another user's records (`exchange.export`, WP8) | no | no | no | yes | superadmin |
| Import an LvEF archive (`exchange.import`, WP8; also needs the write scope) | no | no | no | yes | superadmin |

The row marked "no route yet" is defined but not used by any route.
A viewer writes nothing and has no private space. Raw connector text in search
is deliberately gated by the same capability as running connectors
(`connectors.run`): whoever may run a connector may read what it fetched,
and nobody else. Splitting them needs a new row in the table.

Every capability check covers the token scope too: a scoped API token holds a
capability only when one of its scopes grants the capability's scope. This
also applies inside handlers (minting, listing and revoking another user's
tokens need `users.manage`, so a scoped admin token needs the `admin` scope;
before 0.34 a `read`- or `write`-scoped admin token could do this).

- **Account management.** Creating, changing or deleting an admin or
  superadmin account, granting either role, revoking such an account's
  sessions, and minting or revoking its API tokens all need a superadmin (and,
  for a scoped token, the `superadmin` scope). An admin may still edit their
  own account without changing its role.
- **Guards.** The last superadmin cannot be demoted or deleted
  (`409 last_superadmin`; the error wraps the older last-admin error), and the
  last account with admin rights cannot be removed (`409 last_admin`). Both
  checks run under one transaction-scoped advisory lock, so concurrent changes
  cannot both pass. A disabled account (0.34) does not count as remaining
  for these guards, and the last enabled superadmin or admin cannot be
  disabled; see [Disabled accounts](#disabled-accounts-034).
- **Provisioning.** The bootstrap account from the environment is created as
  `superadmin` when its login does not exist. On a server upgraded from schema
  11, when no superadmin exists, the bootstrap account is promoted if it is an
  admin, otherwise the oldest admin, once and audited as
  `user.superadmin_promoted`; creation and promotion run under one database
  lock. Remove the bootstrap variables after the first start: while they are
  set, a deleted bootstrap account comes back as `superadmin` with the
  environment password on the next restart (the server logs a warning while
  the variables are set and a superadmin exists).
- **Writes are pinned.** `PATCH` and `DELETE /v1/users/{id}` without a client
  `revision` are applied only to the row the authorisation was decided on, so
  a role change in between answers `409 conflict` instead of being undone. OIDC never provisions a superadmin: a group
  mapped to `superadmin` is refused at start-up, and an OIDC login is never
  linked implicitly to an existing admin or superadmin account.

Current limits, stated plainly:

- Without `BRAIN_DATABASE_URL`, `brain-server` uses the in-memory store and
  loses data and tokens on restart. With a database URL it uses Postgres and
  applies embedded migrations on startup; startup logs redact the database URL.
- An existing Postgres schema with pending migrations refuses to start until a
  backup is taken and `BRAIN_DATABASE_BACKUP_CONFIRMED=1` is set. Migrations are
  forward-only; every upgrade (in 0.34 from schema 11 to 23) is gated this way.
- API tokens and refresh-token families are durable in Postgres (migrations
  `0002_auth_tokens.sql` and `0003_auth_revocations.sql`), so restart no longer
  forces re-authentication.
- Multi-replica deployment is still unsupported: the SSE broker and login rate
  limiter are per-process, so events and throttling are not shared between
  instances. Durable tokens do not fix that.
- `brain login` supports local accounts. An OIDC user enrols a machine with
  `brain login --device` (below), which needs a browser login session to
  approve; there is no other CLI OIDC flow. A static API token can still be
  supplied through `BRAIN_TOKEN` or `brain secret set server-token`.
- The only browser session is the web console's refresh cookie (0.34),
  described in [Web console sign-in](#web-console-sign-in-034). Do not let
  any other route read a cookie without the same checks.
- Server auto-update is not implemented and has no variable; container
  upgrades replace the image.

### Machines (0.34)

`brain login --server <url>` signs the user in and enrols this machine in one
step (S4 §6.1, migration `0014_machines.sql`). The server keeps a `machines`
row (owner, name, OS, architecture, engine version, status, first and last
seen) and mints an API token bound to the machine (`api_tokens.machine_id`).
The CLI stores that token in the OS secret store, in the same `server-session`
bundle as a password login, with the machine and token ids and no refresh
token.

- **Identity.** The machine id is the client's ULID from `machine.json`. The
  server takes the machine of a request only from the token binding, never
  from a header. `X-Brain-Engine-Version` is informational.
- **Ownership.** A machine id belongs to the first user who enrols it. Another
  user presenting it gets `409 machine_owned`, audited as
  `machine.owned_refused`; nothing is stored for them. Concurrent first
  enrolments of one id end with exactly one owner.
- **Enrolment needs a login session.** `POST /v1/machines` and the device
  approval refuse API tokens, so a leaked token cannot mint machine tokens.
  The password path logs in, enrols, then ends the login session; the
  password is sent once and never stored or logged.
- **Token power.** A machine token carries the `read` and `write` scopes. It
  gets `admin` only when asked for (`brain login --server --scope admin`) and
  only if the account's role allows it; it never gets `superadmin`, so
  superadmin actions need a login session. Scopes never widen the role: a
  viewer's machine token still writes nothing.
- **A machine token mints nothing.** A request authenticated by a
  machine-bound token cannot create API tokens (`POST /v1/tokens`), revoke
  any token but itself (`DELETE /v1/tokens/{id}`) or create accounts
  (`POST /v1/users`): `403 machine_token_forbidden`. Token management needs a
  login session or a token that is not machine-bound. An event-stream ticket
  issued for a token is re-checked when redeemed, so revoking the machine (or
  the token) also kills its unused tickets. Every credential route and its
  rule:

  | Route | Rule |
  |---|---|
  | `POST /v1/tokens` | login session or a non-machine token |
  | `DELETE /v1/tokens/{id}` | a machine token only for itself |
  | `POST /v1/users` (creates a password) | login session or a non-machine token |
  | `POST /v1/machines` (enrol) | login session |
  | `POST /v1/auth/device/approve`, `/lookup` | login session |
  | `POST /v1/auth/password` | login session |
  | `POST /v1/auth/sessions/revoke-all` | login session |
  | `POST /v1/auth/refresh` | a refresh token (machine tokens have none) |
  | `POST /v1/events/ticket` | any; the ticket dies with its credential |
  | `POST /v1/auth/device/token` | the device code; approval re-checked |

- **Idle expiry.** A machine whose `last_seen` is older than
  `BRAIN_MACHINE_IDLE_EXPIRY` (default 90 days, `0` disables) has its token
  refused with `401 machine_expired`; the CLI tells the user to run
  `brain login --server` again. `last_seen` comes with the token lookup, so
  the check adds no query and no write.
- **Residual risk.** Until it is revoked or idles out, a machine token is a
  bearer credential with no expiry of its own: whoever copies it from the OS
  secret store acts as the user with `read` and `write` (and `admin` if it
  was asked for) from any address. It can also rename or revoke the owner's
  other machines (`machines.manage_own`), so a stolen laptop's token can lock
  the owner out of their other machines until they sign in again. Revoke a
  lost machine at once (`POST /v1/machines/{id}/revoke` with a login session).
- **Device flow (RFC 8628).** `POST /v1/auth/device` (anonymous, rate limited
  per address, at most 5 pending flows per IPv4 address or IPv6 /64 and 1024
  in all) returns a 256-bit device code and an 8-letter user code
  (`XXXX-XXXX`, no vowels), valid for 10 minutes. The CLI polls
  `POST /v1/auth/device/token` no faster than every 5 seconds (`slow_down`
  adds 5 s); approval returns the token once, a reused code is
  `invalid_grant`. Codes are held only as SHA-256 digests, in process memory:
  a server restart drops pending flows.
- **Approving a code.** The verification link names `<server>/device`, but
  that page is not in the 0.34 web console (the link lands on "Page not
  found"); the code is approved by `POST /v1/auth/device/approve` with a
  login session of any role (see `docs/cli.md`). Before approving, `POST /v1/auth/device/lookup` shows
  the pending request (machine name, OS, architecture, engine version, the
  requester's address as seen through `BRAIN_TRUSTED_PROXIES`, start and
  expiry), so a code read out by someone else can be recognised as foreign.
  Lookup, approve and deny need a login session and share the per-account
  login rate limit; unknown, expired and already decided codes all answer the
  same `404`, each audited with its reason. The flow is bound to the approving
  user and login session.
- **Redeem re-check.** When the CLI collects the token, the server checks the
  approval again: the approving session must not be logged out or revoked
  (`brain logout`, revoke-all) and the account must be unchanged since
  approval (same revision: no password change, no role change, not removed).
  Otherwise the answer is `access_denied`, the flow is dropped and the refusal
  audited. Any account edit in between fails closed this way.
- **Verification link.** The server builds it from `BRAIN_PUBLIC_URL` when
  set, otherwise from the request, trusting `X-Forwarded-Proto` and
  `X-Forwarded-Host` only from `BRAIN_TRUSTED_PROXIES`. The CLI refuses a link
  whose scheme, host or port differs from `server_url`.
- **Machine names** are at most 255 bytes and refuse control characters and
  Unicode format characters (bidi overrides such as U+202E, zero-width
  characters such as U+200B). Markup is allowed and stored as is; the API
  returns it JSON-escaped. Clients must HTML-escape names when rendering them.
- **Who may change a machine.** The owner lists, renames and revokes their
  machines (`machines.read_own` / `machines.manage_own`; renaming and revoking
  need the `write` scope, which a machine token has: see residual risk). An
  admin with `users.manage` (the `admin` scope) lists everyone's machines and
  may change a viewer's or member's machine; an admin's or superadmin's
  machine needs a superadmin. Another user's machine answers `404` to a
  non-admin. An admin's revoke is pinned to the owner's account revision; an
  admin's rename is not.
- **Revocation.** Revoking a machine revokes every token bound to it in the
  same transaction and records who revoked it; the next request with such a
  token is `401`. An admin's revoke is pinned to the owner's account revision
  (row share lock), so a role change in between is a `409 conflict`.
- **Reactivation.** The owner may re-enrol a machine they revoked themselves
  (audited with `reactivated`). A machine revoked by someone else (an admin)
  is refused with `409 machine_revoked`, audited as
  `machine.revoked_refused`; give that machine a new identity (remove its
  `machine.json`) to enrol it again. Every enrolment revokes the machine's
  earlier tokens, so a machine has one live credential.
- **Stale credentials.** `brain login` after `brain login --server` revokes the
  replaced machine token; `brain login --server` after `brain login` logs out
  the replaced login session. Both are best effort: a failure is printed as a
  warning with the command to finish it. `brain logout` with an unreachable
  server keeps the local credential for a retry and names the token and the
  `brain token revoke <id>` command to revoke it from elsewhere. Deleting a
  user deletes their machines and tokens.
- **Last seen.** `last_seen` and the engine version are written at most once a
  minute per machine (in-process throttle plus a bound in the SQL update);
  revoked machines are never touched.
- **Audit.** `machine.enrolled` (method `password` or `device`, scopes, and
  for the device flow the requester address), `machine.owned_refused`,
  `machine.revoked_refused`, `machine.renamed`, `machine.revoked` (with the
  number of tokens revoked), `auth.device.approved`, `auth.device.denied`,
  `auth.device.lookup`, `auth.device.unknown_code` (with the reason:
  unknown, expired, decided) and `auth.device.redeem_refused`. Events carry
  ids and addresses only: no password, token, device code or user code.
- **Not closed here.** Revoking another user's login sessions and tokens
  (`/v1/users/{id}/sessions/revoke`, `DELETE /v1/tokens/{id}`) still checks
  the owner's role and then acts without a lock on the owner row; only the
  machine revoke is pinned.

### Visibility (0.34)

Every knowledge record on the server (note, decision, attempt, handoff) has a
`visibility`: `private`, `project` or `org`. Project state has no private
form; it stays project-level.

| Visibility | Who can read it |
|---|---|
| `private` | its owner (`createdBy`), and admins with the `admin` token scope |
| `project` | whoever the project ACL lets read the project (the behaviour before 0.34) |
| `org` | every signed-in user, past the project ACL, within a token's project allow-list |

- **Enforcement points.** The store applies the rule to every stored read:
  get by id, project lists, search, the revision trail and the event-stream
  replay. In PostgreSQL the predicate is part of each query; the in-memory
  store applies the same `RecordReader.CanSee` rule. Live events never pass
  through the store, so the HTTP layer filters them (`visibleEvent`) with the
  same rule; an event without a visibility is treated as private to its owner
  (fails closed). A read without a reader in its context sees no private
  record (fails closed).
- **Not found, never forbidden.** Another user's private record answers `404`
  on every route, exactly like a missing id, including `PATCH`, `DELETE`,
  review and share. A list, search or event stream simply omits it.
- **Org records** are readable by record id (`GET /v1/notes/{id}` and the
  other kinds), in search without a `projectId`, in revisions and in events,
  even by users without access to the project. Routes addressed by project
  (`/v1/projects/{id}/...`) keep the project gate, so they never list a
  restricted project. A token limited to projects (`projectIds`) sees org
  records from those projects only. Two consequences are intended:
  - a non-member can read an org record by id (`200`) but cannot change it:
    `PATCH`, `DELETE` and review need project write access and answer `404`
    (the project gate), like any record of a project the caller cannot read;
  - an org record carries its `projectId`, so its search hits and its body
    reveal the id of the restricted project it lives in (not the project's
    other records or metadata). Do not mark a record `org` when the project
    id itself is confidential.
- **Writes.** A create may name `visibility`; without it the record gets the
  default (`project`). A client may ask for a narrower value, never a wider
  one than its role allows: members may write `private` or `project`, only an
  admin may write `org`, a viewer writes nothing (`403`). An unknown value is
  `400`.
- **`visibility_not_allowed` (0.34).** A visibility wider than the caller's
  role may give answers `403` with the code `visibility_not_allowed` (before
  0.34 the code was the generic `forbidden`); every other `403` (role, token
  scope, project access, not the owner) keeps `forbidden`. The status is
  unchanged, so a client that maps by status keeps working; the CLI's HTTP
  client maps 403 by status. The routes that check it: the record creates
  (`POST /v1/projects/{id}/notes`, `/decisions`, `/attempts`, `/handoffs`),
  `POST /v1/proposals/{id}/promotion`, `POST /v1/takeaways`,
  `POST /v1/records/{kind}/{id}/share`, `POST /v1/takeaways/{id}/share`,
  `POST /v1/sessions/{id}/share` and `POST /v1/import`. An update (`PATCH`) that names `visibility` is refused with `400`
  pointing to the share route, after the record was found and the caller
  authorised (a hidden record is still `404`).
- **Sharing.** `POST /v1/records/{kind}/{id}/share` with `{"visibility": ...}`
  (optional `revision` for compare-and-swap, `409` on a stale one). The owner
  may move its own record between `private` and `project` (needs write access
  to the project). An admin may set any value on any record it can read,
  including narrowing another user's record. A user who can read the record
  but may not share it gets `403`; only then is a request to make an ownerless
  record private refused (`400`).
- **Narrowing does not recall copies.** Narrowing a record (for example
  `project` to `private`) hides it from later reads and from later events,
  but former readers get no event about it: the visibility revision is
  delivered only to readers who can still see the record. Copies they
  already synced, exported or cached keep the content. Treat narrowing as
  "stop sharing from now on", not as deletion of what was shared.
- **Audit.** Every change is a security audit event `record.visibility.changed`
  with project, owner, old and new value and `widened`; never the record
  content. The authoritative trail is the store's own write: in the same
  transaction as the change, PostgreSQL records a revision stamped with the
  new visibility and owner and a `<kind>.visibility` audit row (the in-memory
  store records the same revision). The security event is written after that
  transaction and is best effort: if it fails, the change stands and the
  server logs `audit write failed` with the request id, action, entity kind
  and id. Reads of other users' private records by admins (get, list, search
  hits, revisions, event replay and live events, and the record returned by
  share and review) pass through one hook (`recordPrivateReads`): the audit
  of reads below.
- **Revision trail.** Creates, deletes and shares stamp the record's
  visibility and owner on their revision; updates and reviews do not. Each
  revision is judged by the newest stamp at or before it. A revision with no
  stamp at or before it is judged by the live record: that covers revisions
  written before 0.34 and also updates and reviews written after the upgrade
  for records created before it. So once such a record is made private,
  members lose its earlier history too (fails closed). A deleted private
  record's history stays hidden, and the revisions of a private period stay
  hidden after the record is shared or after its id is re-used by a later
  record (an idempotent re-create).
- **Update ordering.** An update locks the record row before it writes its
  revision, so a concurrent share either commits first or waits; the update
  event goes out with the visibility the update saw under that lock.
- **`"visibility": null`** on an update is refused with `400`, like any other
  value; on a create it means "use the default".
- Older clients send no `visibility` and keep today's behaviour.
- **Defaults.** The visibility of a record created without one is the setting
  `visibility.knowledge` (default `project`); of a work session,
  `visibility.sessions` (default `private`). Work sessions are shared with
  `POST /v1/sessions/{id}/share` under the same rules as records, except that
  a session is never `org`.

### Settings, client policy and the audit of reads (0.34)

- **Settings.** A closed table of typed keys (`docs/deploy.md`, section
  Server settings). `GET /v1/settings` needs `settings.read` (admin,
  superadmin); `PUT /v1/settings/{key}` needs `settings.manage`
  (superadmin only; an admin gets `403`). An unknown key or a value of the
  wrong type or range is `400`. Every change, a clear included, is a security
  audit event `settings.changed` with the old and new value, written in the
  same transaction as the change.
- **Client policy.** `GET /v1/policy` returns only `capture.level`,
  `capture.enforce`, `capture.transcript_upload` and `reflection.mode`, to
  any signed-in caller. With `capture.enforce` the server refuses events
  above `capture.level` (`400 capture_level_exceeded`); a transcript is
  accepted only with `capture.transcript_upload` and level `full`. An
  unreadable settings table fails closed: metadata, no transcripts. Clients
  cache the policy for 24 hours in the per-user config directory
  (`server-policy.json`, written atomically, mode 0600, no credential). Only
  a received policy with `capture.enforce` sets the client level; without
  one the local level applies. With no fresh policy (offline, `401`, an older
  server, first run) the client records the lower of its local level and
  metadata (a local `off` stays off) and never uploads transcripts.
- **Audit of reads.** Every read of another user's private record or session
  by an admin writes an `access_audit` row: one per entity for a detail read
  (`action: read`), one per subject user and kind with a `count` for a list,
  search, revision page or event stream (`list`, `stream`), and one per
  entity for the record a share or review returns (`write`). Reads of one's
  own data and of `project` or `org` data write nothing. A row holds ids,
  the route pattern, the count and the optional reason, never content.
  Rows are per request: duplicates are merged only inside one request or one
  event stream, never across requests. The sub-resources of a work session
  (`GET /v1/sessions/{id}/events`, `/records`, and `GET /v1/takeaways` with
  `session=` naming a work session) each read the session itself, so each
  writes its own `read` row for it, with that request's reason; opening
  another user's private session in the console (session, events, records,
  takeaways) therefore writes four `session` rows, plus `list` rows for the
  other user's private records the records request returns. That is the S4
  rule (one row per entity for a detail read) applied to each request.
- **Counts of another user (0.34).** `GET /v1/users/{id}/stats`
  (the console's user detail page) counts the user's records, takeaways,
  sessions of the last 7 days and active machines, private records
  included. The counts are metadata of private data, so S4 §9 covers them:
  for another user the route needs `records.read_others_private` besides
  `users.manage`, honours `access.require_reason` like a detail read and
  writes one `read` row (`entityKind: user_stats`, `entityId` the user)
  before it answers (`503 audit_unavailable` when it cannot). It checks
  the capability (`403`), then the user (`404`), then the reason and the
  audit row, and only then counts, so a refused read computes nothing. A
  member or viewer gets `403` and no counts; the caller's own counts write
  no row. A project-limited token counts only what lies in its projects,
  as on `GET /v1/stats/mine`, so its `machines` is `0`.
- **Fails closed.** The row is written before the data leaves the server. If
  the insert fails, or the settings cannot be read, or the hook panics (it
  is recovered), the admin read is refused with `503 audit_unavailable`. The
  event stream instead ends before the first unaudited private record, so the
  client reconnects from the last id it received and gets the record once the
  audit works; nothing is skipped. The user's own reads are never affected.
  An admin update of another user's private record is audited before the
  write (`503`, nothing changed). A share or review already committed when
  its echo cannot be audited also answers `503`; the change stands.
- **Switches.** `access.audit_admin_reads: false` (superadmin, audited)
  stops the rows. `access.require_reason: true` makes the `X-Access-Reason`
  header mandatory on admin detail reads of private data
  (`400 access_reason_required`); the reason is trimmed, stripped of control
  characters, capped at 200 characters and stored only in the row, never
  logged.
- **Reasons in any language (0.34).** Browsers send header values
  as Latin-1, so a reason in Cyrillic, Chinese or with emoji cannot travel in
  `X-Access-Reason`. `X-Access-Reason-Encoded` carries it percent-encoded as
  UTF-8 (JavaScript `encodeURIComponent`); when both headers are present the
  encoded one wins. The decoded text follows the same rules (trimmed, capped
  at 200 characters, stored only in the row). Invalid percent-encoding,
  invalid UTF-8, a control character, a format character other than the
  zero-width non-joiner and joiner (U+200C, U+200D, which Persian, Indic
  scripts and emoji sequences need; bidi overrides and isolates, U+FEFF and
  U+2060 to U+2064 are refused) or a line or paragraph separator (U+2028,
  U+2029) in the decoded text, or a value that decodes to
  empty or blank text answers `400 invalid_argument` on any route, even when
  `X-Access-Reason` is also present, so a reason is never dropped silently.
  In `X-Access-Reason` those characters are removed, as before. A `+` stays a plus sign.
  Neither header is logged or echoed: the request log records method, route,
  status, duration and user id only. `X-Access-Reason` keeps working
  unchanged for the CLI and older clients.
- **Own-rows filter (0.34).** The per-kind record lists, sessions,
  takeaways, proposals and `GET /v1/search` take `createdBy=me` (or the
  caller's own id); `user=me` on sessions and proposals and `userId=me` on
  `GET /v1/hooks/health` name the caller the same way.
  Those reads touch only the caller's rows and write no audit row. Naming
  another user needs the right to read other users' private data; without
  it the answer is `403 forbidden`, never a silently empty list.
  `GET /v1/stats/mine` counts only the caller's own rows and writes no audit
  row either.
- **Reading the audit.** `GET /v1/access-audit/mine` lists the rows where
  the caller is the subject, with the reader's login and display name
  (0.34; S4: a user sees who looked at their data); a deleted
  reader's rows keep the id only; `GET /v1/access-audit` (admin) filters by actor,
  subject, entity kind, since and until. Reading the audit is not audited.
  Rows are kept for `retention.audit_days`. Through the API that key is at
  least 30 days, so the settings capability cannot erase the audit trail
  quickly; a lower `BRAIN_AUDIT_RETENTION` (host access) is still honoured.
- **Policy fetch errors.** A `401` or `403` from `GET /v1/policy` does not
  start the 10-minute failure back-off (the server answered); a successful
  `brain login` also clears a recorded failure, so the next session start
  fetches the policy at once.

### Relations, takeaways and proposals on the server (0.34)

- **Relations** (`/v1/relations`) are listed and read only when the caller
  can see both records. A relation with an end the caller cannot see is left
  out without a trace: not in counts, not in errors, and a write naming a
  hidden record answers the same `404` as an unknown one. Replacing the
  relations of a record touches only those to targets the caller can see.
  Since 0.34 a caller without read access to the project may
  list the relations of an `org` record it can read: the listing must name
  that record as `source` or `target`, and only relations whose other end is
  an `org` record too are returned. The others are omitted in the query, not
  replaced by stubs, so no id, kind or reason of an unreadable record leaks;
  any other listing of an unreadable project stays `404`.
  Writing and judging need write access to the project. A verdict is the
  server's on both `/judge` and a list write: the time is the server's and
  the judge is the caller (a client may declare `agent`, never `human` for
  someone else); an unchanged row keeps its stored verdict.
- **Takeaways** (`/v1/takeaways`) carry a visibility like records, by default
  `visibility.takeaways` (`private`). The author shares between `private` and
  `project` (`records.share_own` and write access); an admin
  (`projects.manage`) sets any value; each change is a
  `record.visibility.changed` event. Votes are one per user per takeaway
  (`409 already_voted`); writes are compare-and-swap on `updatedAt`
  (`409 takeaway_stale`); status changes are logged with actor and reason.
  The text of a takeaway may be changed by its owner or an admin; a status
  change by the owner, a maintainer of its project or an admin; a vote by
  anyone who can see it. Another project writer may only reinforce it one
  step at a time (one new session, `seen` up by one, evidence only added),
  so nobody else can pin a takeaway to the top of the lessons by raising
  `seen` in one write. Such a reinforcement is also bound to the caller: the
  server records which user added each counted session (kept inside the
  stored takeaway, never returned by the API, to the owner or anyone else)
  and counts at most one reinforcement per user and takeaway; a further one
  under another session id is accepted for its evidence but leaves `seen`
  and `reinforced_by` unchanged. The owner and admins are not bound.
  Reinforcements written before 0.34 carry no user, so each of those users
  may count once more. One gap is accepted: when the owner or an admin
  removes a session from `reinforced_by`, that user's entry is dropped with
  it and the user can count once more. Times, the reviewer and the voter
  are stamped by the server from the caller, never taken from the body. An `Idempotency-Key` on
  create is bound to the caller and the request body; a reuse with another
  body is `409 idempotency_conflict`.
  `reflection.mode` refuses takeaways whose declared origin it excludes
  (`403 reflection_off`; `off` refuses agent and worker, `worker` refuses
  agent, `agent` refuses worker). The origin is declared by the client, so
  the mode is enforced against honest clients and advisory against one that
  lies about it; `reflection.worker` is stored only (the server runs no
  worker). The own-data rule widens what a caller sees, never a token's
  limits: a project-limited token sees and writes only takeaways of its
  projects, its owner's global ones included.
- **Proposals** (`/v1/proposals`) belong to the user who created them; every
  write lands in the caller's own zone. Only an admin may read another
  user's proposals (`?user=`), and that read is audited like a private
  record. A promotion names a record the caller can see. A client claims a
  proposal before it creates the record (`POST .../claim`, compare-and-set,
  two-minute lease); while another claim holds it every state change is
  `409 proposal_claimed`, and so is a state change naming a claim the caller
  no longer holds; the client then removes the record it created.
- **Deleting a record** removes the relations from and to it in the same
  transaction, so a later record with the same id never inherits them.
  **Deleting a project** removes its takeaways, proposals and relations in
  the same transaction: none of them outlives the project's access rows, and
  a project re-created under the same id inherits nothing.
- **Audit.** An admin read of another user's private takeaway, proposal or
  relation end writes `access_audit` rows (entity kinds `takeaway`,
  `proposal`, and the record kind of the hidden end), fails closed with
  `503 audit_unavailable` and honours `X-Access-Reason`.

### Graph, server logs and hook health (0.34)

- **Graph.** `GET /v1/graph` is built from the store reads of the caller
  (record visibility, the project ACL and the token's project limits apply
  before the node cap and before any count). An edge is returned only when
  both ends are nodes of the answer and `stats.dangling_edges` is never set,
  so a hidden record leaves no id, title, edge end or count. Org records of a
  project the caller cannot read are left out, as on project-addressed routes.
  Members see their own sessions only; session labels carry the harness and
  date, never machine, user, model or paths. `scope=org` and another user's
  `scope=user:<id>` need `records.read_others_private` (admin); they add user
  and machine nodes and write access-audit rows like other list reads: one
  `graph` row naming the subject for `user:<id>`, plus one row per subject
  user and kind with a count (the entity id only when the count is 1) for
  the other users' private records, sessions and takeaways in the answer.
  With `access.require_reason` on, both scopes need `X-Access-Reason`
  (`400 access_reason_required`); the reason is stored in the rows. The audit
  fails closed.
- **Server logs.** `GET /v1/logs` and `GET /v1/logs/stream` need `audit.read`
  (admin or superadmin with an unscoped or admin-scoped token); tokens
  without the admin scope, including the default machine token, are
  refused. Records are redacted before they are kept
  (see Redaction). Reading them is not access-audited: they are server
  operations data, not a user's private records. The stream accepts the
  single-use event ticket.
- **Hook health.** `GET /v1/hooks/health` (`machines.read_own`) shows machine
  names, harness names, report times and session counts, never session
  content. A member gets its own machines whatever `userId` says; an admin
  (`users.manage`) reads all machines; reading other users' machines writes
  one access-audit row per subject user (kind `hook_health`, with a count)
  that fails closed, and needs `X-Access-Reason` when `access.require_reason`
  is on. Sessions outside a project-limited token's projects are not counted,
  and the answer says so (`limitedToProjects`).

### LvEF export and import on the server (0.34)

- **Export** (`POST /v1/export`) reads through the store's visibility filter,
  walks only projects the caller can read (the project ACL and the token's
  project allow-list; org records of an unreadable project stay out) and is
  refused to machine-bound tokens. `scope=me` keeps the caller's own records;
  `scope=org` and `scope=user:<id>` need `exchange.export` (superadmin). Every
  other user's private record in the export is written to the audit of reads
  (action `list`, one row per subject and kind) before the first byte; the
  export fails closed with `503 audit_unavailable`, and needs
  `X-Access-Reason` when `access.require_reason` is on. Private records that
  appear only while the stream runs (made private after that first pass) are
  audited before they are written, with the same reason rule; a refusal cuts
  the stream. The archive is streamed page by page, bounded in records,
  decompressed bytes (the import limits) and time. It is complete only when
  it verifies (`manifest.json` written last, every file's size and SHA-256,
  record counts); a cut stream has no zip central directory, the
  `X-Brain-Export-Status` trailer (when a proxy passes it) is not `complete`,
  and `brain export` keeps nothing it cannot verify. Every export that
  completes, is cut or is refused leaves a security audit row
  (`exchange.export`: caller, scope, record count, outcome), a `404` for a
  `project` the caller cannot read included (outcome `not_found`; it reads
  no records, so it writes no access-audit row). A server error before the
  stream starts (the project list or the up-front pass failing) answers
  `500` and writes no row. One race is accepted: when, between the up-front pass and the
  stream, one record of a user turns private while another of the same user
  and kind turns public, the newly private record is not audited again,
  because a row for that user and kind already exists; the row's count still
  matches the records exported.
- **Import** (`POST /v1/import`) needs `exchange.import` (superadmin) and the
  write scope; machine-bound tokens are refused. The upload is bounded
  (64 MiB compressed, 256 MiB decompressed, 16 entries, 4 MiB per line) and
  validated before any write: entry names (no absolute paths, `..` or
  backslashes), manifest format and version, per-file size and SHA-256. Each
  line goes through the create rules: project write access, a visibility no
  wider than the caller may give (default `private`, because LvEF carries no
  visibility), session attribution, redaction, and owner and update time
  stamped by the server. Existing records are never overwritten, project
  state included (a state written while the import runs is a conflict).
- **What an import can do** (superadmin only, every run recorded as
  `exchange.import` in the security audit with its counts):
  `createProjects=true` creates the archive's missing projects as open
  projects, so their names, paths and repository URLs become visible to
  members; `visibility=org` publishes records that were private where they
  were exported; created dates are taken from the archive, so records can be
  backdated; record ids are the archive's ids, so an archive can claim ids
  before the records they came from reach this server. Review an archive with
  `--dry-run` before importing it.

### Dataset jobs on the server (0.34)

- **Who.** `datasets.enabled` (default off) gates creating a job, minting a
  download link and downloading (`403 datasets_disabled`; a download answers
  `404`). Listing and reading jobs, cancel, delete and the consent routes keep
  working while it is off, so owners can clean up and withdraw consent.
  Machine-bound tokens are refused on every route under `/v1/datasets`
  (`403 machine_token_forbidden`), and there is no MCP tool. `scope=me` needs
  `datasets.own` (member and above) and reads only the caller's own records;
  `scope=org` needs `datasets.run` (superadmin). Creating a job and minting a
  download link need the write scope (a job spends server CPU and disk, a
  link is a new credential), as do cancel, delete and the consent change;
  listing, reading a job and reading the consent need read. Listing every
  job (`GET /v1/datasets?all=true`) shows other users' job metadata and is
  audited as `dataset.list_all`.
- **What a job reads.** The projects the caller could read when the job was
  created (project ACL and the token's project allow-list), narrowed again to
  what the account can read when the job runs; the runner reads through the
  same store visibility filter as the account. A job of an account that was
  deleted or lost the role fails (`requester_gone`, `forbidden`).
- **Consent.** User consent is `none` (default), `own` or `org`
  (`PUT /v1/datasets/consent`, audited as `dataset.consent`). On a server
  `own` has no effect of its own: a `scope=me` job never needs consent. An
  org job takes the requester's records and those of users with consent
  `org`; consent gates every record of another user, shared ones as well as
  private ones, so users with `none` or `own` are left out entirely, unless a
  superadmin set `datasets.require_user_consent` to false. Records without a
  known owner are left out. The project registry key `dataset: allow` is a local and git
  mode setting; on a server project access and user consent decide.
- **Scrub and audit of reads.** Server jobs use the strict scrub by default
  and always for `scope=org`; other users' names and logins are known to the
  scrubber. Every other user's private record a job reads is written to the
  audit of reads (action `list`, route `dataset job <id>`, one row per
  subject and kind) before the first output file exists; when the sink is
  down the job fails with `audit_unavailable` and leaves no file, and an org
  job needs `X-Access-Reason` when `access.require_reason` is on.
- **Download.** The files are fetched through a single-use link
  (`POST /v1/datasets/{id}/download-link`, owner only, and only when the
  credential can read every project of the job): 15 minutes, bound to the
  job and to the credential that minted it. A download link is a bearer
  secret: whoever holds an unused link can download the archive once within
  15 minutes without signing in. It is bound to the account only when an
  `Authorization` header is sent, which must then be the same account. A new
  link revokes the job's older unused links (one live link per job), and an
  account holds at most 5 live links (the process keeps at most 1024). The
  download re-checks everything: a second use, another job, an
  `Authorization` header of another account, a revoked credential, a job past
  retention, `datasets.enabled` off, or an owner that was deleted or can no
  longer read every project of the job all answer `404` and use up the link.
  `HEAD` answers `405` and leaves the link alone; a `Range` header is ignored
  (always the full archive). Links live in memory and die with a restart. The
  link value (`dsl_...`, `?link=`) is redacted from server logs; keep it out
  of reverse proxy logs too (see [deploy](deploy.md)). The archive is
  streamed as `application/zip` with `Cache-Control: no-store`.
- **Audit.** `dataset.create`, `dataset.cancel`, `dataset.download`,
  `dataset.delete` and `dataset.list_all` are security audit events (recipe,
  scope, counts). Job files live under `$BRAIN_DATA_DIR/datasets/` until the
  job expires (`datasets.retention_days`, default 7), is deleted, or its
  account is deleted (the rows go with the account; the hourly sweep removes
  files that have no row).

### Web console sign-in (0.34)

The console served at `/` (S5 §4.1) is same-origin with the API and signs in
through the same routes as the CLI, in cookie mode:

- **What the cookie is.** `POST /v1/auth/login` with `"client": "web"`, the
  OIDC start with `client=web` and its callback set the rotating refresh
  token as `__Host-brain_rt`: `HttpOnly`, `Secure`, `SameSite=Strict`,
  `Path=/`, no `Domain`, lifetime of the refresh token (`BRAIN_REFRESH_TTL`).
  The refresh token is not in the response body, and the OIDC callback
  redirects to a validated console path (`return_to`: one leading `/`, no
  scheme, no backslash, no percent-encoded dot, slash or backslash, equal
  to its cleaned form so no `.`, `..` or empty segment and no trailing
  slash, and none of the paths reserved for the API and probes or
  `/assets/`) without any token in the URL. The web flag is
  stored with the flow's `state`, so the callback's query cannot switch it.
  A web sign-in replaces any live cookie and revokes that cookie's family,
  so the replaced session does not stay usable. The password login reads
  the cookie on its own request. The OIDC flow reads it at the start (a
  same-site navigation from the console) and keeps only its hash with the
  flow state on the server, never the token and nothing in the state cookie
  or URL; the callback, a cross-site navigation from the provider that
  carries no `SameSite=Strict` cookie, revokes that family after a
  successful exchange. A cross-site page that sends the browser to the
  start carries no cookie, so it cannot revoke anything. Only the configured
  cookie name counts (`__Host-brain_rt`, or `brain_rt` on a test stand); a
  cookie under the other name is ignored and left alone.
- **What reads it.** Only `POST /v1/auth/refresh` (when the body carries no
  `refreshToken`) and `POST /v1/auth/logout` (when there is no bearer token,
  or to end the console session alongside it). Every other route
  authenticates by the `Authorization` header only; a request carrying only
  the cookie gets `401`.
- **The two required headers.** A cookie request must carry
  `X-Brain-Console: 1` and an `Origin` equal to the server's own origin
  (`BRAIN_PUBLIC_URL`, otherwise the request's scheme and `Host`, forwarded
  headers only from `BRAIN_TRUSTED_PROXIES`). Otherwise it answers `403
  console_check_failed` and the cookie is neither consumed nor cleared.
  Login with `"client": "web"` needs the same headers, so a cross-site form
  cannot plant a session cookie (login CSRF).
- **Why no other CSRF handling is needed.** The guarantee is the custom
  header plus the `Origin` check: a cross-site page cannot set
  `X-Brain-Console` without a CORS preflight, which the server never grants
  (it enables no CORS at all), and it cannot forge the browser's `Origin`.
  `SameSite=Strict` is defence in depth only: it does not stop a sibling
  subdomain, which is the same site. The two routes the cookie reaches only
  rotate or end the session, and a refreshed access token is returned in a
  body the attacker's page cannot read. No other route accepts the cookie,
  so nothing else can be triggered by it.
- **One refresh at a time per browser.** The server is strict: a rotated
  refresh token used a second time is a replay, and the whole family is
  revoked. Two tabs, or two parallel retries, that refresh with the same
  cookie at once therefore sign the browser out: at most one request gets a
  new cookie, the others get `401 invalid_refresh` with the cookie cleared,
  and the family, including any new cookie, is revoked. There is no grace
  window. This is a contract on browser clients: a browser client must
  serialise refresh across tabs, for example with the Web Locks API; the
  console does.
- **Body tokens win.** A CLI client sending `refreshToken` in the body is
  served exactly as before; a cookie on the same request is ignored, never
  merged. Rotation, reuse detection (a replayed cookie revokes its family)
  and the per-address and per-account login limits are the same code path
  in both modes.
- **What the browser never stores.** No refresh token in script-readable
  storage, `localStorage` or `sessionStorage`; the access token lives in
  memory only and a reload gets a new one through the cookie. API tokens are
  shown once at creation and never stored by the console.
- **Content Security Policy.** Console responses (pages and assets) carry
  `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src
  'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none';
  base-uri 'none'`, `X-Content-Type-Options: nosniff` and
  `Referrer-Policy: no-referrer`. No inline scripts or styles, no remote
  images, no framing.
- **Logs.** The request log labels console requests `console`, never with
  the path or query; `Cookie` and `Set-Cookie` values, including
  `__Host-brain_rt` and `brain_rt`, are redacted from every log record.
- **Test stands.** `BRAIN_CONSOLE_INSECURE_COOKIES=1` drops `Secure` and the
  `__Host-` prefix (`brain_rt`) for plain HTTP on loopback and logs a warning
  at start. It needs `BRAIN_PUBLIC_URL` set to an `http` URL on `localhost`,
  `127.0.0.0/8` or `[::1]`; startup is refused when it is empty, `https`
  (secure cookies work there) or any other host. `BRAIN_ADDR` is not
  consulted, since a container listens on `0.0.0.0` by design.

### Server-side proposal promotion (0.34)

- `POST /v1/proposals/{id}/promotion` takes only the choices `brain promote`
  leaves to the user (`projectId`, `as`, `status`, `visibility`, `force`,
  `allowDuplicate`, `claim`). The record's text, its source and its
  provenance come from the proposal the server stores; a body with `title`,
  `body`, `provenance` or any other field is refused with 400. The route
  takes no provenance from the client: quarantine follows the stored
  proposal's rule, so a `memory` proposal is promoted with
  `origin: import, reviewed: false` and stays quarantined like a local
  import. The older four-call flow (claim, record create, mark) still
  accepts provenance on the record create, as every record create does.
- The proposal is addressed in the caller's own zone; another user's
  proposal is 404 for everyone, admins included. A viewer and a token
  without the write scope get 403. The record write, the promoted mark and
  the audit row (`proposal.promote`) commit in one transaction under the
  proposal's lock, so a failure leaves the proposal pending and concurrent
  calls create one record.
- The server cannot check what lives on the client: a removed connection
  or item, a `local-only` source (`--yes`), protected projects and size caps
  from the local configuration, and memories imported through the local
  identity index. `brain promote` checks those before it calls the route; a
  console has none of them to check. The exact-duplicate check covers only
  the records the caller can see.

### Disabled accounts (0.34)

S4 §4 says only that the last superadmin cannot be disabled and that the
upgrade promotes the oldest enabled admin; the rest is this release's rule.

- `POST /v1/users/{id}/disable` and `/enable` follow the rule of a role
  change of that account: an admin disables members and viewers, only a
  superadmin disables an admin or a superadmin. Nobody disables or enables
  their own account (`403 cannot_disable_self`). The last enabled
  admin-or-higher and the last enabled superadmin cannot be disabled
  (`409 last_admin`, `409 last_superadmin`), and a disabled account no longer
  counts as remaining for a demotion or delete either. The store checks the
  role and these guards with the account locked, in the transaction of the
  change. At start-up only an enabled superadmin counts as existing, so a
  database edited by hand to leave the only superadmin disabled still gets
  the oldest enabled admin promoted.
- Disabling sets `users.disabled_at` and, in the same transaction, ends
  every login family of the user (refresh tokens revoked, access tokens of
  those sessions refused at once) and writes `user.disable`. From then on
  every credential of the account refuses as an invalid one would, so a
  caller without an account learns nothing: password sign-in answers
  `401 invalid_credentials` after the same password work as an unknown
  login; OIDC sign-in answers `401 oidc_rejected` like a provider refusal
  (audited as `auth.oidc.refused`, reason `account_disabled`). An identity
  whose login only matches an unlinked local account gets the answer an
  enabled account would get (`400` linked to another identity, `403`
  unverified email or admin account), so it cannot tell the state; the
  audit row still records `account_disabled`, and only an identity that
  proved the account's email gets `401 oidc_rejected`. Refresh,
  access, API and machine tokens and event-stream tickets answer `401`, and
  a dataset download link answers `404` like an unknown link. A device code the user approved earlier is refused at
  redeem (`access_denied`, audited `account_disabled`). An open event
  stream or log stream re-checks its credential on every heartbeat
  (`BRAIN_SSE_HEARTBEAT`, 15 s by default) as a new request would be checked: the account exists and is
  enabled, the API token or login session is not revoked or expired, and
  the role it holds now still passes the route's check. It ends at the
  first heartbeat that fails, or when the check cannot be made (a storage
  error), so a disable, a demotion below the route's role, a revoked token
  or a logged-out session ends the stream within one heartbeat; an event
  stream of the user ends at once when the change of the account reaches
  it, which is not guaranteed because a full subscriber buffer drops
  events. A queued dataset job of the user fails `forbidden` when it
  starts; a job already running finishes, but its download is refused
  (`404`, like an unknown link) and no new link can be minted. An admin
  cannot mint a token for a disabled account (`409 user_disabled`).
- The account keeps its records, sessions, machines, API tokens,
  memberships and audit trail. Enabling (`user.enable`) restores sign-in and
  the API and machine tokens that were not revoked; the ended login
  sessions stay ended, and enabling ends any session too, so a sign-in that
  raced the disable cannot survive it.
- A disabled user is still listed in project members and may be added to a
  project: membership is data and grants nothing until the account is
  enabled. `GET /v1/users?state=disabled` lists disabled accounts;
  `disabledAt` is omitted on an enabled one.

### Download links, audit CSV, plan binding and setting versions (0.34)

- **Export and audit CSV links.** `POST /v1/export/link` (the query and
  access-reason headers of `POST /v1/export`) and `POST /v1/audit/csv-link`
  (the filters of `GET /v1/audit`) mint the same kind of single-use link as
  dataset downloads, from one link store: 15 minutes, in memory (a restart
  drops them), bound to the account and the credential that minted it, at
  most 5 live links per account across datasets, exports and the audit CSV
  (1024 per process); a new link of a kind revokes the account's older
  unused link of that kind. Minting runs every check of the direct route
  that can refuse (no machine-bound token, valid parameters, the scope's
  capability, a readable project, and for an export that holds other users'
  private records the archive limits and the access-reason rule, by a walk
  that only counts) and refuses as it does, as a JSON answer; the mint
  writes no access-audit row. The counting walk runs only for an export
  that reaches beyond the caller's own data: a link to the caller's own
  export is minted without it, so its download can still answer `413` when
  the archive is over a limit. Each such mint costs a full counting walk
  of the export, bounded by the export timeout (30 minutes). The link stores the minting request's query
  and access-reason headers, never a token.
  `GET /v1/export/download?link=` and `GET /v1/audit/csv?link=` take no
  bearer: they re-read the account and the minting credential, take the
  role the account holds now (narrowed by the minting API token), require
  the route's capability (`exchange.export_own`, `audit.read`) and the
  token's scope, and then replay the request through the direct handler,
  so every check of the direct route runs again at download time: the
  export's scope capability, project access, limits, the reason rule, the
  audit of reads and the `exchange.export` row. A link that cannot be used
  (unknown, used, expired, of another kind, an `Authorization` header of
  another account or of a machine, a credential revoked or expired since,
  an account disabled or deleted since, or a role demoted below the
  capability) answers `404` and is used up; `HEAD` answers `405` and leaves
  it alone. Link values (`xpl_...`, `acl_...`, `?link=`) are redacted from
  server logs like `dsl_` ones; keep them out of reverse proxy logs
  ([deploy](deploy.md)). The direct `POST /v1/export` stays.
- **Audit CSV.** The file is the console's audit export, byte for byte for
  the same events: UTF-8 byte-order mark, CRLF, every cell quoted, and a
  cell that a spreadsheet would read as a formula (a tab or carriage return
  first, or `=`, `+`, `-`, `@` or their full-width forms after leading white
  space, no-break or zero-width spaces) is prefixed with an apostrophe (CSV
  injection). At most 5000 events, newest first; when more match, the last
  row says `# truncated: ...` and the header `X-Brain-Truncated: true` is
  set, so a cut is never silent. Each download writes one
  `audit.csv_exported` audit row (row count, truncated, the text filters)
  before the first byte, and fails closed: when that row cannot be written
  the answer is `503 audit_unavailable` and no file is served. An export
  link's download fails closed the same way for the reads it audits
  (`access_audit` rows of other users' private records); its closing
  `exchange.export` row stays best-effort, as on the direct route.
- **Import plan binding.** A dry run of `POST /v1/import` returns
  `planHash`: SHA-256 over the archive bytes, the options (visibility,
  createProjects) and every project and line decision. `POST
  /v1/import?planHash=` plans the archive again before it writes anything
  and answers `409 plan_changed` (with the current hash in
  `error.details.planHash`, audited as `exchange.import` with outcome
  `plan_changed`) when the archive, the options or any decision differ;
  nothing is written then. The stores have no transaction spanning an
  import, so a concurrent write can still change the plan between that
  check and the writes. The import then writes what it decides at that
  moment and answers `200` with `planChanged: true` and the `planHash` it
  applied (audited with `planChanged`): `plan_changed` is never answered
  after a write. Without `planHash` the import behaves as before.
- **Setting write guard.** Every setting has a `version` (the number of
  changes, clears included; 0 when never changed). `PUT
  /v1/settings/{key}` with `expectedVersion` writes only when the key is
  still at that version, under the key's lock in the write's transaction;
  otherwise `409 conflict` with the current setting in
  `error.details.setting`, and nothing changes. Without it a write applies
  as before. The capability check comes first (`settings.manage`, a
  superadmin role and token scope, which include `settings.read`), so a
  `409` never returns a setting to a caller who may not read it, and a
  caller without `settings.manage` learns nothing about versions.
- **Retention status.** The error text of a failed retention run, shown by
  `GET /v1/admin/status`, is redacted like the server log before it is
  stored. A run that panics, or a process that dies during one, records
  nothing: the previous run's row stays and its `finishedAt` shows its age.
  A run skipped because another replica held the retention lock also
  records nothing (that replica records its own run).

## Update integrity

- Release checks and downloads use HTTPS only.
- The manifest version must match the git tag, and its channel must match the
  GitHub prerelease flag.
- `release.json` must carry a valid detached Ed25519 signature
  (`release.json.sig`) from a key embedded in the binary; unsigned or
  untrusted releases are skipped. Every artifact is verified by the SHA-256
  from the signed manifest before apply; missing manifest, signature, or
  checksum fails closed. The Unix installer verifies the same signature when
  OpenSSL 3 is available; the Windows installer checks SHA-256 only.
- Manifest, response, and download sizes are capped; downloads are capped at
  256 MiB.
- Apply stages the binary and keeps `brain(.exe).previous`; a failed replacement
  leaves the current binary untouched.
- The updater never mutates the brain data repository.
- The signing seed exists only in the `BRAIN_RELEASE_SIGNING_KEY` Actions
  secret (and an offline backup); it is exposed to the signing step alone.
  Installers verify `checksums.txt` only, so a first install is
  checksum-verified, while every subsequent self-update is signature-verified.

## Supply chain and releases

- Dependencies are pinned in `go.mod`; new dependencies need justification.
- CI jobs: `gofmt`, `go vet`, `go test`, builds, a Node syntax check, Compose
  config validation, `race` (push only), and Postgres integration tests (run
  against a service container).
- Release artifacts are built on GitHub-hosted free-tier runners and published
  as GitHub Releases with `checksums.txt`, `release.json`, and
  `release.json.sig`. Existing releases are never overwritten.
- Run a secret scan before committing to the private data repository. The
  importer does not redact credentials because it cannot guess which text is
  knowledge and which is a secret; review every match.

## Reporting

Report a vulnerability privately to the maintainer instead of opening a public
issue with exploit details. Do not include secrets or personal data in reports.

## Server record provenance review

Server mode exposes `POST /v1/projects/{project}/records/{kind}/{id}/review`
(and the project-less `POST /v1/records/{kind}/{id}/review`) to update a
record's `origin`, `reviewed` and `trust` without rewriting its body. The caller
needs write access to the record's project, and a project named in the path must
match the record or the answer is `404`. The body carries the `revision` the
caller read plus optional `trust` and `origin`; `reviewed: false` is refused, a
stale revision is `409`, and a record without a revision is `409` instead of
last-write-wins. The write bumps the server revision and records an audit event.
Quarantined records stay out of server search and the default project listings
until reviewed, and remain reachable by id.

## Server create provenance

The four create endpoints (`POST /v1/projects/{project}/notes`, `/decisions`,
`/attempts` and `/handoffs`) accept an optional `provenance` object with `origin`,
`reviewed`, `trust`, `session`, `harness`, `lastSession` and `lastHarness`.
Project write access is the only gate: a client that may create a record also
chooses its provenance, matching the local model where the writing process sets
its own origin, trust and attribution. A write-capable client can therefore set
`reviewed: true` (and any origin or trust) on a record it creates; quarantine is
not a defence against a client already allowed to write the project. Values are
validated (`origin` and `trust` enums; bounded session and harness; no control
characters or surrounding whitespace), and an invalid object is refused with
`400` instead of being stored or replaced by the default. An absent object (or an
explicit `null` or `{}`) keeps the historical default, human/reviewed/verified,
so an old client is unaffected. Update endpoints keep the stored provenance and
ignore a new one in the body. The HTTP store client sends a record's provenance
whenever it differs from the normalized human default, so connector, import and
session-less agent writes keep their origin, review state and trust, while a
plain human write keeps the previous request body.

The same four endpoints accept an optional `Idempotency-Key` header (1 to 128
characters of `A-Z a-z 0-9 . _ : -`; anything else, or a repeated header, is
`400 invalid_idempotency_key`). The record id is derived from the actor, the
project, the record kind and the key, so a key can only ever reach a record the
same actor created in the same project: another actor or project with the same
key gets a different id. The first create answers `201`; a repeat writes
nothing (no revision, audit or journal entry) and answers `200` with the stored
record and `Idempotent-Replay: true`. Project access is checked before the
lookup, so a caller without write access gets `403` or `404` and never the
stored record. Known limits, kept on purpose: the body of a repeat is not
compared with the stored record (the client always resends the same bytes);
there are no tombstones, so a record deleted on the server is created again by a
later request with its key; and the loser of two simultaneous first requests
may leave a gap in the revision numbers.

HTTP API record responses embed the stored `domain.Provenance`, so an
unreviewed record omits `reviewed: false` under `omitempty`; the local API
`provenance` view always exposes `reviewed` and `quarantined`. This is a
response-shape limitation, not a route change.

## Client outbox at rest (server mode)

In server mode the session hooks queue a record create that could not reach the
server (no answer, timeout, `5xx`, `401`, `408`, `429`) in the per-user config
directory: `<config-dir>/outbox/<id>.json`, one file per write, directory `0700`
and files `0600` (POSIX modes; on Windows the profile ACL applies). New files are
written through a temp file and a rename; the attempt count is rewritten in
place, so an entry removed meanwhile is never recreated. A file holds the request
method and API path, the JSON body, the idempotency key, the record kind, the
attempt count, the last error class (such as `unreachable`, `auth` or
`http_503`) and a SHA-256 prefix of the server URL; it never holds a token, a
cookie, the server host or a response. The body is the record after the same
redaction as an online write, so secret patterns are already replaced when the
file is written. `outbox/projects.json` keeps the checkout path to project id
hints used to resolve a project while the server is down.

A replay sends only a `POST` to `/v1/projects/<project>/<notes|decisions|attempts|handoffs>`
whose collection matches the entry's kind; a project segment of `..` or with an
encoded `/` or `\` is refused. Any other entry, for example a hand-edited file,
is never sent: it moves to `outbox/rejected/` as `not_allowed` and is logged.
Only regular files of at most 4 MiB are read; symlinks, directories and larger
files are reported and skipped. A write the server refused with another `4xx` is
not queued; an entry refused during replay moves to `outbox/rejected/` (at most
50 files, oldest removed first). Entries of another server URL are never sent to
this one, but they count toward the 500-entry and 20 MiB limits and can be
dropped by them. Deleting the `outbox` directory discards the queued writes and
the project hints, and nothing else.
