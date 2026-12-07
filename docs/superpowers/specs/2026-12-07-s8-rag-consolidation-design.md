# S8 — Consolidation: moving every project's RAG and agent memory into one brain — design

- Date: 2026-12-07
- Status: **approved by the owner 2026-12-07** with the recommended answer to every question of
  §11; WP1 and WP2 started the same day with two implementers. Written on the owner's request of
  2026-12-07 ("add the migration of all our RAG from the projects into one lv24-brain database,
  with tests and a staged export").
- Scope: an operational migration (stores that exist today) plus the engine additions it needs.
  Builds on S3 (engine 0.32): eight memory sources, the identity map, the embedding sidecar,
  `brain unify report`.
- Program: `2026-12-06-program-overview-and-audit.md`, phase P8.
- The inventory of real stores is private. It is kept in the private data repository and in the
  workspace, never in this repository (`AGENTS.md`, invariant 3).

## 1. Intent

S3 gave the engine the means to read other memory stores. Nothing has been moved yet: the stores
are still where they were, the agents still read them through their own MCP servers, and the
shared agent instructions still name those tools first. S8 is the plan that empties those stores
into the brain one by one, proves each move with numbers, and only then switches the old tool off.

## 2. What "one database" means here

This has to be said before the plan, because it decides what "export into our vector database"
can mean.

- The source of truth of a brain is the set of Markdown records in the private data repository.
  Git carries it to every machine.
- The vector store (`index/vectors.db`) is a derived sidecar: one vector per record, built on each
  machine from the records, rebuildable, never synced, never the source of truth (S3 §6).
- So a migration moves **text and identity** into records. Vectors are reused when the source
  store holds them in the same space and are computed again otherwise. No vector is "exported"
  as data of its own.
- Server mode has no vectors yet (S3 §8, migration number 0021 reserved).

Consequence: the brain is a curated memory with one vector per record. It is not a chunk store
and not a vector database that a product can serve end users from. §3 sorts the stores by that.

## 3. Store classes and what happens to each

| Class | What it holds | Examples | Path into the brain | Engine state |
|---|---|---|---|---|
| A. Agent memory | Facts, decisions, observations that agents or people wrote | Engram, mem0, agent memory directories, memory JSON Lines, note-style memory tools | Memory source → raw items → digest → proposals → promote → review | 8 sources in 0.32; gaps in §6 |
| B. Document corpus | Chunks of documents with vectors, built for retrieval | A Chroma, Qdrant, pgvector, FAISS or LanceDB collection filled by an indexing script | Not chunk by chunk. Read the **source documents** again through a content connector (`folders`, `web`, `confluence`, …) into the raw zone, searched with `brain search --dumps` | Lexical only today; chunk vectors are WP6, behind a gate |
| C. Code index | Symbols and call graph derived from code | A code graph database, a graph report directory | Nothing to migrate. Replace with `brain code` where the language is covered (Go, TypeScript, JavaScript, Python); keep the old tool elsewhere | `graph.engine: native`, off by default |
| D. Product RAG | A vector store that a shipped product reads at run time to answer its users | An assistant widget's index | **Stays.** It is production data of that product, not agent memory | Out of scope |

Why class B is not imported chunk by chunk: a chunk is a fragment without an author, a decision or
a date. Tens of thousands of such notes would bury the curated records, and every one would need
review. The documents they were cut from are the real source and the connectors already read them.

### 3.1 Inventory result, 2026-12-07 (one workstation, summary without paths or counts)

A read-only pass over the workspace and the user-level stores of one workstation. Row counts were
taken on copies of the databases; the counts are kept in a private file outside this repository.

| Class | Found | Numbers |
|---|---|---|
| A | One Engram database, used by most repositories through one MCP server | Several thousand observations with relations between them, stored prompts and sessions |
| A | One note-style memory database | Empty: 0 entities, 0 observations |
| A | Agent memory directories | 0 memory files |
| B | None. No Chroma, Qdrant, pgvector, sqlite-vec, LanceDB or FAISS store with data in a live project; the hits were reference material, vendored libraries and test fixtures | — |
| C | Code graph databases and graph report directories in several repositories | Several gigabytes together; all of it can be generated again |
| D | Two products with their own full-text retrieval in PostgreSQL, no vectors | Stay |

Not checked: the other machines (macOS, the corporate workstation), stores on servers, the backend
of one product's semantic search, and how many Engram observations an earlier
`brain migrate --from engram` already brought in (the rehearsal's `brain unify report` shows that).

What follows for this workstation:

- The migration is **one store**: Engram. Everything else is "switch off" (the empty store),
  "replace or keep" (class C) or "stays" (class D).
- WP4 and WP6 have no trigger today. They stay in the plan as conditional packages.
- There is no vector to reuse: Engram holds none, so the sidecar embeds the promoted records.

## 4. Stages for one store

Every store goes through the same stages. A stage has an exit check; a failed check stops the
store, not the program.

| Stage | Action | Exit check |
|---|---|---|
| M0 Inventory | Find the store, its size, its owner tool, who reads it. Assign a class and a decision: migrate, replace, stay | The owner approved the row |
| M1 Snapshot | File stores: copy the store while its tool is closed; record size and SHA-256. Network stores: a read-only account | Copy opens; hash recorded |
| M2 Rehearsal | On a **copy of the data directory with the git remote removed**: add the connection, run it, preview the digest, read `brain unify report` | The counts reconcile (§5, T4.1); no layout error |
| M3 Parity set | 20 to 50 real questions for this store with the answers the old tool gives. Run them against the old tool and against the rehearsal copy | Recall@5 of the brain is not lower than the old tool by more than 0.02, or the owner signs the difference off |
| M4 Import | The same commands on the real data directory. Proposals are written; promotion follows the policy of Q-S8-3 | Counts equal to the rehearsal; second run reads 0 new |
| M5 Parallel run | Both tools stay on for an agreed number of days. Agents ask the brain first; every miss is written down | No miss that the old tool would have answered, or each one explained |
| M6 Cutover | Remove the old MCP server from every harness configuration (backup first), change the shared agent instructions, run `brain agents sync` | No configuration and no instruction file names the removed tool; a new session starts clean in each harness |
| M7 Archive | Keep the snapshot as a read-only archive | Deletion only on the owner's word, never by an agent on its own |

Rollback: before M4 nothing real changed. After M4, promoted records carry `origin: import` and
the connection id, so they can be listed and retired. After M6, the configuration backup restores
the old server; the old store was never written to.

Order of stores: class A first, smallest first; then class C replacements; class B last, because
it may need WP6.

## 5. Tests

| Id | Level | What it proves | Exists |
|---|---|---|---|
| T1 | Engine, per source | Conformance kit: read, incremental run, unknown layout refused, no write next to the store | Yes (S3) |
| T2 | Engine, per new work package | Unit and command tests of WP1–WP6 | With each package |
| T3 | Engine, end to end | Migration rehearsal on a synthetic store of every type: import → digest → bulk promote → second run 0 new → verify passes → sidecar deleted and rebuilt → search still answers | New (WP1, WP2) |
| T4 | Per real store, on the rehearsal copy | 1. `read = duplicates + too short + skipped + proposed`. 2. Source count equals `read` plus what the source reports as skipped. 3. A second run reads 0 new. 4. 20 random promoted records equal their source text byte for byte after the documented normalisation. 5. The store's hash is unchanged after the run | New (WP1 automates 1, 2, 3 and 5; 4 is `--sample`) |
| T5 | Per real store | Parity set of M3, lexical and hybrid columns | New (WP5) |
| T6 | After cutover | `brain doctor` clean; a search smoke per project; no reference to the removed tool | Runbook (WP7) |

T4 and T5 numbers are recorded per store in the private inventory, with the date and the engine
version. A store without recorded numbers is not migrated.

## 6. Gaps in the engine that the migration needs

Found by reading 0.32, not by running a migration.

- **No bulk promotion.** `brain promote` takes one proposal id. A store of a thousand memories
  means a thousand commands.
- **No source-side count.** `brain unify report` says what was read. It does not ask the store how
  many memories it holds, so "everything was read" is not checked by the engine.
- **`brain eval` runs on fixtures only.** It cannot measure a real corpus with a real question
  set. The hybrid gate of S3 has the same hole: hybrid is shown not to harm on the fixtures and
  is not shown to help.
- **The `engram` source reads observations only.** Relations between memories, stored prompts and
  sessions are not read.
- **No source for note-style memory tools** that keep Markdown notes with observations and
  relations. The `folders` connector reads the files as documents, not as memories. The one such
  store found is empty, so nothing is lost today.
- **No chunk vectors.** Raw items and dumps are never embedded (class B).
- **No server vectors.** A brain server cannot answer a hybrid query.

## 7. Work packages

Sizes: S up to a day, M a few days, L a week or more. File zones are given when the package is
briefed; `cmd/brain/main.go` and `internal/connectorbuild/legacy.go` are shared hot spots with one
owner per wave.

| WP | Content | Depends on | Size |
|---|---|---|---|
| WP1 | `brain unify verify --source <connection> [--sample N] [--json]`: asks the source for its count through a new optional source method, checks the equations of T4, compares a sample of promoted records with the source text, exits 1 on a mismatch. Read-only | S3 | M |
| WP2 | Bulk promotion: `brain promote --source <connection> [--kind] [--min-confidence] [--limit] [--dry-run] --yes`. Near duplicates and stale proposals are skipped and counted unless asked for. Every promoted record stays `reviewed: false`. One summary, one commit | S3 | M |
| WP3 | Engram relations: read the relations between memories and write them as brain relations when the identity map resolves both ends to promoted records; the rest is counted as unresolved in the report. The table layout is checked against the Engram version in use first. Stored prompts and sessions follow Q-S8-8 | WP2 | M |
| WP4 | Conditional. Sources for store types a later inventory finds and 0.32 cannot read (a note-style memory tool, LanceDB, others). One package per type, each with the conformance kit. A type whose index holds no text is not a source: its documents are read again (class B). No trigger on 2026-12-07 | A store with data | M each |
| WP5 | `brain eval --corpus <data-dir> --tasks <file>`: a question set against a real index, lexical and hybrid columns, the same gate as S3. The data directory is opened read-only | S3 WP6 | M |
| WP6 | Conditional; no class B store exists on 2026-12-07. Chunk vectors for raw documents. Design first (separate decision record): a second sidecar table keyed by item and chunk, a search scope that never mixes chunks into curated results. Built **only** if T5 shows that lexical search over the re-read documents loses to the old corpus RAG | WP5 result | L |
| WP7 | Runbook `docs/migrate-rag.md`: the stages of §4 as commands, the T4 and T5 record template, cutover steps per harness, rollback. Docs site in en, ru, zh | WP1, WP2 | S |
| WP8 | Server vectors (S3 §8, migration 0021): only if the owner wants a shared hybrid search on a brain server | P4 | L |

Two tracks: engine (WP1, WP2, WP5 first, then WP3; WP4, WP6 and WP8 only on their triggers) and operations (M0–M7 per store,
started as soon as 0.32 is released and installed; M4 waits for WP1 and WP2).

### 7.1 WP1 notes

Implemented as `brain unify verify --source <connection> [--project <id>] [--sample N] [--seed N]
[--fingerprint | --expect-fingerprint <hex>] [--json]`. User documentation:
`docs/import-memory.md#verifying-an-import`.

Decisions:

- Three optional ports, found by type assertion: `ports.SourceCounter` (`CountMemories`),
  `ports.SourceFingerprinter` (`Fingerprint`) and `ports.SourceLookup` (builds the source of a stored
  connection; set on `bootstrap.Runtime.Sources`, passed to the use case in its options). A source
  that cannot answer wraps `domain.ErrUnsupported`.
- `SourceCount` carries `Live`, `Deleted`, `Skipped`, `SkipsCounted` and `Rescans`. T4.2 is checked
  as store live − raw live = source skipped (when counted) + host skips, nothing else: equal totals
  with non-zero skips fail, because a skip can hide a raw item no store row backs.
- Host skips (orchestrator decision, review of 2026-12-07): for an incremental source the sum of
  `Stats.Skipped` over every recorded run of the connection; for a source with `Rescans` (Qdrant;
  sqlite-vec and pgvector without an updated column; Engram without `updated_at`) the newest run
  only. The run store is read up to 500 runs of the provider; a list that reaches the cap marks the
  history incomplete, and an under-explained difference then says so instead of claiming a loss.
  Local run records are never pruned by the engine (`connectors/runs/*.md`); a checkpoint reset is
  not visible in the run history (no engine command deletes checkpoints; only a removed file does).
  Run record ids derive from the start time, so two runs with the same start time share one record.
- A store part that Read skips whole returns `*ports.UnreadPartError` (matches
  `ports.ErrUnreadPart`), which fails check B with the part's base name; it is never
  `not_applicable`. Audit of wholesale drops: memory-jsonl files over `MaxFileBytes` and symlinked
  or non-regular `.jsonl`/`.ndjson` entries in a configured directory (UnreadPartError);
  claude-memory symlinked or non-regular `.md` entries (counted as live and skipped, one memory per
  file); claude-memory directories over 1,000 files, Engram exports over 256 MiB and Chroma stores
  over 1,000 collections make Read fail, and CountMemories fails the same way (check B fails with
  "could not be counted"); per-row size and id caps are counted as skips.
- Counting reuses the classification of a run (extracted into pure `classify`/`parseMemory`/
  `scanFiles`/`scanDir` functions per source), not its batches, checkpoints or statistics. The
  conformance kit checks by construction that Live − Skipped equals the live items of a full read
  (fixture, later generation, hostile store) and that `Rescans` matches the declared capability.
  A source that cannot count or fingerprint must declare `NoCount`/`NoFingerprint`; otherwise the
  kit fails.
- T4.4 rebuilds the memory proposal of the raw item with the digest rule (`buildProposal`) and
  applies promote's mapping for the record's kind (`proposalNoteBody`, `promoteDecisionContext`,
  `promoteAttemptHypothesis`/`proposalSection`/`promoteAttemptReason`), so a decision promoted as a
  note or an attempt is compared faithfully. Both sides are Markdown-normalised. A record whose
  raw item is gone counts as `missing_item`; one the mapping cannot rebuild counts as
  `not_comparable`. D fails on any mismatch and when nothing could be compared. Sampling is a PCG
  shuffle seeded by `--seed` (0 means the default 1), so a run can be repeated.
- T4.5 is a SHA-256 over sorted names, then sizes, then contents (base names, so a copied store
  hashes the same). SQLite stores hash the main file and report `ports.ErrStoreInUse` when a `-wal`,
  `-shm` or non-empty `-journal` file exists: `--expect-fingerprint` then fails check E and still
  prints the other checks; `--fingerprint` alone exits 1 with a content-free message. Network
  stores have no fingerprint; asking for one is a usage error (exit 2).
- `--fingerprint` runs alone; it cannot be combined with `--sample` or `--expect-fingerprint`.
- Check details are content-free: numbers, at most a base name of a skipped store file, no memory
  text or error messages. `mismatched_records` lists record ids, which carry a slug of the title.

Vendor facts:

- Qdrant: `POST /collections/{name}/points/count` with `{"exact": true}` returns
  `{"result": {"count": N}}`; without `exact` the count may be approximate. Source: Qdrant API
  reference, "Count points" (api.qdrant.tech), read through Context7 on 2026-12-07. Not run against
  a live Qdrant; the local fake implements the route and refuses a request without `exact: true`.
- pgvector: the count is plain PostgreSQL, `count(*)` and `count(*) FILTER (WHERE ...)` in the
  verified read-only session, every value a bound parameter. Not run against a live PostgreSQL
  (`BRAIN_TEST_DATABASE_URL` unset); the SQL shape is unit-tested and the fake mirrors the rules.
- File stores (JSONL, Chroma, sqlite-vec, Claude memory, Engram): counts follow the readers in
  this repository, no vendor fact needed.

Measured on the conformance kit (every source): 13 live memories before and after a drain, 13
live and 1 deleted after an update for sources with tombstones, the hostile store 6 live and 5
skipped for sources that count skips, and Live − Skipped equal to the live items of a full read in
each of the three; the fingerprint is 64 hex digits, unchanged by check, drain and space queries,
changed by an update. Use-case tests: store 8 = raw 7 + 1 rejected line; a host-rejected memory
on run 1 and a clean run 2 pass A, B and C (store 3, raw 2, host skips 1) for an incremental and
a rescanning source. Byte-identical data directory and store directory (file and directory names
and bytes) were tested over memory-jsonl, over an Engram SQLite store, and with embeddings on
against a local test embedder.

Known limits:

- pgvector skips are a lower bound (Go trims Unicode spaces that SQL `btrim` does not), so a store
  with such ids fails `source_count` although nothing was lost.
- Qdrant cannot count skips; a store with points Qdrant-side rules would skip passes only when the
  host skips explain the difference, otherwise it fails.
- Conservative false fails of the host-skip rule: an item refused once and accepted after it
  changed is counted in both runs; a deleted checkpoint or a removed run file, rows read again in
  pgvector's overlap window or with a NULL updated value, and a rewritten (not appended) JSONL
  file make the sum differ. None of them can make the check pass wrongly.
- `last_run_clean` fails after any run that stored a change; the import needs one more run.
- The JSONL fingerprint uses base names; two configured files with the same base name are ordered
  by path.
- Chroma's fingerprint covers `chroma.sqlite3`, not the segment directories.
- No MCP tool or local API route (out of scope).

### 7.2 WP2 notes

Implemented 2026-12-07: `brain promote --source <connection>` and `brain record review --source
<connection>` (user docs: `docs/import-memory.md`, "Bulk promotion and review").

Decisions:

- Memory connections only (orchestrator decision D1). `brain promote --source` refuses with exit 2 a
  connection whose provider does not emit `domain.ItemMemory` (the list comes from the connector
  registry, `ProvidersEmitting`); inside a run a proposal of another digest rule is
  `skipped_rule`. Reason: a connector proposal is promoted as `origin: connector, reviewed: true`,
  which would break "every bulk-promoted record stays `reviewed: false`". `brain record review
  --source` accepts any existing connection (it only lifts the quarantine).
- One core. Single and bulk promotion share `promoteUnderLock` (per-proposal lock, re-read under
  the lock, `promoteLocked`) and `promoteWriteFor` (the mapping of proposal fields to record
  fields). Bulk review shares `reviewOne` with `brain record review <id>` and `--all`. A golden test
  compares the records (note and decision) of a single and a bulk promotion of the same proposals;
  the memory rule makes no attempt proposals, so there is no attempt case.
- Order is by proposal id. Every skip rule is decided on the proposal as re-read under its lock
  (the admit step of `promoteUnderLock`), first match wins: gone (`skipped_gone`), finished by
  another writer (`skipped_locked`), other rule, other kind, low confidence, snoozed, stale or
  orphaned source, near duplicate; the exact-duplicate refusal comes from the write itself. The
  source health computed there is passed to the write, and the run's connection is loaded once,
  so the health check runs once per proposal. Bulk promotion never forces, never overrides a
  duplicate, never marks anything reviewed and keeps the default decision status `proposed`.
  `--yes` also confirms a local-only source.
- A protected project (without `--allow-protected`) refuses the whole run with exit 2, dry or real,
  before any lock or scan. Protected record paths and size caps fail single proposals.
- Failure classes are content-free: `lock` (lock not taken), `read` (re-read failed for a reason
  other than not found), `protected`, `limit`, `validation`, `conflict`, `status` (record written,
  status not set; a rerun repairs) and `write` (any other error; the record may exist with the
  index or journal step failed, and a rerun finds it by its proposal id and repairs the status).
- `remaining` counts the selected proposals the run did not reach (limit or Ctrl-C). A proposal
  whose record was written before a cancel is not counted; the next run repairs its status
  (record-first repair) and counts it as promoted. The setup reads (connection, project,
  selection) ignore a cancel, so an interrupted run always prints its summary.
- Interrupted runs exit 130 (orchestrator decision D2), both commands, with `interrupted: true` in
  JSON.
- `--dry-run` takes no lock and writes nothing (a test compares every file of the data directory
  byte for byte). It applies the same skip rules to the listed proposals, the record-first repair,
  the write-time refusals of the record (protection, `Validate`, size caps) and predicts the
  duplicate refusal from the fingerprints of the current records plus the records the run would
  have written. Tests compare preview and real run for duplicates, an oversized body, a protected
  record path and a protected project. Not foreseen: changes another writer makes after the
  listing.
- Project resolution without `--project`: the one registered project that holds pending proposals
  of the connection; several are a usage error; none falls back to the connection's only mapped
  project.
- Bulk review selects the records whose primary origin system (`source.PrimaryOrigin`, else
  `source.connection_id`) is the connection; further origins in `source.external_ids` do not
  count. A record with a malformed origin cannot be cleared by a review and is counted as
  `skipped_malformed` (orchestrator decision D3), so a rerun exits 0. An unknown connection and
  server mode exit 2.
- No git commit: promotion, single or bulk, creates no git commit, so the "one commit" of the WP row
  does not apply; records reach git with the next sync.
- CLI-only: a test scans the MCP, local API, HTTP API, server, daemon and agent control sources for
  a call to either use case.

Cost and measured numbers:

- Single promotion creates no git commit and rebuilds nothing; the bulk run keeps it that way.
  Its per-record cost is the single path's: three file locks (proposal, daily note file, proposal
  status), a rewrite of the daily note file, a full revision hash of the curated data after the
  write, listings of the project's notes (duplicate check, relation candidates, record-first
  repair scan), a journal read for the retry check, one index upsert and one journal line. Several
  of these grow with the number of records, so a run is quadratic in the size of the project.
