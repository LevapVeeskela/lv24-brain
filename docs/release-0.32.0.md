# Release 0.32.0 - Sessions, reflection and unified memory

Status: release 0.32.0, 2026-12-07. The previous published release is
[0.29.0](release-0.29.0.md).

## Summary

Engine 0.32.0 is one release for four planned steps. Besides the unify work
it contains the work planned as 0.29.1 (index repair and deploy fixes), 0.30
(sessions and session hooks) and 0.31 (reflection and takeaways). The numbers
0.29.1, 0.30 and 0.31 were never published; coming from 0.29.0 you get all of
it at once.

- **Fixes.** A search with a pending index repair no longer rebuilds the whole
  index, and two searches no longer repair at once. The stock Compose file
  passes the OIDC role mapping and token lifetime variables.
- **Sessions and session hooks.** A hooked agent session is a record with
  counters, a machine label and an outcome. The hooks cover more events
  (prompt, tool, compaction, stop, sub-agent stop), keep a machine-local event
  log and write a `[checkpoint]` handoff before a compaction. In server mode a
  hook write that cannot reach the server waits in an outbox.
- **Reflection and takeaways.** An agent turns a finished session into
  evidenced lessons (**takeaways**); a person reviews them; accepted ones are
  shown to later sessions in a `## Lessons` block. An opt-in background worker
  can reflect through a configured model endpoint.
- **Unify.** Memories that other tools keep (vector stores, agent memory
  layers, JSON dumps) come into the raw zone and become curated records
  through the ordinary digest and review path, with duplicate checks and
  quarantine. Records can carry several external origins (the **identity
  map**). An opt-in **embedding sidecar** stores one vector per record and an
  opt-in hybrid search reads it. `brain unify report` and `brain unify verify`
  show and check an import, and `brain graph export` writes the knowledge
  graph.

The local index moves from schema **11** (0.29.0) to **14** and rebuilds
itself once. Data schema stays **1**, Postgres stays at schema **11** and the
MCP profile grows from 19 to **21** tools. Capture of session metadata is on
by default; reflection asks only through the new hooks; embeddings, hybrid
search, the reflection worker and every memory connection are opt-in.

## What changed

### Fixes

- **Index repair.** With `index/dirty` set, every search used to run a full
  reindex of all documents and a compaction, and nothing serialised it. A
  repair now writes only the documents whose fingerprint changed, compacts only
  after 2,000 changed documents and runs in one process at a time
  (`index/repair.lock`). A search that finds a repair running answers from the
  existing index with a notice (`brain search` on stderr, an optional notice in
  the MCP `brain_search` result); `brain sync` and `brain index` wait up to two
  minutes. `brain open` prints `repair pending` when only a repair is pending.
  Measured on a copy of a large data directory (20,585 files, 248 MB index): a
  search with the marker set took 32.4 s before and about 10 s after (29 s on
  the first run, which seeds the fingerprints); what remains is reading the
  source files.
