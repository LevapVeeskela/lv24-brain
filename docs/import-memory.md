# Importing foreign memory

LV24 Brain can pull memories kept by other tools (vector stores, agent memory
layers, notes dumped by a script) into its raw zone and turn them into curated
records through the ordinary review path. Engine 0.32 ships eight memory
sources. `brain unify report` shows, per connection, what was read, what the
digest would do with it, what was promoted and where the vectors came from.

Imported memory is untrusted text. It stays in the raw zone until you promote
it, and a promoted import is a quarantined record until you review it.

To move a whole store, stage by stage with a rehearsal on a copy, checks and a
cutover, follow the runbook [migrate-rag.md](migrate-rag.md).

The path is always the same:

```sh
brain connection add <source> --id <connection> --setting ... --project demo
brain connection run <connection>                # items land in the raw zone
brain digest --source <connection> --all --write # proposals, with dedup
brain review --project demo                      # pending candidates
brain promote <proposal-id> --yes                # quarantined record
brain record review <id>                         # trusted after you check it
brain unify report                               # what happened, per connection
```

## Sources at a glance

| Source | Reads | Changes | Deletes | Vectors |
|---|---|---|---|---|
| [`memory-jsonl`](#memory-jsonl) | JSON Lines files | appended lines | tombstone lines | yes, with `model` |
| [`chroma`](#chroma) | a Chroma persistence directory (`chroma.sqlite3`) | by `seq_id` | no | no (re-embedded) |
| [`sqlite-vec`](#sqlite-vec) | a mapped table of a SQLite file | by `updatedcolumn`, else full pass | no | yes, with `model` |
| [`claude-memory`](#claude-memory) | agent memory directories (`MEMORY.md` + one file per memory) | by file size and time | no | no |
| [`engram`](#engram) | an Engram SQLite database or JSON export | by `updated_at`, else full pass | `deleted_at` | no |
| [`qdrant`](#qdrant) | one Qdrant collection over REST | full pass every run | no | yes, with `model` |
| [`pgvector`](#pgvector) | one mapped PostgreSQL table or view | by `updatedcolumn`, else full pass | no | yes, with `model` |
| [`mem0`](#mem0) | what mem0 writes to Qdrant, pgvector or Chroma | as the store below it | no | over Qdrant and pgvector, with `model` |

## Common rules

These hold for every memory source.

- **Read-only.** A source opens its store read-only and never writes next to
  it.
- **Memory items.** Every source emits items of kind `memory`. The item id is
  `<provider>:<collection>:<foreign id>`; the collection comes from a stable
  native name of the store (file, collection, table, directory), never from
  what else is present.
- **Untrusted and local.** Each connection is local-only by default: its raw
  items never leave this machine unless you change its publish policy. Raw
  items stay out of context; a promoted import is quarantined (see
  [Provenance](#provenance-and-context)).
- **Long ids.** Ids and change values (record ids, `updatedcolumn` values,
  Engram times) longer than 1 KiB are never written into a checkpoint: such
  rows are skipped and counted as bad ids, so one hostile row cannot block a
  connection.
- **Unknown layouts fail closed.** A store whose layout is not the documented
  one is refused with an error that names the supported layout instead of
  being guessed at.
- **Re-reading a store from the start.** The CLI has no command that clears
  the checkpoint of one connection. Removing the connection keeps its
  checkpoints; `brain connection remove` prints how to purge them (delete the
  connection's folder under the data directory and rebuild the index), which
  also drops its retained items. Adding the store again under a new connection
  id also reads it in full.

### Local SQLite stores

`chroma`, `sqlite-vec`, `engram` and `mem0` over Chroma read a SQLite file. A
SQLite store that has a `-wal`, `-shm` or non-empty `-journal` file beside it
is in use (or was not closed cleanly) and is refused: close the program that
owns it, or copy the database together with its side files to another folder
and point the connection at the copy. An empty `-journal` (what
`journal_mode=TRUNCATE` leaves after every commit) is accepted. A store kept
in `journal_mode=PERSIST` (its journal stays non-empty) or one whose program
keeps the `-wal` file after closing must always be copied first. A store that
gets side files while a batch is being read fails that batch; nothing from it
is emitted and the next run retries.

### Network stores

The `qdrant`, `pgvector` and `mem0` (over Qdrant or pgvector) sources read a
store over the network. They only read: no write, delete, index or collection
call is ever sent, and PostgreSQL sessions are verified read-only. Each
connection is marked as carrying personal data.

- Secrets (`apikey`, `password`) never go in settings: a secret in settings is
  refused. Store them with `brain connection secret set <id> <field>`. They are
  never written to logs, errors or checkpoints.
- The title is the mapped title or the first non-empty line of the text (at
  most 120 runes); labels are at most 32; a URL must be `http` or `https`.
- A point or row without usable text (missing, blank, invalid UTF-8, NUL, or
  longer than 1 MiB) is skipped and counted, never stored. A store whose first
  5 points or rows of a pass carry no text in the mapped place is refused with
  an error naming the supported layout.
- **Deletes are not detected.** A point or row removed from the store stops
  being read, but its raw item stays until you remove it.
- Ids are used as stored: an id with leading or trailing whitespace is
  skipped and counted as a bad id, never trimmed.
- Vectors are never stored in items. With `model` set, the source reports the
  vector space and hands stored vectors to the embedding sidecar on request
  (see [Vectors](#vectors)).

## Sources

### memory-jsonl

A JSON Lines file that anything able to dump its memory can write.

**Format (layout v1).** One JSON object per line, UTF-8, `\n` or `\r\n` line
ends, an optional BOM at the start of the file. Files ending in `.jsonl` or
`.ndjson` are read.

| Field | Required | Meaning |
|---|---|---|
| `id` | yes | A non-empty string or a number, unique within the file. It is the idempotency key: a later line with the same id replaces the earlier one. Numbers are kept as written, so `42` and `"42"` are the same id. |
| `text` | yes, unless `deleted` | The memory text. It becomes the item body. The engine's item body limit (512 KiB) applies: a longer text is cut by the engine, and the cut is marked in the body and counted in the run. |
| `metadata` | no | An object. Known keys: `title`; `author` (or `user`); `tags` and `labels` (string arrays, merged, at most 32); `url` (`http`/`https` only). Other keys are ignored. |
| `created_at`, `updated_at` | no | RFC 3339 strings or Unix time in seconds or milliseconds. Anything else is treated as unknown. |
| `vector` | no | An array of numbers. It is never stored in the item; see [Vectors](#vectors). |
| `deleted` | no | `true` makes the line a tombstone for its `id`. A memory is only ever deleted by a tombstone. |

```jsonl
{"id":"m-1","text":"We decided to keep the journal in JSONL because appends never rewrite history.","metadata":{"tags":["storage"]},"created_at":"2026-11-30T09:00:00Z"}
{"id":"m-2","text":"The sync loop retries a failed push three times with a growing pause."}
{"id":"m-1","deleted":true}
```

```sh
# One file, one directory, or a comma-separated list of both.
brain connection add memory-jsonl --id old-memory \
  --setting paths='/absolute/path/memories.jsonl' --project demo
brain connection run old-memory
```

| Setting | Meaning |
|---|---|
| `paths` | Required. Absolute files or directories; a relative path is refused. A directory is scanned without recursion for `.jsonl` and `.ndjson` files; symbolic links are skipped, and a symbolic link given directly is refused. |
| `model` | Optional. The embedding model that produced the stored vectors. Without it the source reports no vector space. |
| `metric` | Optional, `cosine` (default), `dot` or `l2`. |
| `normalised` | Optional, `true` or `false`. |

Mapping to a raw item:

- `Ref.ExternalID` is `memory-jsonl:<collection>:<id>`. The collection is the
  file's base name without its extension, lower-cased and sanitised, followed
  by 8 hex digits of a hash of the file's absolute path (`Team Notes.jsonl`
  becomes `team-notes-1a2b3c4d`). It depends only on that file's path, so
  adding other files never changes it. Moving or renaming a file makes it a
  new collection: its memories are imported again under new ids, and the old
  items stay until you remove them.
- `Title` is the metadata title or the first non-empty line of the text, at
  most 120 runes.
- Secrets in the text are redacted on ingest, and e-mail addresses are hashed
  (the source is marked as carrying personal data).

Skipped lines are counted, never stored: invalid JSON, a missing `id` or
`text`, invalid UTF-8 or NUL bytes, an id that is too long, and lines longer
than 1 MiB. A file larger than 1 GiB is skipped. A file whose first lines are
not memory-jsonl objects is refused with an error that names the file and
the layout ("memory-jsonl v1"). The refusal fails closed: one file with an
unknown layout stops the whole connection run until the file is fixed or
removed from `paths` (or from the directory).

Incremental reads: each file keeps its own checkpoint (the byte offset read so
far, the file size and modification time, and hashes of the first and last
4 KiB before the offset).

- An unchanged file is not read again, so a repeated run reads nothing new.
- Lines appended to a file are read from the stored offset.
- A file that is truncated, or whose start or end before the offset changed,
  is read again from the beginning. Items with the same id and text are
  stored as unchanged.
- A last line without a line break is read only once it is a complete JSON
  object; otherwise it waits for the next run.

Limits: an edit inside a file that leaves both hashed windows unchanged is not
detected until the file is rewritten or truncated, and a replacement with the
same size and modification time is not detected at all. Rewrite or touch the
file when you edit lines in the middle.

### chroma

Reads the records of a local Chroma persistence directory from its
`chroma.sqlite3`. Only that file is opened (read-only); the per-segment index
folders are never touched.

Supported layout, checked on 2026-12-06 against the Chroma repository (main
branch: `rust/sqlite/migrations/metadb` and `sysdb`,
`rust/segment/src/sqlite_metadata.rs`,
`chromadb/segment/impl/metadata/sqlite.py`). The layout is recognised by the
store's own `migrations` table, not by a release number (the mapping to
Chroma release numbers was not verified):

- `metadb` migrations at version 5 or 6 (version 5 turns `max_seq_id` into an
  integer; 6 adds array metadata) and `sysdb` migrations up to version 11;
- tables `collections(id, name)`, `segments(id, collection)`,
  `embeddings(id, segment_id, embedding_id, seq_id)` and
  `embedding_metadata(id, key, string_value, int_value, float_value)`;
- every `embeddings.seq_id` an integer (checked on each page read: a page with
  another type fails the whole batch, nothing from it is emitted).

Older stores (an earlier `metadb`, or `seq_id` stored as a blob) and newer
ones (migrations this version has not been checked against) are refused with
an error that names the supported migrations. Upgrade Chroma, or export the
collection to JSON Lines and use `memory-jsonl`.

```sh
brain connection add chroma --id chroma-notes \
  --setting path='/absolute/path/chroma-data' --setting collection=notes --project demo
```

| Setting | Meaning |
|---|---|
| `path` | Required. The absolute persistence directory (the folder holding `chroma.sqlite3`). |
| `collection` | Optional. One collection by name; default every collection. |

- Item id: `chroma:<collection name>:<record id>`. A collection name used twice
  in one store (two databases) is refused, because the ids would collide. A
  record id over 1 KiB is skipped and counted.
- Not read: records still waiting in Chroma's own write queue
  (`embeddings_queue`, not yet applied to the metadata tables; they appear
  once Chroma applies them) and array-valued metadata (the
  `embedding_metadata_array` table of `metadb` 6).
- Body: the record's document (metadata key `chroma:document`), unchanged.
  Records without a document, with a blank one or one over 1 MiB are skipped
  and counted.
- Metadata: `title`; `author` or `user`; `labels` and `tags` (comma separated
  strings); `url`; `created_at` and `updated_at` (RFC 3339 text or Unix
  seconds or milliseconds). Every other key is ignored. Chroma's own row time
  is not used.
- Changes: Chroma writes the record's log offset into `seq_id` on add, update
  and upsert, so a run reads only records with a newer `seq_id` (per
  collection checkpoint).
- Deletes: Chroma deletes records physically, so deletes are not reported.
- Vectors: Chroma keeps vectors in its HNSW index files, not in SQLite. They
  are not read; the embedding sidecar embeds Chroma items itself.
- Limits: 500 items and 10,000 records per batch, 1,000 collections.

### sqlite-vec

Reads memories from an ordinary table of a SQLite file, with an explicit
column mapping. This covers tables that keep vectors the way sqlite-vec stores
them.

```sh
brain connection add sqlite-vec --id app-memories \
  --setting path='/absolute/path/app.db' --setting table=memories \
  --setting idcolumn=id --setting textcolumn=content \
  --setting updatedcolumn=updated_at --setting vectorcolumn=embedding \
  --setting model=all-minilm --project demo
```

| Setting | Meaning |
|---|---|
| `path` | Required. Absolute path to the SQLite file. |
| `table` | Required. An ordinary table. |
| `textcolumn` | Required. The memory text. |
| `idcolumn` | A unique column (the primary key or a column with a single-column unique index). It may be left out only when the table has an `INTEGER PRIMARY KEY` (the rowid alias); any other rowid can be renumbered by `VACUUM`, so such a table is refused without `idcolumn`. |
| `titlecolumn`, `authorcolumn`, `urlcolumn` | Optional. `urlcolumn` must hold `http`/`https` links. |
| `labelscolumn` | Optional. A JSON array of strings, or a comma separated list. |
| `createdcolumn`, `updatedcolumn` | Optional. RFC 3339 or SQLite `YYYY-MM-DD HH:MM:SS` text, or Unix seconds or milliseconds. |
| `vectorcolumn` | Optional. The vector column. |
| `model`, `metric`, `normalised` | Optional. Describe the stored vectors, as for `memory-jsonl`. `model` needs `vectorcolumn`. |

Table and column names must match `[A-Za-z_][A-Za-z0-9_]*`; they are always
quoted, and nothing else from the settings is ever written into SQL. A free
text filter is not accepted. The table, the columns and the uniqueness of the
id column are checked before any row is read.

- A `vec0` virtual table is refused: reading it needs the sqlite-vec
  extension, which the engine does not load. Map an ordinary table that holds
  the vectors (as `vec_f32` blobs), or export the memories to JSON Lines. Other
  virtual tables, views and `WITHOUT ROWID` tables without `idcolumn` are
  refused too.
- Item id: `sqlite-vec:<table>:<id>`; integer ids in decimal. Rows whose text
  is not text, is blank, holds NUL or is over 1 MiB are skipped and counted;
  blob ids, NULL ids, and ids or updated values over 1 KiB are skipped and
  counted as bad ids.
- Changes: with `updatedcolumn` a run reads the rows ordered by (updated, id)
  after the checkpoint, so a row whose value grows is read again; rows with no
  updated value are read in the first pass only. The column must grow on every
  change. A run that starts where the last one finished re-reads the rows
  holding the last updated value, so a row with a smaller id that changed
  within that same value (the same second, for times in seconds) is not
  missed; the rows already emitted with that value are recognised by a small
  set of fingerprints kept in the checkpoint and are not emitted again (past
  256 such rows they are emitted again and stored as unchanged). Without it
  every run is a full pass and unchanged rows are stored as unchanged.
- Deletes: not reported.
- Vectors: a little-endian float32 blob (4 bytes per dimension, what
  sqlite-vec's `vec_f32()` and its client serialisers write) or a JSON array
  text, both checked against the sqlite-vec documentation on 2026-12-06. int8
  and bit vectors are not read. The space is the configured model with the one
  dimension found in the column; no model or mixed dimensions mean no vector
  space. Stored vectors are looked up by id.
- Limits: 500 items and 10,000 rows per batch.

### claude-memory

Reads the file-based memory directories that agent harnesses keep: an index
`MEMORY.md` and one Markdown file per memory with YAML frontmatter.

```markdown
---
name: user-role
description: The user maintains the sync engine
metadata:
  type: user
---

Prefers short reviews. See [[project-sync]].
```

```sh
brain connection add claude-memory --id agent-memory \
  --setting paths='/absolute/path/memory' --project demo
```

| Setting | Meaning |
|---|---|
| `paths` | Required. Comma or newline separated absolute memory directories. A symbolic link given here is refused. |

- A directory is accepted when it holds `MEMORY.md` or at least one Markdown
  file that starts with frontmatter; anything else is refused as an unknown
  layout. It is read without recursion; symbolic links are skipped and
  `MEMORY.md` itself is never a memory.
- Each other `*.md` file is one memory. The id is the file name without `.md`
  (unique in its directory). The frontmatter `name` is a label: it need not be
  unique and may be edited, so it never becomes the id. `%XX` escapes in the
  file name are decoded (an id may hold characters a file name cannot); two
  files that decode to one id are both skipped and counted. Renaming a file
  gives its memory a new id. The title is `description`, else `name`, else the
  first body line. Labels: `type` or `metadata.type`,
  then `tags` and `labels`. Times: `created_at` and `updated_at` from the
  frontmatter only (the file time is not used, so touching a file does not
  change its item). A file without frontmatter is still a memory: its whole
  text is the body. `[[name]]` links are kept as written.
- Item id: `claude-memory:<collection>:<id>`, where the collection is the
  directory name, sanitised, plus 8 hex digits of a hash of its absolute path
  (the `memory-jsonl` rule).
- Skipped and counted: files over 256 KiB, NUL bytes or invalid UTF-8, broken
  frontmatter, an empty body.
- Changes: the checkpoint keeps an 8-byte fingerprint of name, size and
  modification time per file; unchanged files are not read again. A same-size
  edit that keeps the modification time is not detected.
- Deletes: not reported (the fingerprints cannot name a removed file).
- Limits: at most 1,000 memory files per directory (a larger directory is
  refused), 500 items per batch. No vectors.

### engram

Reads an Engram store as a repeatable source, so later pulls bring only what
changed. `brain migrate --from engram` keeps working unchanged.

```sh
brain connection add engram --id engram --setting path='/absolute/path/engram.db' --project demo
```

| Setting | Meaning |
|---|---|
| `path` | Required. An Engram SQLite database or an Engram JSON export. |

- Layout: a database with an `observations` table holding at least `id` and
  `content` (other Engram columns are read when present), or a JSON export
  (an observations array, or an object with `observations` at the top level or
  under `tables`). Anything else is refused. Engram keeps its database open
  in WAL mode while it runs: close Engram or copy the database first.
- Item id: `engram:observations:<sync id>`, or `engram:observations:local-<row
  id>` for a row without a sync id; a sync id or change time over 1 KiB is
  skipped and counted.
- Records imported earlier by `brain migrate --from engram` carry the legacy
  form `engram:<sync id>` (or `engram:local-<row id>`) in
  `source.external_id`. The digest looks an item up under both forms in the
  identity map (see [already imported](#already-imported)), in every project
  and in the trash, so such a memory is not proposed again even when
  `brain migrate` rebuilt its text into structured fields (decisions and
  policies) or put it into another project: it is counted as a duplicate,
  as `imported elsewhere` or as `removed earlier`. The digest needs a built
  search index for this and stops when there is none.
- Mapping: title, else the first content line; the content unchanged as the
  body; labels `type`, `scope`, `topic_key`, `project` and `superseded` when
  another observation supersedes it (superseded rows stay live; review decides);
  `created_at` and `updated_at`. No author or URL.
- Deletes: a row with `deleted_at` is reported as a delete.
- Changes: with `updated_at` a run reads rows whose latest change (the largest
  of `created_at`, `updated_at`, `deleted_at`) is after the checkpoint. Engram
  writes whole seconds, so a run that starts where the last one finished
  re-reads the rows of the last second: a row with a smaller id changed within
  that second is read, and the rows already emitted (recognised by
  fingerprints in the checkpoint) are not emitted again. A row that arrives
  through Engram's own sync import with an `updated_at` older than the
  checkpoint is not seen until it changes again (see re-reading a store in
  [Common rules](#common-rules)). Without `updated_at` every run is a full
  pass. A JSON export is always read whole.
- Limits: 500 items and 10,000 rows per batch, content over 1 MiB skipped,
  exports over 256 MiB refused. No vectors.

#### Relations between memories

Engram also keeps relations between memories (its `memory_relations` table,
filled when an agent judges a conflict). A connection run imports observations
only. Once the observations are records, copy the relations onto them:

```sh
brain promote --source engram --yes                       # observations become records first
brain unify relations --source engram --dry-run           # counts, writes nothing
brain unify relations --source engram --yes [--project demo] [--json]
```

Run it after [bulk promotion](#bulk-promotion-and-review), and again after a
later promotion: each run picks up the relations whose ends have become
records since. `--project` defaults to the connection's only mapped project;
both ends must be current records of that project.

Each stored relation is resolved through the identity map of the project's
records (`source.external_id` and `source.external_ids`, including the legacy
`engram:<sync id>` form of `brain migrate`) and written on the record of its
source memory, through the same write path as `brain relation judge`. Verbs
and judges are mapped by the same functions `brain migrate --from engram`
uses:

| Engram `relation` | Engram `judgment_status` | Brain relation |
|---|---|---|
| `related` | `judged` | `relates_to`, accepted |
| `compatible`, `scoped`, `not_conflict`, `conflicts_with` | `judged` | same verb, accepted |
| `supersedes` | `judged` | `supersedes`, **pending** |
| any of the above | `pending` | same verb (`related` as `relates_to`), pending |
| `pending` (no verb yet) | any | not written (`skipped_unjudged`) |
| any | `orphaned` | not written (`skipped_orphaned`) |
| any | `ignored` or another state | not written (`skipped_unjudged`) |
| any other verb | any | not written (`skipped_unknown_verb`) |
| a row with `superseded_at` or a superseding relation | any | not written (`skipped_superseded`) |

An accepted import carries `verdict_by` from Engram's `marked_by_kind`
(`human`, `user`, `owner` or `manual` is `human`; anything else, empty
included, is `agent`), `judged_at` set to the relation's `updated_at` (else
`created_at`), Engram's confidence and its reason. The reason is redacted like
any imported text and cut to 500 bytes; when Engram stored none, the reason is
"Judged in the source store; no reason was stored.", because a verdict always
carries one. `supersedes` always arrives pending: Engram's agent judged it,
but whether one record replaces another changes what the project believes is
current, so a person confirms it with `brain relation judge`. (`brain migrate
--from engram` keeps writing a judged `supersedes` as accepted; that is its
released behaviour.) A pending relation cannot carry a judge, so pending
imports have no `verdict_by`.

An imported relation is not marked as imported. It uses only the verbs,
statuses and fields every engine since 0.18.0 reads
([schema-compat.md](schema-compat.md#imported-relations)), so it looks like any
other relation; the run summary is what says what was imported, and a rerun
recognises its own work by pair, verb and status.

Rules of a run:

- Nothing judged is overwritten. When the source record already has a relation
  to the target, it stays: `kept_existing`, or `already` when it has the same
  verb and status as the import. One narrow exception: an **accepted** import
  replaces the pair's only entry when that entry is an unjudged `relates_to`
  candidate (pending, no `judged_at`, no `verdict_by`: what candidate detection
  writes after a promotion, or an earlier pending import). For the symmetric
  verbs (`relates_to`, `compatible`, `scoped`, `conflicts_with`,
  `not_conflict`) the same kind of candidate in the other direction, on the
  target record, is removed too, so the judged pair does not stay in the
  review queue. Both count as `replaced_pending`. Anything judged in the brain
  (accepted or rejected, any verb) is never touched, and a pending import
  never replaces anything. When Engram holds several rows for one pair,
  judged rows go first, the newest first; the others are `kept_existing`.
- Each record's relation list is rewritten once per run. A record whose
  relations changed while the run was planning fails and is written by the
  next run. Records stay quarantined: no text, status, validity or `reviewed`
  flag changes.
- A protected project (`limits.protected_projects`, `limits.protected_globs`)
  is refused before the store is read, dry run included, unless
  `--allow-protected` is given (same meaning as in `brain promote`).
- `--dry-run` writes nothing and prints the same counts, `replaced_pending`
  included. Without `--dry-run`, `--yes` is required. A second run writes 0.
- Counters: `read`, `written`, `replaced_pending`, `already`, `kept_existing`,
  `unresolved` (an end is not a current record of the project: not promoted
  yet, dismissed, in another project, deleted), `skipped_unjudged`,
  `skipped_orphaned`, `skipped_superseded`, `skipped_unknown_verb`,
  `rejected_invalid` (for example both ends are the same record), `failed`,
  `remaining`, `records_changed`, and the written relations per verb.
  `remaining` counts the planned changes a Ctrl-C did not reach; a Ctrl-C
  while the store is still being read plans nothing, so `remaining` is 0 and
  `read` shows how far the read got. The output is content-free; `--json`
  lists the ids of at most 20 records that failed.
- Exit 0 when nothing failed, 1 when a write failed (run it again), 2 on a
  usage error (unknown connection or project, a source type that cannot
  read relations, a protected project, missing `--yes`, server mode), 130 on
  Ctrl-C (the summary is printed; run the same command again).
- A store without a `memory_relations` table (older Engram) or an export
  without a relations list (export version 0.1.0) reports "keeps no
  relations" and exits 0. A table without `id`, `source_id`, `target_id`,
  `relation` or `judgment_status` is refused. `engram export` (0.2.0) writes
  the relations list; it is read too.
- Limits: 200,000 relations per run; a stored reason is read up to 2,000
  characters. A relation whose Engram verdict changes after it was imported is
  not updated (it is `already` or `kept_existing`); judge it in the brain. Only
  the `engram` source keeps relations; other sources exit 2. CLI only: no MCP
  tool and no local API route.

### qdrant

Reads the points of one Qdrant collection through the REST API (`GET /`,
`GET /collections/<name>`, `POST /collections/<name>/points/scroll` and
`POST /collections/<name>/points`; all are read endpoints). Supported: **Qdrant
REST API 1.x** (the server's reported major version must be 1). Verified on
2026-12-06 against the Qdrant API reference and documentation (scroll,
retrieve, collection info, instance info) and the server's request types; tests
run against a local fake server, not a live Qdrant.

```sh
brain connection add qdrant --id agent-memory --base-url http://localhost:6333 \
  --setting collection=memories --setting textkey=text --project demo
brain connection secret set agent-memory apikey   # only when the server needs one
brain connection run agent-memory
```

| Setting | Meaning |
|---|---|
| `collection` | Required. Collection name (letters, digits, `_`, `.`, `-`). |
| `textkey` | Payload key holding the text (default `text`). |
| `titlekey`, `authorkey`, `urlkey` | Optional payload keys. |
| `labelskey` | Optional payload key holding a string or a list of strings. |
| `createdkey`, `updatedkey` | Optional payload keys holding RFC 3339 or Unix times. |
| `idkey` | Optional payload key holding a stable id used instead of the point id. |
| `vectorname` | Name of the dense vector when the collection uses named vectors. |
| `model`, `normalised` | As for `memory-jsonl`; the metric and dimension come from the collection (`Cosine`, `Dot`, `Euclid`). |
| `apikey` | Secret, optional; sent as the `api-key` header. |

The base URL defaults to `http://localhost:6333`. It must be `https`, or
`http` only for a loopback host; redirects are refused.

- Id: `qdrant:<collection>:<point id>`; an unsigned integer point id is written
  in decimal, a UUID in lower-case hyphenated form. With `idkey` the payload
  value (a string, or an integer written in decimal) replaces the point id.
  **The `idkey` value must be unique in the collection**: within one page only
  the first point of an id is read and the others are counted as duplicates;
  across pages the later point replaces the earlier item.
- Incremental: Qdrant has no change feed, so every run scrolls the whole
  collection again (in pages, at most 5000 points per call, resumable from a
  checkpoint). Unchanged points are stored as unchanged.
- Large answers: a scroll page over the 32 MiB response cap is asked again
  with half as many points, down to one. A single point still over the cap is
  stepped over (only its id and the next offset are read) and counted as too
  long, so it never blocks the import. Vector lookups split the same way; such
  a point gets no vector.
- Vectors: sparse vectors, multivectors and unknown distances give no vector
  space.

### pgvector

Reads one mapped table or view in PostgreSQL with the pgvector extension.
Supported layout: an id column (`smallint`, `integer`, `bigint`, `uuid`,
`text` or `varchar`), a text column (`text` or `varchar`) and optionally a
`vector(N)` column. The source reads the table's column types first and
refuses any other type. Verified on 2026-12-06 against the pgvector
documentation (the `vector(N)` type and its text form); the default tests run
on an in-memory fake, and a real-database test runs only when
`BRAIN_TEST_DATABASE_URL` is set.

```sh
brain connection add pgvector --id pg-memory --project demo \
  --setting host=db.example.test --setting database=app --setting user=brain_ro \
  --setting table=memories --setting idcolumn=id --setting textcolumn=body \
  --setting updatedcolumn=updated_at --setting vectorcolumn=embedding
brain connection secret set pg-memory password
```

| Setting | Meaning |
|---|---|
| `host`, `port`, `database`, `user` | Required except `port` (default 5432). Use a role that can only read this table. |
| `password` | Secret, required. |
| `sslmode` | `verify-full` (default and recommended for a remote host), `verify-ca`, `require` (encrypts but does not verify the server) or `disable` (only for a loopback host such as `localhost`; refused otherwise). |
| `schema`, `table` | Table or view; schema default `public`. |
| `idcolumn`, `textcolumn` | Required. |
| `titlecolumn`, `authorcolumn`, `urlcolumn` | Optional `text`/`varchar` columns. |
| `labelscolumn` | Optional `text[]`, `varchar[]` or a `jsonb` array of strings. |
| `createdcolumn`, `updatedcolumn` | Optional `timestamptz` or `timestamp` (read as UTC). |
| `vectorcolumn` | Optional `vector(N)` column. |
| `metric`, `model`, `normalised` | `cosine` (default), `dot` or `l2`; as for `memory-jsonl`. |

Names are plain identifiers (letters, digits, `_`, at most 63 bytes) and are
folded to lower case like unquoted SQL names. Every query names its columns,
quotes identifiers and passes values as parameters; there is no free `WHERE`.
Each statement runs in a read-only transaction with a 30-second timeout.

- Id: `pgvector:<schema>.<table>:<id>`. Rows whose id is longer than 1 KiB
  in its text form are skipped by the query itself (they are not counted).
- Incremental with `updatedcolumn`: a run reads rows in order of the updated
  time, then the id. The next run starts **5 minutes before** the highest
  updated time the previous run read, and always reads rows whose updated
  time is NULL. So a row updated in the same instant as the last one read, or
  committed a little late, is not lost; the rows in that window are read
  again and stored as unchanged. The column must only grow and be set by the
  writer on every change (for example `now()` in the update); a time moved
  backwards by more than the window is not seen.
- Without `updatedcolumn` every run reads the whole table again; unchanged
  rows are stored as unchanged.
- Vectors: `halfvec`, `sparsevec`, `bit` and a `vector` without a dimension
  give no vector space.

### mem0

Reads the memories [mem0](https://github.com/mem0ai/mem0) writes to a Qdrant
collection, a pgvector table or a local Chroma store, with mem0's payload
mapping. Set `store` to `qdrant`, `pgvector` or `chroma`; the other settings
are those of that store, without the mapping.

What was verified, on 2026-12-06 against the mem0 repository (main branch; the
package version was not pinned): mem0 keeps one row per memory with a UUID id,
the vector, and a payload with `data` (the text), `created_at` and
`updated_at` (ISO 8601) and the scope keys `user_id`, `agent_id`, `run_id`
(`mem0/memory/main.py`, `mem0/vector_stores/qdrant.py`,
`mem0/vector_stores/pgvector.py`). For Chroma, `mem0/vector_stores/chroma.py`
inserts with `collection.add(ids, embeddings, metadatas=payloads)` and no
documents, so the payload above is stored as Chroma metadata, text under
`data`; `mem0/configs/vector_stores/chroma.py` gives the default
`collection_name` `mem0`. Tests run on fixture stores built in the test, not on
a store written by mem0 itself.

```sh
brain connection add mem0 --id mem0-memory --base-url http://localhost:6333 \
  --setting store=qdrant --setting collection=mem0 --project demo
brain connection add mem0 --id mem0-local \
  --setting store=chroma --setting path='/absolute/path/chroma-data' --project demo
```

| Setting | Meaning |
|---|---|
| `store` | Required: `qdrant`, `pgvector` or `chroma`. |
| `collection` | mem0's `collection_name`: the Qdrant or Chroma collection or the PostgreSQL table (default `mem0`). |
| `path` | `chroma` only, required: the Chroma persistence directory, as for `chroma`. |
| `idkey` | `qdrant` only, advanced (see [qdrant](#qdrant)). |
| `host`, `port`, `database`, `user`, `sslmode`, `schema` | `pgvector` only, as for pgvector. |
| `metric` | `pgvector` only (default `cosine`, as mem0 indexes). |
| `model`, `normalised` | The embedding model mem0 was configured with (Qdrant and pgvector). |
| `apikey` / `password` | Secrets of the chosen store. |

- Text from `data`; times from `created_at`/`updated_at`; labels
  `user:<user_id>`, `agent:<agent_id>`, `run:<run_id>`. Title, author and URL
  are not mapped; other payload keys are ignored. `data` must be a JSON
  string: a number, boolean, object or array there is counted as missing
  text, never imported as text. A time or scope key of an unexpected JSON
  type is ignored.
- Id: `mem0:<collection>:<id>` over Qdrant and Chroma,
  `mem0:<schema>.<table>:<id>` over pgvector.
- Incremental: over Qdrant and pgvector every run reads the whole collection or
  table again (mem0's update time lives inside the payload, so there is no
  keyset on it). Over Chroma the `seq_id` rule of `chroma` applies.
- Over Chroma: the layout rules, limits and side-file rules of `chroma` apply.
  A store whose first 20 records (in `seq_id` order) carry no `data` key is
  refused as an unknown layout; the error names the key and the supported
  Chroma migrations. Chroma's own document (`chroma:document`) is not read.
  No vectors: the sidecar embeds these memories itself.

## From raw items to records

```sh
brain digest --source old-memory --all                   # preview, writes nothing
brain digest --source old-memory --all --write           # persist proposals
brain review --project demo                              # pending candidates
brain promote <proposal-id> --yes                        # local-only source needs --yes
brain promote <proposal-id> --dismiss
```

The digest has one rule for memory items (`--rule memory`):

- A text shorter than 40 runes is not proposed and is counted as `too short`.
- A text that both states a choice and gives a reason becomes a `decision`
  candidate (confidence 0.6). The markers are matched as whole words in English
  and Russian, for example "we decided", "we chose", "opted for", "решили",
  "выбрали" with "because", "so that", "потому что", "чтобы". When unsure, it is
  a `note`.
- Everything else becomes a `note` candidate (confidence 0.5). A promoted note
  has exactly the memory text as its body; a decision keeps the text as its
  context.

The digest window (default 30 days) applies to the memory's own dates
(`updated_at`, else `created_at`, else the time it was imported), so a store of
older memories needs `--all`. Other item kinds keep their rules and are never
deduplicated by the digest.

`--all` without `--limit` scans every stored item of the connection. Without
`--all` one run scans at most 500 stored items, and an explicit `--limit N`
scans at most N; the next run starts again from the first item, so a capped
run never reaches the rest (a truncated `--write` run says so on stderr).
Check that the digest prints `truncated: false`, then
`brain unify verify --source <connection> --expect-stage proposed`.

### Deduplication

Before proposing, each memory candidate is compared with the project's current
notes, decisions, attempts and handoffs. The checks run in this order; the
first that matches wins.

1. **Exact.** Same normalised title and text as a record (the normalisation of
   the write-time duplicate check): not proposed, counted as `duplicates`.
2. **Already imported.** <a id="already-imported"></a>The item's external id
   (and, for `engram` items, the legacy form `engram:<sync id>` written by
   `brain migrate --from engram`) is looked up in the identity map of the
   search index, across every project, then in the trash of every project
   (`source.external_id` or one of its origins). This catches a memory whose
   text was edited after import. The first match wins:
   - a live record of the digest's project carries it: not proposed, counted
     as `duplicates`;
   - only live records of other projects carry it: not proposed, counted as
     `imported elsewhere` (`imported_elsewhere` in `--json`);
   - only trashed records carry it (trashed by hand, archived, or absorbed by
     a merge whose survivor was removed later; a merge keeps the union of the
     ids on its survivor): not proposed, counted as `removed earlier`
     (`removed_earlier`), unless `--propose-removed` is given. A memory whose
     pending or stale proposal already exists (for example one reopened by
     `brain promote --source <c> --reopen` after a rollback) is still
     proposed, so the documented rollback and redo keep working.

   Only counters leave the digest: never the other project, its records or
   their text. The identity map must be usable: without a search index, with
   an index that was never built, or with one older than the data directory
   (its git HEAD moved since the last reindex for any reason other than
   `brain sync` of this engine, including a sync by an older engine), the
   digest, `brain unify report`, `brain unify verify` and the promotion of
   memory proposals stop with exit 1 and
   `the identity map cannot recognise memories imported earlier: …; run brain
   index --rebuild`. A pending index repair (`index/dirty`) is completed
   first, as a search would (so verify can write under `index/`). They never
   build the index themselves.

   Promotion checks the identity again under the proposal lock: a memory
   proposal whose memory a live record of another project carries by then
   (two connections over one store, mapped to different projects) is not
   written. `brain promote <id>` refuses it (`--allow-duplicate` writes it
   anyway); bulk promotion counts it as `skipped_imported_elsewhere`.
3. **Near duplicate by text.** 64-bit simhash within Hamming distance 3, both
   texts at least 8 words: proposed with the marker
   `near_duplicate_of: <record id>` and counted as `near duplicates`.
4. **Near duplicate by vector.** With `embeddings.enabled: true`, a cosine of
   at least 0.92 between the item's stored foreign vector and the vector of a
   record of the project in the sidecar: marked and counted the same way, and
   also in `vector_near_duplicates` (a part of `near duplicates`). Only the
   records the other checks compare with can be named: a superseded,
   rejected or invalidated record, or a deleted one whose vector is still in
   the sidecar, is passed over for the next current record above the
   threshold (of the 5 nearest). Only vectors that already exist are used:
   the item's text is never sent to an embedder for this. The signal is on
   only when the source's space equals the active space or differs only by
   normalisation; with another space, no sidecar, no foreign vector, or any
   error reading vectors, it is off and the digest says why
   (`vector signal: off (...)`, `vector_signal` in `--json`). Each lookup
   scans the project's vectors, so one digest run makes at most 2,000
   lookups and spends at most 20 seconds on them; past either budget the
   signal switches off for the rest of the run with the reason
   `budget exceeded`, and the remaining items get only the other checks.
   Ctrl-C stops the digest.

`brain review` and the digest show "near duplicate of <id>"; merge the text
into that record instead of promoting a second one, or dismiss the candidate.

The counts appear in the digest output and in `--json` as `duplicates`,
`near_duplicates`, `vector_near_duplicates` and `too_short`. Duplicates and
too-short items are not counted as `skipped`; an item whose proposal was
already promoted or dismissed is.

### Provenance and context

A record promoted from a memory candidate is written with `origin: import`,
`trust: stated` and `reviewed: false`, and its `source` names the connection
and the item's external id. Such a record is quarantined: `brain open`,
`brain context` and `brain catchup` leave it out of trusted context and list
it as quarantined, unless `--include-unreviewed` is passed. Mark it reviewed
with `brain record review <id>` once you have checked it. Records promoted
from other connectors keep `origin: connector` and `reviewed: true`.

### Bulk promotion and review

A store of a few thousand memories gives a few thousand proposals. Two
commands handle them per connection instead of per id:

```sh
brain promote --source old-memory --dry-run              # counts only, writes nothing
brain promote --source old-memory --yes                  # promote the pending proposals
brain record review --source old-memory --dry-run        # counts only
brain record review --source old-memory --yes            # clear the quarantine
```

`brain promote --source <connection>` is for memory connections only: a
connection whose provider does not read a memory store (GitHub, mail and the
other connectors) is refused with exit 2, because only a memory proposal keeps
the import quarantine. It takes the pending proposals of that connection in
one project (`--project`, or the one project that holds them; several projects
are an error) in proposal id order. Every proposal goes through the same steps
as `brain promote <id>`: the same lock, the same duplicate check, the same
provenance (`origin: import`, the connection and the external id in `source`)
and the same quarantine. Decisions keep the default status `proposed`. Nothing
is marked reviewed. A protected project refuses the whole run (exit 2) unless
`--allow-protected` is given.

Every rule is decided on the proposal as read again under its lock, so a
change another writer made after the listing counts. A proposal is skipped and
counted, never promoted, when (the first match wins, in this order):

| Count | Reason |
|---|---|
| `skipped_gone` | it was deleted after the run listed it |
| `skipped_locked` | another writer promoted or dismissed it while the run waited for its lock |
| `skipped_rule` | another digest rule made it (not the memory rule) |
| `skipped_kind` | its kind is not `--kind` (note, decision or attempt) |
| `skipped_low_confidence` | its confidence is below `--min-confidence` |
| `skipped_snoozed` | it is snoozed |
| `skipped_stale` | it is stale, or its connection or source item is gone |
| `skipped_near_duplicate` | it is marked `near_duplicate_of` (pass `--include-near-duplicates` to promote it) |
| `skipped_duplicate` | at write time, a record of the same kind already holds the same text (`brain promote <id> --allow-duplicate` is the single override) |

A proposal whose record already exists (an earlier run stopped between the
record and the proposal status) is repaired and counted as `promoted`. Any
other error is counted as `failed` with a reason class and the run goes on:

| Reason | Meaning |
|---|---|
| `lock` | the proposal lock could not be taken in time |
| `read` | the proposal could not be read again under its lock |
| `protected` | the record path is protected (`limits.protected_globs`) |
| `limit` | the record exceeds a size cap (`limits.max_*`) |
| `validation` | the record is not valid |
| `conflict` | another conflict, for example no free record id |
| `status` | the record was written but the proposal could not be marked promoted; a rerun repairs it |
| `write` | any other write error. The record may exist with a later step (index, journal) failed; a rerun finds it by its proposal id and repairs the proposal instead of writing it again |

The summary reports `selected`, `promoted`, every `skipped_*` count, `failed`,
`remaining` and `dry_run`. `--json` uses the `{"schema":1,"data":...}`
envelope and adds `interrupted`, up to 1,000 promoted `record_ids`
(`record_ids_truncated` says when there were more) and up to 1,000
`failures` (`{id, reason}`, with `failures_truncated`). With nothing selected
the text output is one line. Exit codes: 0 when nothing failed, 1 when any
proposal failed, 2 for a usage error, an unknown or non-memory connection, an
unknown or protected project or server mode, 130 when interrupted.

`--limit N` promotes at most N proposals and reports the rest as `remaining`.
Ctrl-C stops between two proposals, prints the summary with
`interrupted: true` and exits 130. Promoted proposals are final, so running
the same command again continues where the last run stopped; a run with
nothing left promotes 0. `--yes` is required without `--dry-run`; it also
confirms a local-only source.

`--dry-run` writes no record, no proposal status and no lock file (a pending
index repair is completed first and writes under `index/`) and predicts the
real run: the same skip rules, the record-first repair,
the write-time refusals (protection, record validation, size caps) and exact
duplicates, including duplicates inside the run itself. It reads the
proposals as listed, so a change another writer makes between the dry run and
the real run is not foreseen.

`brain record review --source <connection>` marks reviewed every unreviewed
record of the project (`--project`, default the current one) whose primary
origin is that connection, through the same step as `brain record review <id>`:
the same reviewer and the same journal line. It accepts any existing
connection (an unknown one exits 2); records whose primary origin is another
connection are never touched, even when they list this connection among
their further origins. It reports `selected`, `reviewed`, `already_reviewed`,
`skipped_malformed`, `failed` and `remaining`, takes `--limit`, `--dry-run`
and `--json`, and needs `--yes` to write. A quarantined record whose origin is
malformed cannot be fixed by a review; it is counted as `skipped_malformed`
and stays quarantined until a hand edit. Failure reasons are `write` and
`journal` (the review is stored, its journal line is missing). Exit codes are
those of bulk promotion; server mode exits 2.

Recommended order for one store:

1. `brain unify verify --source <connection>`: the store was read completely (see
   [Verifying an import](#verifying-an-import)).
2. `brain promote --source <connection> --dry-run`, then `--yes`.
3. Sample the promoted records: `brain unify verify --source <connection> --sample 20`, then read
   a few with `brain record show <id> --project <project>`.
4. `brain record review --source <connection> --yes` once the sample is right.

`--dismiss-duplicates` (with `--source` only) dismisses, under the same
per-proposal lock, every proposal whose promotion is refused as an exact
duplicate, storing `duplicate of <kind> <record id>` as the reason on the
proposal; a dry run counts them as `would_dismiss_duplicates`, `--json` as
`dismissed_duplicates` (a part of `skipped_duplicate`), and a rerun finds
nothing left to dismiss. It also dismisses the `skipped_imported_elsewhere`
proposals, with the reason `imported elsewhere` (`dismissed_imported_elsewhere`,
`would_dismiss_imported_elsewhere` in a dry run); the reason names no project
or record.

Time, one measurement on one workstation through the CLI: bulk promotion about
1 s per record, slower in a project of several thousand records (each write
lists the project's records); bulk review about 0.2 s per record; relations
about a minute per thousand. Use `--limit` to split a large store into several
runs.

Neither command exists as an MCP tool or a local API route: both are
decisions a person takes.

## Vectors

A store's vector is not stored with the item, and a connector run never reads
it and never creates a vector index. When `model` is set, a source that can
read vectors (`memory-jsonl`, `sqlite-vec`, `qdrant`, `pgvector`, `mem0` over
Qdrant or pgvector) reports the vector space (the model, the metric and the
dimension shared by every usable vector) and returns stored vectors on
request. Only the embedding sidecar asks, and only with
`embeddings.enabled: true`:

- `brain index --vectors` takes the vector of a promoted memory when the spaces
  are equal (or differ only by normalisation) and stores it with origin
  `foreign:<connection>`; otherwise it embeds the text locally (origin
  `embedded`). A quarantined record is never embedded: its text is held until
  you review it.
- The digest's vector signal reads the same foreign vectors (see
  [Deduplication](#deduplication)).

Vectors of mixed dimensions, non-finite values or values that overflow 32-bit
floats are not usable. See [embeddings.md](embeddings.md).

## The unify report

```sh
brain unify report                       # every memory connection
brain unify report --source old-memory   # one connection
brain unify report --project demo --json
```

Read-only: the digest runs as a dry run, nothing is written, and the sidecar is
only read (never created). Without `--source` it covers every connection whose
source emits memory items; an unknown connection, or one whose source does not
read memory, is an error.

| Column | Meaning |
|---|---|
| `READ`, `TOMB` | Raw items of the connection, live and tombstoned. |
| `DUP`, `ELSEWHERE`, `REMOVED`, `SHORT`, `SKIP`, `WOULD` | A dry run of the memory digest over every live item: duplicates (exact, or a live record of the project carries the memory), imported elsewhere (only live records of other projects carry it), removed earlier (only trashed records carry it), too short, skipped (proposal already promoted or dismissed; other project; a stale proposal counts in `WOULD` and `PENDING`), and what a digest would hold as proposals. `READ` = `DUP` + `ELSEWHERE` + `REMOVED` + `SHORT` + `SKIP` + `WOULD`; `WOULD+` means the dry run hit its limit. |
| `NEAR (VEC)` | The part of `WOULD` marked as near duplicates, and of them those found by vector. |
| `PENDING`, `PROMOTED`, `DISMISSED`, `STALE` | Stored proposals of the connection by status. |
| details: `stage` | `incomplete` (some memory to propose has no proposal, or the dry run hit its limit), `proposed` (every one has a proposal, some stored proposals are pending or stale) or `promoted` (none is pending or stale). `brain unify verify --expect-stage` uses the same definition. |
| details: `overlap` | The same dry run by where each memory already is: live in the project (`DUP`), live in other projects (`ELSEWHERE`), only in the trash (`REMOVED`), new (`WOULD`), too short (`SHORT`), skipped (`SKIP`); the six add up to `READ` and `new` always equals `WOULD`. `--max-new N` exits 1 when `new` (over all listed connections) is above N, or when a listed connection has a problem (its digest did not run). |
| `REUSED`, `RE-EMB`, `NOT-EMB` | For the records of the project whose source is the connection (and whose kind is embedded): the current vector came from the store (`foreign:<connection>`), was embedded locally, or does not exist yet. |

Below the table, one line per connection gives the last run (time, status,
seen, new or changed, deleted), the vector signal, and the source's space now
compared with the active space (`equal`, `normalised`, `different`, `unknown`
or `error`). With `--json` the same data uses snake_case keys
(`items.live`, `digest.vector_near_duplicates`, `vectors.re_embedded`, ...).

- **Embeddings off**, or the active space not yet known (no `embeddings.dim`,
  and nothing, or more than one space, of the model in the sidecar): the
  vector columns say `off` with the reason, and no sidecar file is created.
- **Space read once.** With vectors on, each source is asked for its space
  once per connection; the vector columns and the digest's vector signal
  share the answer.
- **Project.** `--project` sets the project of the dry run and the proposals;
  an unknown id or alias is an error (exit 2). Without it, the project is
  resolved per connection as for `brain digest --source`; a connection whose
  project cannot be resolved is listed with its items and last run and the
  reason the digest part did not run. Ctrl-C stops the report.
- **Server mode.** The raw zone and the proposals live in the data directory
  of a local or git brain, so the report refuses server mode (as `brain digest
  --source` does).

## Verifying an import

```sh
brain connection run old-memory                       # a second run that changes nothing
brain unify verify --source old-memory                # checks A-C
brain unify verify --source old-memory --sample 20    # also compare 20 promoted records
brain unify verify --source old-memory --fingerprint  # print the store's fingerprint
brain unify verify --source old-memory --expect-fingerprint <hex> --json
```

`brain unify verify` answers one question for one memory connection: was the
store read completely, and did nothing change on the way to records? It is
read-only like the report: the digest is a dry run, the store is opened the
same way a run opens it, and nothing in the data directory or next to the
store is written. The runbook [migrate-rag.md](migrate-rag.md#reading-the-results)
says what to do when a check fails. Command tests run every mode (checks, `--sample`,
`--fingerprint`, `--expect-fingerprint`, `--expect-stage`) and compare a hash of every file and
directory name and every file's bytes before and after, for the data
directory and for the store's directory: over a `memory-jsonl` store, over an
`engram` SQLite store, and with embeddings enabled against a local test
embedder (the vector sidecar is not created). Other sources and real
embedding providers were not tested this way.

| Check | Passes when | Not applicable when |
|---|---|---|
| `digest_reconciles` | The digest dry run accounts for every live item: scanned = duplicates + imported elsewhere + removed earlier + too short + skipped + would propose (new, updated or unchanged proposals). The digest counts every item into exactly one of these, so this is an invariant check: it can only fail when the dry run stopped at its limit. It also reports `not_proposed` (would be proposed, no proposal yet) and `pending` (the stored pending and stale proposals of the connection in the project; promoted and dismissed ones count as skipped) and names them in the detail when above 0, without failing on them. | Never. |
| `source_count` | The store's own count of live memories minus the live raw items equals the skips: what the source reports as skipped plus what the host skipped on its runs (see below), exactly. Equal totals with unexplained skips fail, because a skip can hide a raw item no store row backs. When the source reports deletes, its tombstone count must also equal the raw zone's. | The source cannot count its store. A store part that a run skips whole (see the table) fails instead. |
| `last_run_clean` | The newest run of the connection finished ok, was not cut short, and stored no new, changed or deleted memory. After the first import this needs one more `brain connection run`. | Never. |
| `sample_matches` | With `--sample N`: N promoted notes, decisions and attempts of the connection, chosen by `--seed` (default 1), still hold the text promote derives from their raw item today, for the kind they were promoted as (a note's body, a decision's context, an attempt's hypothesis, result and reason), after Markdown normalisation. A record whose raw item was deleted counts as `missing_item`; a record promote's mapping cannot rebuild counts as `not_comparable`. Fails on any mismatch, and when no sampled record could be compared. | `--sample` not given. |
| `fingerprint` | With `--expect-fingerprint`: the store's fingerprint equals the given one. A store in use fails this check and the other checks still run. | The flag not given. |
| `stage` | With `--expect-stage proposed`: `not_proposed` is 0. With `--expect-stage promoted`: `not_proposed` and `pending` are 0. Fails when the dry run stopped at its limit. Any other value is a usage error (exit 2). `pending` counts the stored pending and stale proposals of the connection in the project (`PENDING` + `STALE` of `unify report`, which prints the same stage), so a pending proposal whose memory is now an exact duplicate keeps the stage at `proposed` until it is dismissed (`brain promote --source <c> --dismiss-duplicates --yes`). The check is per project: with a `--project` the connection's memories do not belong to, every item is skipped and the stage passes with nothing proposed, so the stage check alone does not prove that records exist. The M4 gate therefore keeps report `PENDING` 0 and runs `--expect-stage promoted` together with `--sample` and `source_count`, and the project printed by verify must be the one being migrated. | The flag not given. |

**Host skips.** The host refuses some items a source emits (ingest policy,
item validation) and records the number per run. For a source that resumes
from checkpoints, a refused item is not read again until it changes, so the
skips of every recorded run of the connection add up. For a source that reads
the whole store on every run (`qdrant`; `sqlite-vec`, `pgvector` and `engram`
without a change column), only the newest run counts. Limits: up to 500 runs
of the provider are read; when there are more, a difference the skips do not
explain says the run history is incomplete. Run records are never pruned by
the engine, but a removed run file or a deleted checkpoint (which makes the
next run read everything again) is not visible, and an item refused once and
accepted after it changed is counted in both runs. All of these make the
check fail, never pass wrongly.

Exit 0 when every check passes or does not apply, 1 when one fails, 2 on a
usage error: no `--source`, an unknown connection or project, a connection
whose source does not read memory, `--fingerprint` together with `--sample` or
`--expect-fingerprint`, a malformed fingerprint, a fingerprint asked of a
network store, or server mode. `--fingerprint` on a store in use exits 1 with
a message. Details say what differs in numbers; they never quote memory text
or error messages, and name at most the base name of a skipped store file.
With `--json` each check has `id`, `status` (`pass`, `fail`,
`not_applicable`), `numbers`, `detail` and, for a failed sample,
`mismatched_records`: the ids of the records, shown so they can be opened. A
record id carries a slug of the record's title.

The fingerprint is a SHA-256 over the store's files: their names, sizes and
contents, in name order. A name is the file's base name (`claude-memory`:
`<directory base name>/<file name>`), so the store hashes the same when it is
copied to another directory. It changes when a file is added, renamed, edited
or appended to. Take it before the import and compare it after: the store was
not touched. A SQLite store is hashed as its main file only; when a `-wal` or
`-shm` file or a non-empty `-journal` file exists, the store is in use and
the fingerprint is refused, because the main file alone is not the whole
database then. Close the tool that owns the store first.

| Source | Count | Fingerprint |
|---|---|---|
| `memory-jsonl` | Yes. The last line of an id wins; rejected lines count as skipped; tombstones are counted. A file a run skips whole (over 1 GiB, or a symlink or non-regular entry with a `.jsonl` or `.ndjson` name in a configured directory) fails the check. | Yes, the configured files. |
| `chroma` | Yes, every collection, with the same skip rules as a run. | Yes, `chroma.sqlite3` only. |
| `sqlite-vec` | Yes, with the same skip rules as a run. | Yes, the database file. |
| `claude-memory` | Yes, one per memory file a run would consider; a symlink or other non-regular `.md` entry counts as skipped. | Yes, every regular `.md` file including `MEMORY.md`. |
| `engram` | Yes, live and deleted observations. | Yes, the database or the export file. |
| `qdrant` | Yes, the exact point count of the collection. Qdrant cannot tell which points a run would skip, so only host skips can explain a difference. | No, a network store. |
| `pgvector` | Yes, one `count(*)` in the read-only session. The skip count is a lower bound: a run also trims Unicode spaces that SQL does not, so such rows fail the check. | No, a network store. |
| `mem0` | As the store it wraps. | Over a Chroma store only. |

## Limits and what was not verified

- Deletes are detected only by `memory-jsonl` (tombstone lines) and `engram`
  (`deleted_at`).
- `qdrant`, `pgvector` and `mem0` were not run against a live Qdrant or
  PostgreSQL in this release cycle; the default tests use local fakes. The
  pgvector integration test runs when `BRAIN_TEST_DATABASE_URL` points at a
  database with the `vector` extension.
- The Chroma layout was checked against Chroma's source, and mem0's layout
  against mem0's source; neither was checked against a store written by a
  released Chroma or mem0 build, and the mapping from Chroma migrations to
  release numbers was not verified.
- The unify report does not show per-run read statistics of a source (skipped
  lines, invalid rows, bad ids): they are not stored after the run. "Reused" counts current vectors, so a vector replaced after a
  model change is no longer counted as reused.
- The vector dedup signal finds the nearest records by a full scan of the
  project's vectors for each item, so it is bounded per digest run (2,000
  lookups, 20 seconds). On a large store or sidecar the later items of a run
  get only the text checks (`vector signal: off (budget exceeded)`).