- Measured on the owner's Windows workstation, temp data directory, memory-jsonl source, index and
  journal wired like the CLI: 300 proposals 9.6 records/s; 2,000 proposals in 5 min 50 s,
  5.7 records/s (the digest of the same 2,000 items took 49 s). Profile share of the 2,000 run:
  note append 32 % (of it the revision hash 12 %), note listings 19 %, relation candidates 19 %,
  journal retry check 9 %, proposal status write 9 %, record-first repair scan 7 %.
- Reproduce with `BRAIN_BULK_PROMOTE_BENCH=2000 go test -run TestBulkPromoteThroughput -v
  ./internal/app/`.

Known limits:

- Time per record grows with the number of records in the project; 2,000 proposals took 5 min 50 s
  on the test machine (orchestrator decision D4: speed stays as is in this package). For the
  Engram store of §3.1 expect roughly 20 to 30 minutes; the run is resumable, so
  `--limit` batches are an option. Making it linear needs changes in `fsstore` (revision hash per
  write, one daily file for all notes of a day) and in the write use cases (listings per write);
  that is a separate package.
- The dry run reads the proposals as listed; a change made between the dry run and the real run is
  not foreseen. Relations are not size-capped, so they are not part of the prediction.

### 7.3 WP3 notes

Implemented 2026-12-07: `brain unify relations --source <connection> [--project <id>] [--dry-run]
[--allow-protected] --yes [--json]` (user docs: `docs/import-memory.md`, "Relations between
memories"; compatibility: `docs/schema-compat.md`, "Imported relations").

Vendor layout, checked against Engram's `internal/store/store.go` and `mem_judge`: table
`memory_relations` (id, sync_id, source_id and target_id holding observation sync ids, relation,
reason, confidence, judgment_status `pending|judged|orphaned|ignored`, marked_by_kind/actor/model,
superseded_at, superseded_by_relation_id, created_at, updated_at as `datetime('now')` text); verbs
`related`, `compatible`, `scoped`, `conflicts_with`, `supersedes`, `not_conflict`; no unique
constraint, so several rows can exist per pair. `engram export` 0.2.0 carries a top-level
`relations` list (`superseded_by_relation_sync_id` instead of the row id); 0.1.0 has none.

Decisions:

- One optional port, `ports.RelationSource` (`ReadRelations`, cursor paged, at most 500 per page),
  found by type assertion on the source built by `SourceLookup`; only `engram` implements it.
  The source maps the verb (`ForeignRelation.Kind`) and the judge (`JudgedBy`) itself, so the use
  case holds no vendor alias table. SQLite reads stay read-only with the side-file refusal and the
  `Stable()` check; a table without the five required columns is `ErrUnknownLayout`; a missing
  table or an export without the list is `Absent` (exit 0).
- One mapping, one reader (orchestrator decision D1). `internal/migrate` holds the only
  `memory_relations` SELECT (`engramRelationQuery`, unbounded for `brain migrate --from engram`,
  bounded and paged for the source), one row type (`EngramRelationRow`), one export entry type and
  the only alias table (`MapEngramRelation`) and judge mapping (`EngramVerdictBy`). `brain migrate`
  behaves as before, including writing a judged `supersedes` as accepted; `unify relations` writes
  it pending.
- Rejected: an `import:<connection>` value of `verdict_by` (orchestrator decision B1). Engines
  released before it validate every relation entry on read and accept only empty, `human` and
  `agent`; a git-synced data repository read by such an engine would hide the record, and for a
  note fail the whole daily file, which that engine later moves aside as `.corrupt-…`. No new key or
  value is written: verbs `relates_to`, `compatible`, `scoped`, `supersedes`, `conflicts_with`,
  `not_conflict`, statuses accepted and pending, `judged_at`, `verdict_by` human/agent, `reason`,
  `confidence`. All exist with the same rules from the 0.18.0 tag through 0.29.0 and HEAD
  (`internal/domain/relations.go` and `internal/adapters/fsstore/relations.go` unchanged in that
  range); `TestUnifyRelationsWritesOnlyValuesEveryEngineReads` pins the list. Consequence: an
  imported relation is not marked individually; the run summary identifies what was imported,
  and idempotence compares pair, verb and status.
- Judge: `verdict_by` comes from `marked_by_kind` through `EngramVerdictBy` (B3). An accepted
  import whose store kept no reason gets the fixed reason "Judged in the source store; no reason
  was stored." (D4). A pending import carries no judge, as the domain requires.
- Mapping as briefed, plus two vendor facts: `conflicts_with` is a documented `mem_judge` verb
  and maps to itself (accepted when judged), and `judgment_status = ignored` is counted as
  `skipped_unjudged`. `supersedes` is always pending.
- Identity resolution reads the project's records (`Record.Origins()` plus the legacy forms), not
  the index, so a dirty index cannot misdirect a write. When several current records carry the
  same origin, the smallest record id wins.
- Order: judged rows first, then pending, then the rest; within a group the newest `updated_at`,
  then the relation id. The first row of a pair wins.
- Never overwrite, with one narrow exception (D3). A pair's existing entry stays (`kept_existing`,
  `already` when verb and status match). An accepted import replaces the pair's only entry when it
  is an unjudged `relates_to` candidate (pending, no `judged_at`, no `verdict_by`); for symmetric
  verbs (`relates_to`, `compatible`, `scoped`, `conflicts_with`, `not_conflict`) the reverse
  candidate of the same kind on the target record is removed. Both count as `replaced_pending`.
  Judged entries (accepted or rejected) are never touched; a pending import replaces nothing.
