# Importing foreign memory

LV24 Brain can pull memories kept by other tools (vector stores, agent memory
layers, notes dumped by a script) into its raw zone and turn them into curated
records through the ordinary review path. Engine 0.32 ships the first memory
source, `memory-jsonl`: a JSON Lines file that anything able to dump its memory
can write. Further sources (Chroma, Qdrant, pgvector, sqlite-vec, mem0,
agent memory folders) follow the same path and are documented here when they
land.

Imported memory is untrusted text. It stays in the raw zone until you promote
it, and a promoted import is a quarantined record until you review it.

| Source | Reads | Changes | Deletes | Vectors |
|---|---|---|---|---|
| `memory-jsonl` | JSON Lines files | appended lines | tombstone lines | yes, with `model` |
| [`chroma`](#chroma) | a Chroma persistence directory (`chroma.sqlite3`) | by `seq_id` | no | no (re-embedded) |
| [`sqlite-vec`](#sqlite-vec) | a mapped table of a SQLite file | by `updatedcolumn`, else full pass | no | yes, with `model` |
| [`claude-memory`](#claude-memory) | agent memory directories (`MEMORY.md` + one file per memory) | by file size and time | no | no |
| [`engram`](#engram) | an Engram SQLite database or JSON export | by `updated_at`, else full pass | `deleted_at` | no |

Every store source opens its store read-only and never writes next to it. A
SQLite store that has a `-wal`, `-shm` or non-empty `-journal` file beside it
is in use (or was not closed cleanly) and is refused: close the program that
owns it, or copy the database together with its side files to another folder
and point the connection at the copy. An empty `-journal` (what
`journal_mode=TRUNCATE` leaves after every commit) is accepted. A store kept
in `journal_mode=PERSIST` (its journal stays non-empty) or one whose program
keeps the `-wal` file after closing must always be copied first. A store that
gets side files while a batch is being read fails that batch; nothing from it
is emitted and the next run retries.

Ids and change values (record ids, `updatedcolumn` values, Engram times)
longer than 1 KiB are never written into a checkpoint: such rows are skipped and counted
as bad ids, so one hostile row cannot block a connection.

Re-reading a store from the start: the CLI has no command that clears the
checkpoint of one connection. Removing the connection keeps its checkpoints;
`brain connection remove` prints how to purge them (delete the connection's
folder under the data directory and rebuild the index), which also drops its
retained items. Adding the store again under a new connection id also reads
it in full.

## The memory-jsonl format (layout v1)

One JSON object per line, UTF-8, `\n` or `\r\n` line ends, an optional BOM at
the start of the file. Files ending in `.jsonl` or `.ndjson` are read.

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

Mapping to a raw item:

- `Ref.ExternalID` is `memory-jsonl:<collection>:<id>`. The collection is the
  file's base name without its extension, lower-cased and sanitised, followed
  by 8 hex digits of a hash of the file's absolute path (`Team Notes.jsonl`
  becomes `team-notes-1a2b3c4d`). It depends only on that file's path, so
  adding other files never changes it. Moving or renaming a file makes it a
  new collection: its memories are imported again under new ids, and the old
  items stay until you remove them.
- `Kind` is `memory`; `Title` is the metadata title or the first non-empty
  line of the text, at most 120 runes.
- Secrets in the text are redacted on ingest, and e-mail addresses are hashed
  (the source is marked as carrying personal data).

Skipped lines are counted, never stored: invalid JSON, a missing `id` or
`text`, invalid UTF-8 or NUL bytes, an id that is too long, and lines longer
than 1 MiB. A file larger than 1 GiB is skipped. A file whose first lines are
not memory-jsonl objects is refused with an error that names the file and
the layout ("memory-jsonl v1") instead of being guessed at. The refusal fails
closed: one file with an unknown layout stops the whole connection run until
the file is fixed or removed from `paths` (or from the directory).

## Adding and running the connection

```sh
# One file, one directory, or a comma-separated list of both.
brain connection add memory-jsonl --id old-memory \
  --setting paths='/absolute/path/memories.jsonl' --project demo
brain connection run old-memory
```

Settings:

| Setting | Meaning |
|---|---|
| `paths` | Required. Absolute files or directories; a relative path is refused. A directory is scanned without recursion for `.jsonl` and `.ndjson` files; symbolic links are skipped, and a symbolic link given directly is refused. |
| `model` | Optional. The embedding model that produced the stored vectors. Without it the source reports no vector space. |
| `metric` | Optional, `cosine` (default), `dot` or `l2`. |
| `normalised` | Optional, `true` or `false`. |

The connection is local-only by default: its raw items never leave this
machine unless you change its publish policy.

### Incremental reads

Each file keeps its own checkpoint: the byte offset read so far, the file size
and modification time, and hashes of the first and last 4 KiB before the
offset.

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

## Network memory stores: common rules

The `qdrant`, `pgvector` and `mem0` sources read a store over the network.
They only read: no write, delete, index or collection call is ever sent, and
PostgreSQL sessions are verified read-only. Each connection is local-only by
default and marked as carrying personal data.

- Secrets (`apikey`, `password`) never go in settings: a secret in settings is
  refused. Store them with `brain connection secret set <id> <field>`. They are
  never written to logs, errors or checkpoints.
- `Kind` is `memory`; the title is the mapped title or the first non-empty
  line of the text (at most 120 runes); labels are at most 32; a URL must be
  `http` or `https`.
- A point or row without usable text (missing, blank, invalid UTF-8, NUL, or
  longer than 1 MiB) is skipped and counted, never stored. A store whose first
  5 points or rows of a pass carry no text in the mapped place is refused with
  an error naming the supported layout instead of being guessed at.
- **Deletes are not detected.** A point or row removed from the store stops
  being read, but its raw item stays until you remove it.
- Ids are used as stored: an id with leading or trailing whitespace is
  skipped and counted as a bad id, never trimmed.
- Vectors are never stored in items. With `model` set, the source reports the
  vector space and hands stored vectors to the embedding sidecar on request, as
  for `memory-jsonl` (see [Vectors](#vectors)).
- **Verification limit.** These sources were not run against a live Qdrant or
  PostgreSQL in this release cycle; the default tests use local fakes. The
  pgvector integration test runs when `BRAIN_TEST_DATABASE_URL` points at a
  database with the `vector` extension.

## Qdrant (`qdrant`)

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

## PostgreSQL pgvector (`pgvector`)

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

## mem0 (`mem0`)

Reads the memories [mem0](https://github.com/mem0ai/mem0) writes to a Qdrant
collection or a pgvector table, with mem0's payload mapping. Set `store` to
`qdrant` or `pgvector`; the other settings are those of that store, without the
mapping. Verified on 2026-12-06 against the mem0 repository (main branch; the
package version was not pinned): mem0 keeps one row per memory with a UUID id,
the vector, and a payload with `data` (the text), `created_at` and
`updated_at` (ISO 8601) and the scope keys `user_id`, `agent_id`, `run_id`.
`store: chroma` is not available yet in this source; mem0 data kept in Chroma
cannot be read through `mem0` in this release.

```sh
brain connection add mem0 --id mem0-memory --base-url http://localhost:6333 \
  --setting store=qdrant --setting collection=mem0 --project demo
```

| Setting | Meaning |
|---|---|
| `store` | Required: `qdrant` or `pgvector`. |
| `collection` | mem0's `collection_name`: the Qdrant collection or the PostgreSQL table (default `mem0`). |
| `idkey` | `qdrant` only, advanced (see Qdrant). |
| `host`, `port`, `database`, `user`, `sslmode`, `schema` | `pgvector` only, as for pgvector. |
| `metric` | `pgvector` only (default `cosine`, as mem0 indexes). |
| `model`, `normalised` | The embedding model mem0 was configured with. |
| `apikey` / `password` | Secrets of the chosen store. |

- Text from `data`; times from `created_at`/`updated_at`; labels
  `user:<user_id>`, `agent:<agent_id>`, `run:<run_id>`. Title, author and URL
  are not mapped; other payload keys are ignored. `data` must be a JSON
  string: a number, boolean, object or array there is counted as missing
  text, never imported as text. A time or scope key of an unexpected JSON
  type is ignored.
- Id: `mem0:<collection>:<id>` over Qdrant and `mem0:<schema>.<table>:<id>`
  over pgvector.
- Incremental: every run reads the whole collection or table again (mem0's
  update time lives inside the payload, so there is no keyset on it).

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

Before proposing, each memory candidate is compared with the project's current
notes, decisions, attempts and handoffs, using the same normalisation as the
write-time duplicate check:

- An exact match (same normalised title and text) is not proposed and is
  counted as `duplicates`.
- A near duplicate (64-bit simhash within Hamming distance 3, both texts at
  least 8 words) is proposed with the marker `near_duplicate_of: <record id>`
  and counted as `near duplicates`. `brain review` and the digest show
  "near duplicate of <id>"; merge the text into that record instead of
  promoting a second one, or dismiss the candidate.

The digest window (default 30 days) applies to the memory's own dates
(`updated_at`, else `created_at`, else the time it was imported), so a store of
older memories needs `--all`.

The counts appear in the digest output and in `--json` as `duplicates`,
`near_duplicates` and `too_short`. Duplicates and too-short items are not
counted as `skipped`. Other item kinds keep their rules and are never
deduplicated by the digest.

## Provenance and context

A record promoted from a memory candidate is written with `origin: import`,
`trust: stated` and `reviewed: false`. Such a record is quarantined: `brain
open`, `brain context` and `brain catchup` leave it out of trusted context and
list it as quarantined, unless `--include-unreviewed` is passed. Mark it
reviewed with `brain record review <id>` once you have checked it. Records
promoted from other connectors keep `origin: connector` and `reviewed: true`.

## Vectors

A line's `vector` is not stored with the item, and a connector run never reads
it and never creates a vector index. When `model` is set, the source reports
the vector space (the model, the metric and the dimension shared by every
usable vector in the files) and returns stored vectors on request. Only the
embedding sidecar asks, and only with `embeddings.enabled: true`: `brain index
--vectors` takes the vector of a promoted memory when the spaces are equal and
embeds the text locally otherwise (see [embeddings.md](embeddings.md)).
Vectors of mixed dimensions, non-finite values or values that overflow 32-bit
floats are not usable.

## chroma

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

## sqlite-vec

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

## claude-memory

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

## engram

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
  skipped and counted. Records imported earlier by `brain migrate --from
  engram` carry `engram:<sync id>`. Plain notes migrated that way are met by
  the digest's exact-duplicate check. Decisions and policies are rebuilt by
  `brain migrate` into structured fields, so their text differs: the source
  can propose them again, and they are then met by the near-duplicate marker
  or by review.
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
  checkpoint is not seen until it changes again (see re-reading a store
  above). Without `updated_at` every run is a full pass. A JSON export is
  always read whole.
- Limits: 500 items and 10,000 rows per batch, content over 1 MiB skipped,
  exports over 256 MiB refused. No vectors.
