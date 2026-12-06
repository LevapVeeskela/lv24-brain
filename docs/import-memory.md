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