- Writes go through `RecordRelationSetter.SetRecordRelations` once per changed record, in record
  id order, then the index upsert from the record as re-read before the write and a journal line.
  When the re-read shows relations changed since planning, the record fails (`failed`, exit 1)
  and the next run plans it again. Records keep `origin`, `reviewed`, status and validity.
- A protected project is refused before the store is read, dry run included, with the check
  bulk promotion uses; `--allow-protected` overrides it (D2).
- `--dry-run` uses the same plan and writes nothing (a test compares the data directory byte for
  byte and the counters, `replaced_pending` included, with the real run). Ctrl-C stops between
  records; the planned changes not reached are `remaining`, exit 130. A Ctrl-C while the store is
  being read plans nothing, so `remaining` is 0.
- `rejected_cycle` was removed: the only acyclic imported verb, `supersedes`, is always pending,
  and the graph check ignores pending rows, so nothing could reach it.
- Project: `--project`, else the connection's only mapped project, else exit 2. CLI only; the guard
  test that scans agent surfaces also covers `UnifyRelations`.

Known limits:

- A verdict changed in Engram after the import is not followed: the pair is `already` or
  `kept_existing`.
- An imported relation is indistinguishable from one written in the brain with the same values.
- 200,000 relations per run; reasons are read up to 2,000 characters, redacted like other
  imported text and cut to 500 bytes.

