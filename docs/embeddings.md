# Embeddings sidecar

Status: since 0.32.0. The sidecar stores one vector per record. Search reads it only in the opt-in
hybrid mode (`search.hybrid: on`, see [search.md](search.md#hybrid-search)); the memory digest
reads it for the vector duplicate check and `brain unify report` for its vector counts.

The engine stays fully usable without it. Lexical search, writes and every other command never
depend on the sidecar or on the embedding endpoint.

## What is sent where

With `embeddings.enabled: true`, `brain index --vectors` and the background agent send record
text to one OpenAI-compatible endpoint: `POST {base_url}/embeddings` with
`{"model": "<model>", "input": ["...", ...]}`. Nothing else is sent: no `encoding_format`, no
`dimensions`, no user id.

- The text of one record is its title, a newline and its body (for a note, the tags are part of
  the body, as in the search index), cut to 2,000 characters on a character boundary.
- Only records of the configured `kinds` are sent (default: notes, decisions, attempts, handoffs
  and takeaways). Ideas, memos, sessions, dumps and raw items are never sent.
- Takeaways: only accepted ones. Proposed, rejected and retired takeaways (text the reflection
  worker distilled from session excerpts) are never sent. An accepted global takeaway is sent.
- Quarantined records (written unreviewed, for example promoted imports or MCP writes, the same
  rule that keeps them out of `brain context`) are never sent. Such a record may still take a
  foreign vector from its own source store (nothing leaves the machine). Without one it is
  counted as `held` and embedded by the first run after `brain record review`.
- Superseded or invalidated records are sent like any other record of their kind, as the lexical
  index keeps them too; the search that reads the sidecar filters them at query time.
- A loopback `base_url` (`localhost` or a loopback IP literal) keeps the text on this machine: the
  dialler refuses any resolved address outside it and no proxy is used. Any other host is remote
  and refused unless `allow_remote: true`; a remote endpoint must use `https` and a key.
- `brain doctor` names the scheme, host and model text is sent to and marks a remote endpoint
  `REMOTE`. It makes no network call.

Ollama, LM Studio, llama.cpp and a corporate gateway with an OpenAI-compatible `/v1/embeddings`
route all work. Nothing is bundled into the binary.

## Configuration

```yaml
embeddings:
  enabled: false                      # nothing is sent and no file is created while false
  base_url: http://127.0.0.1:11434/v1 # API root; the engine posts to {base_url}/embeddings
  model: multilingual-e5-small        # model name; it also names the vector space
  api_key: $keychain                  # empty, or $keychain for the secret embeddings/api_key
  allow_remote: false                 # a non-loopback base_url is refused unless true
  batch: 32                           # texts per request, 1..256
  kinds: [note, decision, attempt, handoff, takeaway]
  dim: 384                            # optional; without it one probe request learns it
```

`enabled: true` requires `base_url` and `model`. A literal key in `api_key` is refused and never
echoed. The key is the secret `embeddings/api_key`: the environment variable
`BRAIN_SECRET_EMBEDDINGS_API_KEY` or the OS store (`brain secret set embeddings/api_key`, value
from stdin). A loopback endpoint may run without a key.

## `brain index --vectors`

```sh
brain index --vectors                 # embed every pending record
brain index --vectors --limit 200     # at most 200 records in this run
brain index --vectors --dry-run       # counts only: no request, no source read, no file
brain index --vectors --json          # summary as {"schema":1,"data":{...}}
brain index --vectors --retry-failed  # ignore the failure back-off for this run
brain index --rebuild --vectors       # rebuild the lexical index first, then embed
```

A record is pending when the sidecar holds no vector for its document key with the same content
hash in the active space. The content hash is the one of the lexical index projection, so an edit
of title or body makes the record pending again. Each batch is committed before the next one: a
run that stops (Ctrl-C, provider down) resumes where it ended. A progress line per batch goes to
stderr; stdout holds only the summary.

| Field | Meaning |
|---|---|
| `scanned` | records of the configured kinds |
| `already` | records whose vector is current |
| `embedded` | records embedded locally |
| `foreign` | vectors taken from a source store (see below) |
| `re_embedded` | records of a vector source embedded locally (other space, missing or invalid vector, source error) |
| `shortened` | embedded or re-embedded records whose vector was made from a shortened text (see below); the text summary shows it only above 0 |
| `failed` | records the provider refused one by one in this run |
| `held` | quarantined records left without a vector: their text is not sent until review |
| `backing_off` | records skipped because their text failed before (see below) |
| `pruned` | vectors removed because their record is gone or no longer of a configured kind |
| `remaining` | records still without a current vector, held and backing-off ones included; `unknown` (left out of `--json`) when the run stopped before the active space was known, for example a missing key |

A provider that is unreachable or overloaded, a refused credential, a wrong model or path, or a
dimension other than `embeddings.dim` stops the run; the summary is printed with `stopped: <kind>`
and the exit code is 1. A batch the provider refuses (for example an over-long input), answers
unreadably, or answers with HTTP 500 exactly is retried one record at a time, so one bad record
never blocks the rest. Disabled embeddings, server mode, a busy lock or a usage error print no
summary (exit 1, usage errors exit 2).

A single text the provider refuses (any 4xx refusal) or answers with HTTP 500 exactly is sent again
at half its length, cut on a character boundary: 2,000, then 1,000, 500 and 250 characters, at most
three shorter attempts and never below 250 (a text of 251 to 499 characters is cut to 250). Some
runtimes answer this way to an input above the model's window instead of truncating it
(llama.cpp's server answers HTTP 500 above 512 tokens). The first text of a run that is accepted
only after shortening does not change anything else, because one error may be transient. From the
second such text on, every later text of the same run is cut to the shortest accepted length
before it is sent; the next run starts at 2,000 again. Such a record counts as embedded and under
`shortened`. If the 250-character attempt still fails, a refused record is recorded as failed and
the run goes on; an HTTP 500 stops the run as `stopped: unavailable`. No response, a timeout, 408,
429, 502, 503, 504, a refused credential and a wrong configuration are never retried shorter.

A vector made from a shortened text is current: it is not embedded again until the record
changes. To embed every record again at full length (for example after moving to a runtime with a
larger window), delete `index/vectors.db` and run `brain index --vectors` (see
[Delete or rebuild the sidecar](#delete-or-rebuild-the-sidecar)). Changing `embeddings.model`
starts a new space, so every record is embedded again anyway.

A record the provider refused or answered unreadably on its own is recorded in the sidecar and
skipped for one hour after the first failure, doubling per further failure up to one day. An edit
(a new content hash) or `--retry-failed` tries it at once; a success clears the record. `--limit`
applies after skipped and held records, so failing records never block the rest. An unreachable
provider, a refused credential or a wrong configuration is never recorded against a record.
Ctrl-C stops a manual run between batches; committed batches stay.

The background agent (`brain agent`) runs the same pass every 15 minutes, first 3 minutes after
start, at most 500 records per pass, only while embeddings are enabled. It logs counters only. A
manual run and the agent pass share the lock `agent/vectors.lock`; whichever comes second skips
(the agent) or exits with "another embedding run is in progress" (the command). The lock is
separate from the lexical index repair lock, so a long embedding run never delays search.

## Foreign vectors

A record promoted from an imported memory (its primary origin is `source.connection_id` +
`source.external_id`) can take the vector the source store already holds, when that connection's
source implements vector reads (`memory-jsonl`, `sqlite-vec`, `qdrant`, `pgvector`, and `mem0` over
Qdrant or pgvector, each with a `model` setting; `chroma`, `claude-memory`, `engram` and `mem0`
over Chroma read no vectors). The rule is strict
equality of the space: model name byte for byte, dimension, metric and normalisation. One
relaxation: a source that reports `cosine` with `normalised: false` and otherwise equals the active
space is accepted, and its vectors are scaled to unit length on intake.

Any other source space (another model, another dimension, unknown) means the record is embedded
locally and counted under `re_embedded`. A source that fails is reported as a warning and its
records are embedded locally; it never stops the run. The summary lists the space every source
reported (`source <connection>: equal|normalised|different|unknown|error`). The foreign vector
describes the imported text: once the record is edited, its content hash changes and it is
embedded locally.

With embeddings disabled no vector is ever read from a source.

## Vector dedup signal and the unify report

The memory digest (`brain digest --source <connection>`) uses the sidecar as a third duplicate
signal, after the exact check, the identity-map check and the simhash check. For each memory item
it reads the item's foreign vector from the source (in batches of at most 256) and asks the sidecar
for the 5 nearest notes, decisions, attempts or handoffs of the project in the active space and
takes the first that is current (superseded, rejected, invalidated or deleted records whose vector
is still in the sidecar are passed over); a cosine of at least 0.92 marks the proposal
`near_duplicate_of: <record id>` and counts it in
`vector_near_duplicates`, a part of `near_duplicates`. Nothing is embedded and no item text leaves
the machine for this: only vectors that already exist are compared.

The signal is on only with embeddings enabled, the active space known without a request (from
`embeddings.dim`, or the one space of the model already in the sidecar), a vector source for the
connection, and a source space that is equal or differs only by normalisation. Otherwise, and after
any error reading a vector or the sidecar, it is off. Each lookup scans the project's vectors, so a
run makes at most 2,000 lookups in at most 20 seconds; past either budget the signal is off for the
rest of the run (`budget exceeded`). In both cases the digest prints
`vector signal: off (<reason>)` and `vector_signal` in `--json`, and the other checks run as
before. A missing sidecar is not created.

`brain unify report` reads the sidecar for the records of each memory connection (the records of the
configured kinds whose primary origin is the connection) and counts their current vector in the
active space: `reused` (origin `foreign:<connection>`), `re_embedded` (origin `embedded`) or
`not_embedded`. It also shows the space the source reports now and how it compares with the active
space (`equal`, `normalised`, `different`, `unknown`, `error`). With embeddings off or the active
space unknown the vector columns say `off` and the sidecar is not opened. See
[import-memory.md](import-memory.md#the-unify-report).

## Storage and quantisation

`index/vectors.db` is a separate SQLite file next to `index/brain.db`, ignored by the data
repository like the rest of `index/`. It holds the spaces seen and one row per document key and
space: content hash, project, kind, origin (`embedded` or `foreign:<connection>`) and the vector.

Vectors are int8-quantised: one byte per dimension and a per-row scale (largest absolute value /
127). A 384-dimension vector takes 384 bytes; 10,000 records are about 4 MB. The cosine is
computed on the bytes directly. Against the float vectors the cosine moves by less than 0.02 on
random 384-dimension unit vectors, and the ranking of the best match is preserved.

## Delete or rebuild the sidecar

The sidecar is derived data. Delete `index/vectors.db` (and `-wal`, `-shm`) at any time; lexical
search keeps working and the next `brain index --vectors` rebuilds it. A running agent notices a
deleted file and starts a new one; it closes the file after every pass. On Windows an open file
cannot be deleted: stop `brain agent` first.

A damaged file (SQLite reports it corrupt or not a database) or one with another sidecar schema
version is deleted and recreated by the next write run only. `brain doctor` and
`brain index --vectors --dry-run` report it as unreadable and change nothing on disk. A cancelled
run, a busy or locked file and disk errors never delete the sidecar.
`brain index --rebuild` rebuilds only the lexical index; add `--vectors` to fill the sidecar too.
Switching `model` keeps the old space in the file until it is deleted; the new space is filled on
the next run.

## Limits

- Brute-force search over one space: fine up to about 200,000 vectors, then revisited.
- 1 to 256 texts per request; 8,192 dimensions at most; one request per batch, no retry inside a
  batch except the one-by-one retry of a refused, unreadable or HTTP 500 batch and the shorter
  attempts of one text.
- A response is read up to (texts x 8,192 x 26 bytes + 64 KiB), so 6.9 MB for a batch of 32.
- Server mode has no sidecar and no `brain index --vectors`.
- Up to 2,000 runes are sent for a record (title, newline, body). A text refused with a 4xx answer
  or with HTTP 500 exactly is retried at most three times at half the length, never below 250
  runes, so a provider that refuses a long text costs up to four requests for that record in a
  run. Text beyond the accepted length is not part of the vector. A provider that answers HTTP 500
  to everything costs at most four extra requests (the first record of the failed batch, sent alone
  at up to four lengths) before the run stops as before.
- A record the server still refuses at 250 runes gets no vector. With a 4xx refusal it is recorded
  as failed, backs off and the run goes on. With HTTP 500 the run stops and no back-off is stored
  for the record, so every later run tries it again and stops at it, until the record is
  shortened or the model is changed.