- **Index freshness.** `brain sync` moves the freshness stamp across its own
  commits and re-indexes after a rejected push that rebased, so `brain open`
  and `brain doctor` stop reporting a complete index as stale. See
  [search.md](search.md#index-repair).
- **Compose.** `deploy/docker-compose.yml` passes `BRAIN_OIDC_GROUPS_CLAIM`,
  `BRAIN_OIDC_SCOPES`, `BRAIN_OIDC_DEFAULT_ROLE`, `BRAIN_OIDC_GROUP_ROLES`,
  `BRAIN_OIDC_ALLOW_SIGNUP`, `BRAIN_ACCESS_TTL` and `BRAIN_REFRESH_TTL`, so
  group-to-role mapping is reachable from the documented deployment. They are
  listed in `deploy/.env.example` and [deploy.md](deploy.md).
- **Docs.** The server has no exchange route; `brain export` and
  `brain import` run in server mode through the API for notes, decisions,
  attempts and handoffs only. [status.md](status.md), the product design and
  the deep architecture now say so.

### Sessions

- A hooked work session is a record: one file per session at
  `projects/<project>/sessions/ses-YYYY-MM-DD-<harness>-<key>.md`, written by
  the machine that ran it. It holds the harness, a machine label, start and end
  times, status (`open`, `closed`, `abandoned`), counters, the git range, the
  records the session wrote and, from reflection, an outcome and a one-line
  note. An open session without activity for 24 hours becomes `abandoned`.
- Every machine gets a stable machine id, created on first use in a per-user
  `machine.json`.
- The new `capture` block of `brain.yaml` decides what is recorded:
  `level` `off`, `metadata` (default: counters, sizes, hashes, tool names),
  `prompts` (adds prompt text), `excerpt` and `full` (add the tool's command
  line or file path and the start of a failing output); `retention_days`
  (default 30), `machine_name` (`name`, default, or `id`) and `tools` (the
  tools whose detail is kept). See
  [hooks.md](hooks.md#what-is-stored-at-each-capture-level).
- A machine-local event log per session, `index/sessions/<session-id>.jsonl`,
  git-ignored, capped at 2,000 events and 2 MiB; every string is redacted
  before it is written. Session start removes logs past retention, and
  `brain session prune` does it by hand.
- `brain session list|show|prune`, `brain session show <id> --events`, MCP
  `brain_session` (`list`, `get`, `current`; metadata and counters only, never
  event text) and the local API routes `GET /v1/sessions`,
  `GET /v1/sessions/{id}` and `GET /v1/sessions/{id}/events`.
- `brain export --include-sessions` adds session records to an LvEF bundle
  (opt-in); event logs and transcripts are never exported
  ([exchange.md](exchange.md)).
- `BRAIN_HOOK_OFF=1` in the agent's environment switches session capture off;
  the session-start context and the session-end handoff still run.
- Sessions are local and git mode only.

### Session hooks

- `brain session event --hook claude|codex|opencode [--event <name>]` is the
  entry point of every hook event other than start and end. It always exits 0
  in hook mode. `prompt`, `tool` and `subagent_stop` take a fast path that
  opens no store, index or git (measured on Windows: p50 31-32 ms, p95
  44-50 ms per spawn, nearly all of it process start).
- `brain agents sync --hooks` installs Claude Code `SessionStart`,
  `SessionEnd`, `UserPromptSubmit`, `PostToolUse`, `PostToolUseFailure`,
  `PreCompact`, `Stop` and `SubagentStop`; Codex `SessionStart`, `Stop`,
  `SessionEnd`, `UserPromptSubmit`, `PostToolUse`, `PreCompact` and
  `SubagentStop`; the OpenCode plugin sends start, end, prompt (V2 only), tool
  and compaction. Fast-path events get a 3 s timeout, the others 10 s.
- A compaction writes one `[checkpoint]` handoff, without a model.
- `--hooks-events <list>` installs a subset, which later syncs keep;
  `--hooks-events default` returns to the capture-level default. A sync only
  adds, updates or removes brain's own entries and keeps foreign hooks and the
  one-time `<file>.pre-brain-hooks` backup.
- `brain hooks status --agents` and `brain doctor` report installs that
  predate the new events (`agent-hooks-outdated`), lost events, stale commands
  and unreadable files.
- `brain update --rollback` first reduces the installed hooks to
  `session start` and `session end`, because a 0.29.0 binary answers
  `session event` with exit 2, which Claude Code reads as "block".
- **Server mode outbox.** A session-end write that fails with a network error,
  a timeout, 5xx, 401, 408 or 429 is queued in `<config-dir>/outbox` (redacted,
  no token; at most 500 entries or 20 MiB) and the hook exits 0. The queue is
  replayed at session start and by `brain sync --outbox`. The server accepts an
  optional `Idempotency-Key` on the creates of notes, decisions, attempts and
  handoffs, so a replay never writes twice; no Postgres migration.
- See [hooks.md](hooks.md) for the per-harness tables, sources and the
  measured cost.

### Reflection and takeaways

- New record kind `takeaway`: "when *trigger*, do (or avoid)
  *recommendation*", with polarity, category, scope, confidence and at least
  one piece of evidence (a record, a session or a commit). One file per
  takeaway at `projects/<project>/takeaways/<id>.md` or
  `global/takeaways/<id>.md`, merged across machines by the new git merge
  driver `lv24-takeaways`. Takeaways are excluded from default search, context
  and export.
- **Reflect.** `brain_reflect` (MCP, actions `prepare`, `submit`, `feedback`,
  `list`) and `brain reflect prepare|submit|feedback`: the agent gets a
  reflection pack of its session, submits up to `reflection.max_per_session`
  drafts and the session outcome. Each item is `created`, `reinforced` (a
  repeat or close paraphrase), `refused` with a stable code, or created with a
  contradiction against another takeaway.
- **Review.** A person reviews: `brain takeaway list|show|accept|reject|retire`
  and `brain takeaway promote <id> --global`, plus the local API
  `GET /v1/takeaways`, `POST /v1/takeaways/{id}/status` and
  `POST /v1/takeaways/{id}/feedback`. No agent surface changes a status;
  `brain_judge` refuses takeaway ids. `brain review` lists proposed,
  unhelpful, contradicting and unreadable takeaways.
- **Use.** Accepted takeaways of the project and global ones appear in a
  `## Lessons` block at session start (at most `reflection.inject`, its own
  2,500-rune budget) and in a `lessons` layer of `brain context`. Agents vote
  on a lesson with `feedback`, once per session.
- **Ask at stop.** With the Claude Code and Codex `Stop` hooks installed, a
  session with at least `reflection.min_tool_calls` tool calls and no outcome
  is asked once to reflect. Any failure lets the stop pass. OpenCode has no
  such hook; the reflection lines of `templates/AGENTS.md` are its trigger.
- **Background worker (opt-in).** In `reflection.mode: worker` or `both`, with
  a `provider` block (`openai-compatible` or `anthropic`), `brain agent`
  reflects on finished sessions of this machine every 15 minutes, and
  `brain reflect worker` runs one pass by hand. Only sessions recorded at
  `excerpt` or `full`, ended between 10 minutes and 14 days ago, are sent,
  redacted, under a daily call budget. A remote endpoint needs
  `allow_remote: true` and https; the key lives in the secret store
  (`reflection/provider/api_key`), never in `brain.yaml`.
- The `reflection` block of `brain.yaml`: `mode` (`off`, `agent` default,
  `worker`, `both`), `min_tool_calls` 10, `max_per_session` 5, `inject` 5,
  `auto_accept_seen` 0 (never), `provider.*`.
- Reflection is local and git mode only; server mode answers `unsupported`.
  See [reflection.md](reflection.md).

### Memory importers

- Eight read-only sources emit items of the new kind `memory`:
  `memory-jsonl` (JSON Lines files), `chroma` (a Chroma persistence directory),
  `sqlite-vec` (a mapped SQLite table), `claude-memory` (agent memory
  directories), `engram` (an Engram database or export, as a repeatable
  source), `qdrant` (REST API 1.x), `pgvector` (a mapped PostgreSQL table) and
  `mem0` (mem0's payload over Qdrant, pgvector or Chroma).
- Item ids are `<provider>:<collection>:<foreign id>`. Each source keeps
  per-connection checkpoints and reads only changes where the store has a
  change marker; otherwise a run is a full pass and unchanged items store
  nothing new. Deletes are reported only by `memory-jsonl` and `engram`.
- Unknown layouts are refused with an error naming the supported one. Local
  SQLite stores in use (side files present) are refused; network stores only
  read, keep secrets in the secret store and are local-only by default.
- See [import-memory.md](import-memory.md) for every source's settings,
  mapping and limits.

### From raw items to records

- `brain digest --source <connection>` has a memory rule: under 40 runes is
  `too_short`; a choice with a reason is a `decision` candidate; everything
  else is a `note`.
- Duplicate checks before proposing, first match wins: exact text;
  **already imported** (a record of the project carries the item's external
  id in the identity map, including the legacy `engram:<sync id>` form of
  `brain migrate --from engram`); simhash near duplicate; and, with
  embeddings enabled, a **cosine of at least 0.92** between the item's stored
  vector and a record's vector (`vector_near_duplicates`). The vector signal
  uses only vectors that exist; no item text is sent to an embedder.
- A promoted memory is `origin: import`, `trust: stated`, `reviewed: false`:
  quarantined until `brain record review`.

### Bulk promotion and review

- `brain promote --source <connection> --yes` promotes the pending proposals
  of one memory connection through the same steps as `brain promote <id>`;
  other connections are refused. Stale, snoozed, near-duplicate (unless
  `--include-near-duplicates`), low-confidence (`--min-confidence`),
  other-kind (`--kind`), other-rule and exact-duplicate proposals are skipped
  and counted, decided on the proposal as read under its lock; other failures
  are counted and the run goes on. `--limit`, `--dry-run` (writes nothing and
  predicts the write-time refusals), `--json`; Ctrl-C prints the summary,
  exits 130 and a rerun continues. Records stay quarantined.
- Rollback and redo: a promoted proposal whose record was trashed (the
  rollback of an import) used to be stuck as `already promoted`.
  `brain promote <proposal-id> --reopen` and
  `brain promote --source <connection> --reopen --trashed-since <time> --yes`
  put such proposals back to pending (a live record is refused or counted as
  `skipped_live`); promoting them again creates new record ids. The bulk run
  lists every proposal with its old record id (`record_ids` in `--json`),
  skips records a merge absorbed or a consolidation manifest on this
  machine archived (`skipped_consolidated`; a manifest that cannot be read
  stops the run), and `--trashed-since` limits it to records the
  journal shows trashed since the rollback (`skipped_not_trashed_since`);
  without it, records trashed on purpose come back too, so preview with
  `--dry-run` first. `brain promote <id>` on a stuck proposal now says the
  record is gone and names `brain record restore` and `--reopen`
  (`record_missing` in `--json`). `brain record restore` and
  `brain record merge --rollback` refuse a record whose proposal already has
  a new live record (localapi restore: `409`).
- `brain record review --source <connection> --yes` marks reviewed the
  unreviewed records whose primary origin is that connection, after a sampled
  check (`--dry-run` and `--limit` as above). Records of other origins are
  never touched.
- Both are CLI-only: there is no MCP tool and no local API route for them.
- Time per record grows with the number of records in the project: 2,000
  proposals took 5 min 50 s on the test machine.

### Identity map

- `source.external_ids` lists further origins of a record
  (`{system, id, first_seen}`); the primary origin stays in
  `source.connection_id` + `source.external_id`. The local index projects
  every origin (schema 14), `brain record show` prints them and
  `brain record merge` unions them into the survivor (at most 32). See
  [schema-compat.md](schema-compat.md#identity-map).

### Embedding sidecar

- Opt-in `embeddings` block. `brain index --vectors` (and a `brain agent`
  loop) embeds records of the configured kinds (default: notes, decisions,
  attempts, handoffs and takeaways) into `index/vectors.db`, a separate int8
  SQLite file, through one OpenAI-compatible `/embeddings` endpoint, loopback
  by default.
- Quarantined records are never sent. A promoted memory takes the vector its
  source already holds when the spaces are equal (or differ only by
  normalisation), stored as `foreign:<connection>`; otherwise it is embedded
  locally after review.
- With `enabled: false` nothing is sent and no file is created. See
  [embeddings.md](embeddings.md).
- A text the server rejects as too long (a 4xx refusal, or HTTP 500 as
  llama.cpp's server answers above the model's window) is sent again at half
  the length, at most three times and never below 250 runes. From the second
  such text of a run on, the rest of the run is sent at the shortest accepted
  length. The summary counts these records under `shortened`; their vectors
  stay current until the record changes or `index/vectors.db` is deleted.

### Graph export

- `brain graph export --format json|graphml|dot|mermaid`, `GET /v1/graph` and
  `brain_graph(action=knowledge)` emit the knowledge graph of curated memory
  (projects, records, ideas, sessions, takeaways and tags). See
  [graph-export.md](graph-export.md).

### Unify report

- `brain unify report [--source <connection>] [--project <id>] [--json]`,
  read-only, per memory connection: raw items (live, tombstoned) and the last
  run; a digest dry run (duplicates, near duplicates and those by vector, too
  short, would propose); stored proposals by status; with embeddings enabled,
  the vectors of the connection's records (reused, re-embedded, not embedded)
  and the source's space against the active one. See
  [import-memory.md](import-memory.md#the-unify-report).

### Verify an import

- `brain unify verify --source <connection> [--sample N] [--seed N]
  [--fingerprint | --expect-fingerprint <hex>] [--expect-stage
  proposed|promoted] [--json]`, read-only. Five checks: the digest dry run
  accounts for every item; the store's own count minus the raw zone equals the
  source and host skips exactly (every memory source can count; Qdrant cannot
  report skips, pgvector's skip count is a lower bound); the newest run changed
  nothing; a seeded sample of promoted records holds the text promote derives
  from its memory; the store's file fingerprint is unchanged (file stores
  only). Exit 0, 1 on a failed check, 2 on a usage error. Sources gain two
  optional methods, `CountMemories` and `Fingerprint`, and the conformance kit
  tests both. See [import-memory.md](import-memory.md#verifying-an-import).
- An incomplete migration no longer passes every gate. `brain digest --source
  <connection> --all` without `--limit` scans every stored item (it stopped at
  500 before, and a rerun scanned the same 500 again); an explicit `--limit`
  still caps it, and a truncated `--write` run says on stderr how to reach the
  rest. `digest_reconciles` reports `not_proposed` and `pending`, and the
  opt-in `--expect-stage proposed|promoted` adds a `stage` check that fails
  while memories lack a proposal or proposals are still pending.

### Relations between imported memories

- `brain unify relations --source <connection> [--project <id>] [--dry-run]
  [--allow-protected] --yes [--json]` copies the relations Engram keeps
  between memories (`memory_relations` in the store, `relations` in an
  `engram export` of version 0.2.0) onto the records already promoted from
  them. A judged `related` becomes `relates_to`; `compatible`, `scoped`,
  `not_conflict` and `conflicts_with` keep their names; all arrive accepted
  with `verdict_by` `human` or `agent` from Engram's `marked_by_kind`.
  `supersedes` and unjudged relations arrive pending (`brain migrate --from
  engram` keeps writing a judged `supersedes` as accepted). Orphaned,
  superseded, unjudged (`pending` verb) and unknown verbs are counted, not
  written. A relation judged in the brain is never overwritten; an accepted
  import replaces only an unjudged `relates_to` candidate (`replaced_pending`).
  Idempotent: a second run writes 0. A protected project needs
  `--allow-protected`. Exit 0, 1 when a write failed, 2 on a usage error, 130
  on Ctrl-C. Sources gain an optional `RelationSource` method, implemented by
  `engram` with the reader and alias table `brain migrate` uses; the
  conformance kit tests it. Imported relations use only values every engine
  since 0.18.0 reads and carry no import marker
  ([schema-compat.md](schema-compat.md#imported-relations)). CLI only. See
  [import-memory.md](import-memory.md#relations-between-memories).

### Migration runbook

- [migrate-rag.md](migrate-rag.md) walks one store through the stages of the
  migration (inventory, snapshot, rehearsal on a copy without a git remote,
  parity set, import, parallel run, cutover, archive) with the commands above
  in order, the gate of each stage, how to go back, and a checklist per store.

### Evaluate a real corpus

- `brain eval --corpus <data-dir> --tasks <file> [--project <id>] [--limit N]
  [--hybrid [--config brain.yaml]] [--json] [--baseline | --write-baseline]`
  runs a JSON question set (the format of `eval/realqueries.json`, plus
  optional `id`, `expected_ids`, `forbidden_ids`, `category` and
  `reference_hit`) against the curated records of an existing data directory
  (every curated Markdown kind of the live index; connector dumps and raw
  items are not indexed).
  Same metrics, lexical and hybrid columns and gate as the fixture run. The
  directory is never written: records are read through a read-only view, and
  the index and sidecar live in a temporary directory removed on exit. With
  `reference_hit` labels the report adds a parity verdict against the old tool
  (pass when brain recall@5 is at least the old tool's minus 0.02), the check
  of migration stage M3. A label naming a record the corpus does not hold
  exits 1. See [eval.md](eval.md#a-question-set-against-a-real-corpus).

### Hybrid search

Hybrid search is optional and off by default. `search.hybrid: on` in `brain.yaml`, or
`brain search --hybrid` for one call, adds the nearest vectors of the sidecar to the lexical
candidates; `brain context`, the session hooks and the similar-record hints after a write stay
lexical. A record found only by its vector passes the same filters as a lexical hit, needs a
cosine of at least `search.min_similarity` (default 0.50) and is shown as `related` at most.
Any failure of the vector side returns the lexical result with a notice. The query text is sent
to the configured embedder only in hybrid mode. See [search.md](search.md#hybrid-search).

Gate, measured on 2026-12-07 on the repository fixtures (52 records, 63 tasks) with a local
`all-minilm` model (384 dimensions) through `brain eval --hybrid --config`:

| | lexical | hybrid |
| --- | --- | --- |
| recall@5 | 0.968 | 0.968 |
| MRR | 0.948 | 0.948 |
| superseded leak | 0/13 | 0/13 |
| search p95 (query vector apart) | 4.7 ms | 8.5 ms |
| search p95 at 10,000 records, synthetic | 14.7 ms | 56.2 ms |

Verdict: pass, with one check not exercised (no fixture task expects an empty answer). On
these fixtures hybrid returns the same first five records as lexical search: the measurement
shows that it does no harm, not yet that it helps.

The real-query set (30 questions) was measured on a copy of a real data directory of 5,165
records with the same model: recall@5 0.967 and MRR 0.933 for both lexical and hybrid search,
search p95 48.8 ms and 78.4 ms. Hybrid found nothing more and was slower. That is why the
default stays `off`. See [eval.md](eval.md#hybrid-column-and-gate) for the limits of that
measurement.

## Compatibility and upgrade notes

For a machine coming from 0.29.0:

- **Local index schema 14.** 0.29.0 left schema 11. The first open finds the
  other version, drops the derived tables and reindexes once from Markdown;
  nothing to do (`brain index` does the same work up front). An older binary
  run against the same data directory on the same machine rebuilds it back to
  its own schema.
- **Data schema stays 1, Postgres stays 11.** No server migration; the
  `Idempotency-Key` header is optional and stores nothing new.
- **Session records are written by default.** `capture.level` defaults to
  `metadata`, so after the upgrade the session-start hook that 0.29.0
  installed already opens a session record in
  `projects/<project>/sessions/`, which `brain sync` commits like other data.
  The record carries a machine label: the machine name by default
  (`capture.machine_name: id` stores the opaque machine id instead). Set
  `capture.level: off` to keep the 0.29.0 behaviour (start context and end
  handoff only).
- **New directories and kinds that 0.29.0 does not know.** 0.29.0 and older
  have no `session` or `takeaway` kind and do not read
  `projects/*/sessions/`, `projects/*/takeaways/` or `global/takeaways/`; they
  carry the files through git untouched. Takeaway sessions, evidence and
  votes are merged by the `lv24-takeaways` driver. `brain sync`,
  `brain doctor --fix` and `brain init` add its `.gitattributes` lines and
  register it; a clone without the driver registered gets a normal git
  conflict instead.
- **Older engines drop `source.external_ids` on rewrite.** 0.29.0 and older
  do not know the key and drop it whenever they rewrite the record or note
  marker (pin, validity, relations, `brain record merge`, a topic upsert); the
  primary origin survives. A record whose source has only listed origins
  (merged into a record without a source) is a validation problem for them.
  Upgrade every machine that shares the data repository before any importer
  writes origin lists ([schema-compat.md](schema-compat.md#identity-map)).
- **LvEF bundles with sessions.** 0.29.0 and older stop at the first session
  line of an import with `unknown kind session`; export with
  `--include-sessions` only for 0.32.0 or newer ([exchange.md](exchange.md)).
  Bundles without that flag are unchanged.
- **Imported relations** use only values every engine since 0.18.0 reads.
- **Hooks.** The hooks 0.29.0 installed (start and end) keep working; the new
  events need `brain agents sync --hooks`. `brain hooks status --agents` and
  `brain doctor` report the old install as `agent-hooks-outdated` until then.
  Codex keeps new hooks disabled until they are approved in `/hooks`. A
  `--hooks-events` subset chosen once is kept by later syncs.
- **Downgrade.** A 0.29.0 binary answers the new `session event` hooks with
  exit 2, which Claude Code treats as "block". `brain update --rollback`
  reduces the hooks to start and end first; before any other downgrade run
  `brain agents sync --hooks --hooks-events start,end` with the 0.32.0 binary
  ([hooks.md](hooks.md#downgrade-and-rollback)).
- **MCP.** 21 tools (14 with `--read-only`): `brain_session` and
  `brain_reflect` are new, `brain_graph` gains `action=knowledge` and
  `brain_judge` refuses takeaway ids. Restart MCP hosts to read the new list.
- **Local API.** Additive: `GET /v1/graph`, `GET /v1/sessions`,
  `GET /v1/sessions/{id}`, `GET /v1/sessions/{id}/events`,
  `GET /v1/takeaways`, `POST /v1/takeaways/{id}/status` and
  `POST /v1/takeaways/{id}/feedback`; record restore answers `409` when the
  proposal already has a new live record.
- **New `brain.yaml` blocks, all optional:**

  | Key | Default |
  | --- | --- |
  | `capture.level` | `metadata` |
  | `capture.retention_days` | `30` |
  | `capture.machine_name` | `name` |
  | `capture.tools` | every tool |
  | `reflection.mode` | `agent` |
  | `reflection.min_tool_calls` / `max_per_session` / `inject` | `10` / `5` / `5` |
  | `reflection.auto_accept_seen` | `0` (never) |
  | `reflection.provider.*` | none; needed only for `worker` or `both` |
  | `embeddings.enabled` | `false` |
  | `embeddings.batch` | `32` |
  | `embeddings.kinds` | note, decision, attempt, handoff, takeaway |
  | `search.hybrid` | `off` |
  | `search.min_similarity` | `0.50` |

- **Server mode** stores no `source` at all (neither the primary origin nor
  the list), has no session store, no takeaways, no embedding sidecar and no
  `brain index --vectors`, and refuses `brain unify report` and
  `brain digest --source`: the raw zone lives in a local or git data
  directory.
- Everything else is additive: new kinds, sources, commands, routes and
  optional config blocks.

## Limitations

- **Hooks were not run live.** The new hook events are covered by tests, not
  by a run in a live Claude Code, Codex or OpenCode session. Some
  OpenCode payload fields are not described in its documentation. Codex
  documents a 3 s maximum for `SessionEnd`; brain writes 10 s and it is not
  verified whether Codex clamps or rejects it.
- **Server-mode Codex `Stop` writes nothing**: its checkpoint needs a data
  directory.
- Capture levels `prompts` and `full` do not yet write the prompt store or a
  transcript copy that the design names.
- **The reflection worker was not run against a real provider**; it is
  covered by tests only, and so is the stop-hook ask in a real harness. OpenCode sessions are asked to reflect only through the
  `AGENTS.md` lines, which an existing installation copies by hand.
- Sessions, takeaways, reflection and memos are local and git mode only.
- `qdrant`, `pgvector` and `mem0` were tested against local fakes, not live
  servers; the Chroma and mem0 layouts were checked against their source code,
  not against stores written by released builds. `brain unify verify`
  counters and the relation import were not run against a live Qdrant,
  PostgreSQL or a real Engram store.
- Chroma (and mem0 over Chroma), `claude-memory` and `engram` give no vectors;
  their records are embedded locally after review.
- The unify report has no per-run read statistics (skipped lines, bad ids).
- The vector dedup signal scans the project's vectors per item; it is bounded
  to 2,000 lookups and 20 seconds per digest run, then switches off.
- `brain index --vectors` sends up to 2,000 runes for a record; a text the
  server rejects (a 4xx refusal or HTTP 500) is retried at half the length down
  to 250 runes, up to four requests for that record in a run. A record that
  does not fit in 250 runes gets no vector: with a 4xx refusal it is recorded
  as failed and the run goes on; with HTTP 500 the run stops, no back-off is
  stored, and every later run stops at it again until the record is shortened
  or the model is changed.
- Hybrid search is shown not to harm on the fixtures and the real-query set,
  not shown to help; it stays off by default.
- Bulk reopen recognises a consolidation archive only through a manifest on
  the same machine (`backups/` is not synced), so `--trashed-since` is the
  guard; a reopen costs about 22 ms per proposal. Bulk promotion slows down as
  the project grows.
- A no-op index repair still reads every source file (about 10 s on a large
  data directory), and a hand edit without a commit is not seen by the
  freshness report.

## Validation

Local verification on the release tree, 2026-12-07, on Windows and in a Linux
container (Go 1.27):

| Check | Result |
|---|---|
| `gofmt -l .` | clean |
| `go vet ./...` | clean (Windows and Linux) |
| `go test ./...` | pass, 78 of 78 packages (Windows); pass (Linux) |
| `go test -race -count=1 ./...` (Linux) | pass |
| Postgres integration tests (Postgres in a container) | pass, 3 packages, none skipped |
| Hybrid search gate (`brain eval --hybrid --config`, fixtures) | pass, one check not exercised; real-query set: no gain, so `search.hybrid` stays `off` by default (see [Hybrid search](#hybrid-search)) |

## Upgrade

```sh
brain update --yes                # on every machine that writes to the data repository
brain doctor                      # index schema 14, merge drivers, agent hooks
brain agents sync --hooks         # install the session event hooks
brain hooks status --agents
brain mcp --list-tools --json     # 21 tools, 14 with --read-only
```

Upgrade every machine that shares the data repository before importing memory
or writing origin lists. Approve the new hooks in Codex `/hooks` and restart
every MCP host. To keep the 0.29.0 footprint, set `capture.level: off`
before the first session after the upgrade, or install only
`--hooks-events start,end`. For reflection in OpenCode (and as a second
trigger elsewhere), copy the three reflection lines of `templates/AGENTS.md`
into the shared `global/AGENTS.md` and run `brain agents sync`
([hooks.md](hooks.md#the-reflection-lines-in-agentsmd)). After adding a memory
connection, run `brain unify report`. Server mode needs no migration and no new
environment variable; replace the image.