### 7.4 WP5 notes

Delivered: `brain eval --corpus <data-dir> --tasks <file> [--project] [--limit] [--hybrid
[--config]] [--json] [--baseline | --write-baseline]`, documented in
[eval.md](../../eval.md#a-question-set-against-a-real-corpus). Reviewed once; the findings below
are folded in.

Decisions:

- **One runner.** The fixture run and the corpus run share the brain wiring (index, sidecar,
  embedder), task execution, summaries, categories, the hybrid column and the gate
  (`eval/brain.go`). They differ only in the record sources they hand in. Each task runs the
  `brain search` use case for one project with a top-5 limit (the CLI shows 20).
- **Indexed population (orchestrator decision D1).** The corpus index holds the curated Markdown
  kinds the live index holds: project states, notes, decisions, attempts, handoffs, ideas, memos,
  sessions and takeaways, through the same reindex code, so the same status rules apply.
  Connector dumps and raw items are left out (they can hold mail and connector data). Because
  they are missing, BM25 term statistics differ from the live index; the text output prints a
  `scope:` line and the JSON lists `run.indexed_kinds` and `run.excluded_kinds`.
  `TestRealQueries` now runs on this population too (through `RunCorpus`), not on the live
  index population it used before (which included dumps and raw items).
- **Read-only by construction.** The path is resolved once and opened with
  `fsstore.OpenExisting`, which creates nothing and refuses a directory without `projects`. The
  records are read through `readOnlyStore`, `readOnlySessions` and `readOnlyTakeaways`: read
  methods delegate, every write method returns an error, and the view has none of the other
  optional capabilities (no index-repair lock file, no dumps, no raw items, no record editing,
  no sync lock). The index, the sidecar and `index/dirty` live in a temporary work directory
  that is also the use case's data directory; it is removed after the index and the sidecar
  are closed. A failed removal prints `could not remove <dir>` after the report and exits 1,
  because the directory holds a full-text copy of the records.
- **Task file.** JSON, backward compatible with `eval/realqueries.json`; unknown keys rejected; a
  leading UTF-8 BOM ignored; `expected_id` and `expected_ids` merge; at least one expected id per
  task (the `none_without_expected` gate check stays not exercised on a corpus too). Labels may
  name `state:<project>`. A label that names a document the corpus does not hold exits 1 with
  every such label listed (on stdout too under `--json`).
- **Baseline.** The existing format holds a corpus run without a change: `fixture_digest` is the
  task file digest. A corpus change does not trigger the digest warning. `--project`, like
  `--limit`, does not combine with a baseline; a `--project` without tasks is a usage error.
- **Parity.** `reference_recall` over the tasks with `reference_hit`, the brain's recall@5 on the
  same tasks per column, `pass` when brain ≥ reference − 0.02. A report, not an exit code.
- **Held records.** Unreviewed (quarantined) records get no vector, as in the product. The fixture
  run still fails on a held record; the corpus run counts them as `held` in the hybrid column.

Measured (development machine, Windows):

- Fixture run against a build of HEAD: identical recall@5 (0.968), precision@5 (0.194), MRR
  (0.948), leak (0/13), per-category recall and MRR, first-expected ranks of all 63 tasks, and
  identical hybrid gate tables and verdicts. Two golden tests (plain and `--hybrid`) pin this
  with latency and token lines masked.
- Synthetic corpus of the tests (2 projects, 6 records, 5 tasks): recall@5 0.8, precision@5 0.16,
  MRR 0.8, leak 0/1, parity 0.75 against 0.75 (pass). With the bait added (a state, an idea, a
  memo, a takeaway, a mail dump, a `dumps/` file, a raw item, `.git`, `brain.yaml`) the corpus
  index holds 10 documents, while a live reindex of the same directory also counts the dump and
  the item. Index build about 50 ms.
- `eval/realqueries.json` on the owner's corpus is not measured in this package (no real data
  directory may be used by the implementer); the command line is in eval.md.

