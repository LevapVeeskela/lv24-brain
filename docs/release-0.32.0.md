# Release 0.32.0 - Unify: foreign memory, embeddings, graph export

Status: draft, unreleased. Nothing in this file is published yet; version
numbers, validation and the hybrid-search verdict are filled in when the
release is cut.

## Summary

Engine 0.32.0 pulls memories that other tools keep (vector stores, agent
memory layers, JSON dumps) into the raw zone and turns them into curated
records through the ordinary digest and review path, with duplicate checks
and quarantine. Records can carry several external origins (the **identity
map**). An opt-in **embedding sidecar** stores one vector per record, reusing
the vectors a source store already holds when the spaces match.
`brain unify report` shows what happened per memory connection, and
`brain graph export` writes the knowledge graph.

The local index moves to schema **14** and rebuilds itself once. Data schema
stays **1**. Everything is opt-in; with no memory connection and embeddings
off the engine behaves as before.

## What changed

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
  other connections are refused. Stale, snoozed, near-duplicate,
  low-confidence (`--min-confidence`), other-kind (`--kind`), other-rule and
  exact-duplicate proposals are skipped and counted, decided on the proposal
  as read under its lock; other failures are counted and the run goes on.
  `--limit`, `--dry-run` (writes nothing and predicts the write-time
  refusals), `--json`; Ctrl-C prints the summary, exits 130 and a rerun
  continues. Records stay quarantined.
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
  check. Records of other origins are never touched.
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
  loop) embeds records of the configured kinds into `index/vectors.db`, a
  separate int8 SQLite file, through one OpenAI-compatible `/embeddings`
  endpoint, loopback by default.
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
  `brain_graph(action=knowledge)` emit the knowledge graph of curated memory.
  See [graph-export.md](graph-export.md).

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
  [--fingerprint | --expect-fingerprint <hex>] [--json]`, read-only. Five
  checks: the digest dry run accounts for every item; the store's own count
  minus the raw zone equals the source and host skips exactly (every memory
  source can count; Qdrant cannot report skips, pgvector's skip count is a
  lower bound); the newest run changed nothing; a seeded sample of promoted
  records holds the text promote derives from its memory; the
  store's file fingerprint is unchanged (file stores only). Exit 0, 1 on a
  failed check, 2 on a usage error. Sources gain two optional methods,
  `CountMemories` and `Fingerprint`, and the conformance kit tests both. See
  [import-memory.md](import-memory.md#verifying-an-import).
- An incomplete migration no longer passes every gate. `brain digest --source
  <connection> --all` without `--limit` scans every stored item (it stopped at
  500 before, and a rerun scanned the same 500 again); an explicit `--limit`
  still caps it, and a truncated `--write` run says on stderr how to reach the
  rest. `digest_reconciles` reports `not_proposed` and `pending`, and the new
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

- [migrate-rag.md](migrate-rag.md) walks one store through the stages of the S8 migration
  (inventory, snapshot, rehearsal on a copy without a git remote, parity set, import, parallel
  run, cutover, archive) with the commands above in order, the gate of each stage, how to go back,
  and a checklist per store.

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
| search p95 (query vector apart) | 7.0 ms | 10.7 ms |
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

- **Local index schema 14.** The first open rebuilds the index once; nothing
  to do.
- **Older engines drop `source.external_ids` on rewrite.** An engine older than
  0.32 does not know the key and drops it whenever it rewrites the record or
  note marker (pin, validity, relations, `brain record merge`, a topic
  upsert); the primary origin survives. Upgrade every machine that shares the
  data repository before any importer writes origin lists
  ([schema-compat.md](schema-compat.md#identity-map)).
- **Server mode** stores no `source` at all (neither the primary origin nor
  the list; no Postgres migration in 0.32), has no embedding sidecar and no
  `brain index --vectors`, and refuses `brain unify report` and
  `brain digest --source`: the raw zone lives in a local or git data
  directory.
- Everything else is additive: new sources, a new item kind, new commands and
  an optional config block.

## Limitations

- `qdrant`, `pgvector` and `mem0` were tested against local fakes, not live
  servers; the Chroma and mem0 layouts were checked against their source code,
  not against stores written by released builds.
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

## Validation

To be filled in when the release is cut.

## Upgrade

```sh
brain update --yes          # on every machine that writes to the data repository
brain doctor                # index schema 14, embeddings check
brain unify report          # after adding a memory connection
```