Known limits:

- Dumps and raw items are not indexed, so term statistics, and on a dump-heavy data directory the
  ranking of curated records, differ from a live `brain search`.
- `TestRealQueries` measures rank inside the top 5 (it was inside a 50-hit page), so MRR becomes
  MRR@5; the 0.80 top-5 floor is unchanged.
- The hybrid column of a rehearsal copy leaves unreviewed imported records without vectors (they
  are `held`). Promoted but unreviewed records therefore compete lexically only; review them, or
  read the lexical column, before deciding about hybrid on such a copy.
- Fixture tokens/answer varies slightly between runs (120.5 to 120.8). Cause (orchestrator
  decision D2): `appendRecord` leaves `UpdatedAt` zero, so the store stamps wall-clock time and
  the recency term shifts across second boundaries; `orderClause` already ends with `id ASC`, so
  it is not a tie-order problem. Proposed fix, not done here because it moves the baseline and
  the recorded gate numbers: `UpdatedAt: createdAt` in `appendRecord` plus a baseline refresh.
- The interrupt cleanup relies on the process exiting through the runner's deferred removal; a
  hard kill leaves the work directory in the system temp folder (never in the corpus).

### 7.5 WP7 notes

Delivered 2026-12-07: `docs/migrate-rag.md`, the operator runbook (stages M0–M7 for one store with
gates and the way back, rehearsal comparison table, tables for every `brain unify verify` check
and every counter of bulk promotion, bulk review and `unify relations`, measured timing, the eight
sources, known limits, a checklist per store). Linked from `docs/README.md`, `import-memory.md`
and `release-0.32.0.md`. The docs site (en, ru, zh) is not updated in this package.

Executed: every command block of M1–M4 and M7, with a test build of the branch, against a
throwaway git-mode data directory with a local bare repository as its remote, a rehearsal copy of
it with the remote removed, and a synthetic Engram SQLite store (7 observations, one deleted, one
too short; 5 relations: judged, judged `supersedes`, pending, one with an unpromoted end, orphaned).
Observed: verify passes A–C before the digest and all five checks after promotion with
`--sample 20 --expect-fingerprint`; promote dry run = real run (5), second run 0; relations 3
written, 1 unresolved, 1 orphaned, second run 0 written and 3 already; review 5 then 0; parity
pass; the snapshot's SHA-256 and fingerprint unchanged at the end, also after making it read-only.
Also executed: the refusal of a store with a `-wal` side file, the duplicate-connection refusal,
`brain sync` on the copy (commits locally, fails at fetch, exit 1), trash and restore of a promoted
record, the PowerShell variants of the copy and hash steps. Not executed: M0, M5 and M6 (owner
steps; `brain agents sync` not run), `brain index --vectors` with an embedder (only the disabled
answer), `eval --hybrid --config` with a real embedder, network sources.

Deviations from §4 forced by the real commands:

- M2 includes promotion, relations and review, and M3 runs at the end of the rehearsal: a parity
  label must name a record id, and records exist only after promotion.
- Record ids carry a time-based suffix, so the rehearsal and the real run give different ids. The
  task file must be labelled again after M4; `--baseline` then compares metrics with a "baseline
  was produced from different fixtures" warning (the digest covers the task file).
- Rollback after M4: no command lists records by connection (`brain record list --json` has no
  `source`). The runbook keeps the `record_ids` of `brain promote --source --yes --json` (at most
  1,000 per run, so `--limit 1000` batches) and trashes them with `brain record trash`.
- M1 records the file SHA-256; `brain unify verify --fingerprint` is a different value (names,
  sizes and contents) and is recorded in M2.
- A copied data directory's `brain.yaml` names the original `data_dir`; the copy must be edited to
  `data_dir: .` before any command, or the rehearsal writes to the real directory.
- A second store of the same provider in one data directory needs its own `--account`: connection
  identity is provider, base URL and account.
- Promotion makes no git commit, and `brain sync` without `--push` only commits (observed
  `ahead: 1`); M4 and the rollback end with `brain sync --push`, gated on `ahead: 0`.

Second round (review of the runbook: 1 blocker, 5 important, 7 minor), executed with the test
build called by absolute path and a temporary home, on new throwaway directories:

- **Digest cap (blocker).** `brain digest --source` scans `DefaultProposalDigestLimit` = 500 items
  unless `--limit` is given; the CLI has no upper bound (`--limit 1000000` over 620 items scanned
  620). On a synthetic Engram store of 620 live memories: a digest without `--limit` printed
  `scanned: 500`, `truncated: true`; a rerun scanned the same 500 (after promotion all `skipped`);
  bulk promotion of the 500 then left `unify report` at `SKIP 500 WOULD 120`, and `unify verify`
  printed `digest_reconciles pass … would_propose=120` and `result: pass`. With `--limit 620`:
  120 more proposals, promoted in two `--limit 100` batches (100 + 20), then `would_propose=0`,
  report `PROMOTED 620`, and verify with `--sample 20` passed. The runbook now passes `--limit` of
  at least `items_live`, gates on `truncated: false`, and adds a gate after promotion: report
  `WOULD` and `PENDING` 0, verify `would_propose` 0. Engine defect: `unify verify` passes while
  memories were never proposed.
- **Rollback.** On a fixture: promote 5 (`--json`), trash all 5 ids, then `brain promote --source
  --yes` printed "no pending proposals", `brain promote <proposal-id> --yes` (also `--force`)
  printed "already promoted: … -> note …", a new digest counted the 5 items `skipped`, and
  `verify --sample` failed with "no promoted record of this connection exists in the project".
  A rolled-back M4 could not be redone with the engine's commands at that time (fixed later, see
  §7.6); `brain record restore` of the same
  ids brought every record back and the sample check passed. The trash loop was executed in
  PowerShell 7 (`ConvertFrom-Json`) and, in sh, with a stand-in for `jq` (jq is not installed on
  the test machine), followed by `brain sync --push` (`ahead: 0`).
- **Snapshot.** `sqlite3 -readonly` on a WAL-mode copy created `-wal` and `-shm`; the
  `file:…?immutable=1` URI created none (sh and PowerShell). `PRAGMA wal_checkpoint(TRUNCATE)` on
  a copy with side files left the database file only; the hash after it is the reference.
- **Rehearsal safety.** Every M2/M3 command now carries `--config`; each one was run that way.
  `brain eval --corpus` is the exception (its `--config` is the embedder); run on the real
  directory it left every file and directory name and byte unchanged. The PowerShell 7 copy block
  (folder-exists guard, `git remote -v`, `Set-Content -Encoding utf8NoBOM`, `brain status`) was run
  on 7.6.2; the written `brain.yaml` has no BOM.
- **Other fixes.** Version gate by `brain version` (a source build prints 0.1.0); `brain record
  list --limit 100000 --json` (the default is 50) and confirmation through `origins` of
  `brain record show --json`; baseline checks named and latency left to the owner; M4 compares the
  sum of `promoted` over batches (2 + 2 + 1 observed); parity on the real directory without a copy.
- **Timing.** The figures are from the Go benchmark of the use case, not from the CLI: 9.6
  records/s at 300 proposals and 5.7 records/s at 2,000 (5 min 50 s), as in §7.2.

### 7.6 Fixes after WP7 (2026-12-07)

The two engine defects of §7.5 are fixed on `feat/0.32-unify`.

- **Complete digest and stage gate (`469485a`).** `brain digest --source <c> --all` without
  `--limit` scans every stored item (`ProposalDigestOptions.Unbounded`; `Limit == 0` keeps the
  default of 500 for every other caller, and the windowed digest is unchanged). A truncated
  `--write` run says on stderr that a rerun starts from the first item. `digest_reconciles` gains
  `not_proposed` (no proposal written) and `pending` (written, not promoted or dismissed; a stale
  proposal counts here). New opt-in check `stage`: `brain unify verify --expect-stage proposed`
  passes when `not_proposed` is 0, `promoted` when both numbers are 0; a truncated dry run fails
  it. Decided limits, documented and not coded: a pending proposal whose memory is now an exact
  duplicate counts under `duplicates`, so the report can show `PENDING` above 0 while the stage
  passes; the check is per project and does not prove that records exist, so M4 runs it together
  with `--sample` and `source_count`. Tests: 501 items at the use case, the 620-memory scenario
  through the CLI (24 s, skipped under `-short`), T3 extended with both stages.
- **Redo after a rollback (`030b038`).** `brain promote <id> --reopen` puts a promoted proposal
  back to pending when its record is not live (optional port `ProposalReopener`, compare-and-swap
  on the record id; `SetStatus` keeps terminal statuses frozen). A live record, a dismissed
  proposal and an idea proposal are conflicts. Bulk `brain promote --source <c> --reopen` lists
  what would come back in a dry run and skips records a merge absorbed and records an applied
  consolidation manifest on the same machine lists (`skipped_consolidated`); an unreadable
  manifest stops the run before any write. `--trashed-since` narrows the run to records trashed
  since the rollback; trash times come from the journal, read in pages with the additive
  `JournalQuery.Until` (inclusive), so a rollback of several thousand records is covered.
  Promotion after a reopen writes a new record id. `brain record restore` and merge rollback
  refuse, under the proposal lock, a record whose proposal another live record already holds; the
  local API restore route declares the 409 additively. The check under the lock reads one record
  by id (optional port `RecordLocator`): 0.16 to 0.45 ms per candidate against 10.9 ms for a
  listing of 2,000 notes; the whole reopen is about 22 ms per proposal.
- **Not done.** No reopen through MCP or the local API. Archive detection is local to the machine.
  A record archived by consolidation, restored by hand and trashed again still counts as
  `skipped_consolidated` in bulk (single reopen works). The redo commands of the runbook were
  executed on a JSON Lines store named `eng`, not on an Engram store.

## 8. Acceptance

1. Every store of the inventory has a class, a decision and the owner's approval.
2. Every migrated store has recorded T4 numbers with all five checks passing and a T5 result
   inside the tolerance or signed off.
3. No source store was written to: file hashes before and after are equal; network stores were
   read with a read-only account.
4. After each cutover no harness configuration and no agent instruction file names the removed
   tool, and a new session starts without an error in every harness the owner uses.
5. One rollback was rehearsed: the old server restored from the configuration backup and answering.
6. The stores that stay (class D, uncovered languages of class C, anything the owner keeps) are
   listed with the reason.

## 9. Security

- Rehearsals run on a copy of the data directory with the git remote removed. The real data
  directory is touched only at M4.
- Stores are opened read-only. Credentials of network stores come from the secret store and are
  never written to `brain.yaml`, the inventory, a record or a log.
- Imported text is untrusted: raw items stay out of context, promoted imports are quarantined
  until reviewed. Bulk promotion does not change that.
- **Data of an employer does not go into a personal brain.** A store that holds corporate data is
  migrated only into a brain whose data repository and server belong to that company (P4), or it
  stays. The inventory marks the owner of the data for every store.
- Embedding sends record text to the configured endpoint. A loopback endpoint keeps it on the
  machine; a remote one needs `allow_remote: true`.

## 10. Risks

| Risk | Mitigation |
|---|---|
| Search gets worse after a store is switched off | M3 parity set before the import, M5 parallel run before the cutover |
| Imported memories bury curated records | Dedup in the digest (exact, identity, simhash, cosine), quarantine, `--min-confidence`, the review queue |
| A store is open in its tool and refused | M1 copies the store with the tool closed; the copy is what the connection reads |
| An agent keeps calling a removed tool | M6 changes the shared instructions in the same step and checks every harness |
| A store type has no source and no text | Class B path: read the documents again |
| Chunk vectors turn the brain into a second RAG stack | WP6 is gated by a measured loss and by a separate decision |

## 11. Questions (answered 2026-12-07: the recommended option in every row)

- Q-S8-1. Is "one database" the git records plus a derived sidecar on each machine (recommended),
  or does the owner want a shared vector index on a server (WP8, after P4)?
- Q-S8-2. Class B: read the source documents again and search them lexically first (recommended),
  or build chunk vectors now?
- Q-S8-3. Bulk promotion: records stay quarantined until a sampled review (recommended), or are
  they trusted at promotion?
- Q-S8-4. Corporate stores: wait for a corporate brain server (recommended), or stay as they are
  for good?
- Q-S8-5. Order: the operational migration of class A right after the 0.32 release and before P4
  (recommended), or after the server and the console?
- Q-S8-6. Product RAG (class D) stays where it is (recommended)?
- Q-S8-7. Length of the parallel run of M5: 7 days (recommended) or another number.
- Q-S8-8. Engram prompts and sessions: leave them in the archive (recommended: prompts are raw
  user text, and sessions are what the brain's own capture of S1 records from now on), or import
  them too?
- Q-S8-9. The other machines: run the same inventory on each before M4 (recommended), or treat
  this workstation as the only place with data?
