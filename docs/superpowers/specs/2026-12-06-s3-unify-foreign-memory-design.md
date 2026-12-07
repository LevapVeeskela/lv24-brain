# S3 — Unify: import from other memory and vector stores, optional embeddings, graph export — design

- Date: 2026-12-06
- Status: **approved by the owner 2026-12-06** (program decisions Q1–Q10, recommended answers); the open questions at the end of this file proceed on their recommended defaults until the owner says otherwise
- Scope: engine 0.32, local and git modes; server vectors are an optional follow-up (§8)
- Program: `2026-12-06-program-overview-and-audit.md`
- Changes an earlier non-goal (no embeddings); see the program file §4.

## 1. Intent

Knowledge about one person's or one team's work is scattered over the memory stores of several
tools: agent memory products, vector databases behind RAG prototypes, note folders. The owner
wants to pull it out of those stores and keep it in one brain. Two things are needed: importers
that read those stores, and a place for vectors, because today the brain is lexical only.

## 2. Goals, non-goals, anti-goals

Goals

- G1. Read memories (text, metadata and, where present, vectors) from other stores into the raw
  zone, through the existing connector contract.
- G2. Bring imported items into curated records through the existing path (digest → proposals →
  promote), with dedup against what the brain already holds.
- G3. An optional embedding sidecar that is derived, rebuildable and never the source of truth.
- G4. Hybrid search that is switched on only if the eval says it helps.
- G5. Reuse foreign vectors only when they are compatible; otherwise re-embed the text.
- G6. Export the knowledge graph in open formats and serve it to UIs.

Non-goals

- Writing back to the source stores.
- An approximate-nearest-neighbour index, a graph database, a bundled model runtime.
- Importing into curated records directly, bypassing review.
- Live two-way sync with another memory tool.

Anti-goals

- Search results that get worse, or slower than 100 ms p95 on the owner's corpus, when the
  sidecar is on.
- A brain that stops working when the embedding endpoint is down.
- Mixing vectors from different models in one comparison.

## 3. Current state (evidence)

| Topic | Today |
|---|---|
| Search | FTS5 only: AND then OR, prefix and stem expansion (`internal/adapters/sqliteindex/match.go:25-76`). Score 0.55 bm25 + 0.20 recency + 0.15 pin + 0.05 importance + 0.05 trust (`docs/search.md:21-26`). Zero hits for `embedding|vector|cosine|hnsw|sqlite-vec|pgvector` in `*.go` |
| Eval | 63 tasks, recall@5 0.984, MRR 0.944, p95 1.53 ms (`eval/baseline.json`); 30 real queries gate at top-5 ≥ 0.80 (`eval/realqueries.json`) |
| Import | Engram (`internal/migrate/engram.go:106`, id key `engram:<sync_id>`); legacy `.brain`; LvEF brain-to-brain (`internal/exchange`) |
| Connector contract | `ports.Source{Descriptor, Check, Read}` (`internal/ports/ingestion.go:61-69`); item has no vector field (`internal/domain/source.go:483-497`); registration in `internal/connectorbuild` (`legacy.go:99-115`, `registry.go:65`) |
| Sources | github, gitlab, imap, folders, jira, confluence, linear, slack, notion, sentry, postgres-schema, sqlite-schema, rss, web, mcp. The two schema sources read catalogs only (`internal/adapters/dbschema/dbschema.go:1-5`) |
| Dedup | Content hash over kind + title + body; shingles + simhash near-duplicates at 0.6 written as pending `relates_to`; `brain duplicates`, `consolidate`, `record merge` |
| Graph | 11 relation verbs (`internal/domain/relations.go:25-46`), frontmatter is the source, SQLite `relations` is a projection. Analytics only through MCP `brain_graph`. No export format, no local API route |
| Earlier plan | Brute-force int8 cosine in Go, no CGO, no ANN (`ideas/_audit/12-tech-embeddings.md`); importer order and raw-zone-first rule (`ideas/_audit/13-import-interop.md`) |

## 4. Importers

### 4.1 Shape

Each store is a connector source of a new family `memory`. It implements `ports.Source`
unchanged, so checkpoints, locks, publish policy, the raw zone and run logs come for free.
A memory item maps to `domain.Item` like this:

| Item field | Value |
|---|---|
| `Ref` | `<source>:<collection>:<foreign id>` — the idempotency key |
| `Kind` | `document` (new item kind `memory` is added to the closed set) |
| `Title` | first line or a metadata title, capped |
| `Body` | the memory text, redacted on ingest |
| `Author`, `Labels`, `CreatedAt`, `UpdatedAt` | from the foreign metadata when present |
| `URL` | empty unless the store has one |

Vectors do not travel in `Item`. A source that can read them implements one more optional
interface:

```go
// ports.VectorSource is implemented by sources that can return stored vectors.
type VectorSource interface {
    Vectors(ctx context.Context, refs []string) ([]domain.ForeignVector, error)
    VectorSpace() domain.VectorSpace   // model name, dimension, metric, normalised?
}
```

The host calls it after `Read` only when the sidecar is enabled and the space matches (§6.3).

### 4.2 Sources in this release

| Source | Reads | Notes |
|---|---|---|
| `memory-jsonl` | A file or directory of JSONL lines `{id, text, metadata?, vector?, created_at?}` | The universal bridge: anything that can be dumped can be imported. First to build; every other source is tested against it |
| `chroma` | A local Chroma persistence directory | Read-only file open |
| `qdrant` | A Qdrant collection over its HTTP API, paged | Needs URL and optional key from the secret store |
| `pgvector` | A Postgres table with a column mapping in the connection config (`id`, `text`, `metadata`, `vector` columns, optional `where`) | Read-only role; statement timeout; never `SELECT *` |
| `sqlite-vec` | A SQLite file with a mapped table, including virtual vector tables | Read-only open |
| `mem0` | A preset over `qdrant`/`pgvector`/`chroma` with mem0's payload mapping (user, agent, run ids to labels) | — |
| `claude-memory` | The file-based memory directories that agent harnesses keep (`MEMORY.md` plus one file per fact with frontmatter) | A preset over `folders` with a frontmatter mapping |
| `engram` | The existing migration, also reachable as a source so repeated pulls work | Wraps `internal/migrate/engram.go` |

Storage layouts and APIs of these products were not checked against their current documentation
while writing this spec. Each source's implementer does that first, pins the supported versions
in `docs/import-memory.md` and refuses unknown layouts with a clear error instead of guessing.

Next candidates, not in this release: LanceDB (through a JSONL export), basic-memory and Trilium
(folder presets), Letta (Postgres preset), graph stores (Neo4j behind Graphiti) with relations
mapped to the relation verbs.

### 4.3 From raw items to records

1. `brain connection add <name> --source chroma …`, `brain connector run --name <name>`: items
   land in the raw zone. Raw items are untrusted text and stay out of context without a grant.
2. `brain digest --source <name>` proposes records. New for memory sources: a rule set that
   classifies an item as `note` by default, `decision` when the text states a choice and a
   reason, and skips items shorter than 40 runes. Each proposal records
   `source.external_id = <Ref>`.
3. Dedup before proposing: exact content hash against curated records → skip and count as
   `duplicate`; simhash ≥ 0.6 → the proposal is marked `near_duplicate_of: <id>` so review can
   merge instead of adding; with the sidecar on, cosine ≥ 0.92 is a third signal.
4. `brain promote` writes curated records with `origin: import`, `trust: stated`,
   `reviewed: false`.
5. `brain unify report [--source]` prints, per source: items read, duplicates, near-duplicates,
   proposed, promoted, rejected, and vectors reused or re-embedded.

A repeated run is a no-op for unchanged items (same `Ref` and hash). A foreign delete is honoured
only when the source reports a tombstone.

Decisions (2026-12-06, before WP1; they replace the wording above where it differs from the code):

- **Item kind.** Memory sources emit the new item kind `memory`, not `document`. Digest gets one
  rule for it; `document` items stay undigested as before.
- **Item id.** `Ref.ExternalID` is `<provider>:<collection>:<foreign id>` (for example
  `memory-jsonl:notes-1a2b3c4d:42`, see §11.1); the connection id stays in `Ref.ConnectionID`.
- **Near duplicate.** "simhash ≥ 0.6" means the definition the engine already uses for records:
  64-bit simhash, Hamming distance ≤ 3, at least 8 words (`internal/domain/dedup.go`). No new
  threshold is introduced.
- **Dedup in digest is new.** Today digest never looks at curated records. For memory items it
  does: an exact content-hash match with a curated record of the project is not proposed and is
  counted as `duplicates`; a near duplicate is proposed with `near_duplicate_of: <record id>`
  and counted as `near_duplicates`. Items shorter than 40 runes are counted as `too_short`.
  Other item kinds keep today's behaviour.
- **Provenance of a promoted import.** A proposal made by the memory rule is promoted with
  `origin: import`, `trust: stated`, `reviewed: false` (Q-S3-3: recommended default). Every other
  proposal keeps `origin: connector`, `reviewed: true`.
- **Vectors.** `domain.VectorSpace`, `domain.ForeignVector` and the optional `ports.VectorSource`
  are the contract (`internal/domain/vector.go`, `internal/ports/ingestion.go`). `Vectors` takes
  item external ids; a source that cannot name its model reports the zero space and is never
  asked. The interface in §4.1 above is superseded by the one in the code.

Decisions (2026-12-06, before WP3 and WP4):

- **One fixture set.** Every memory source passes the conformance kit
  `internal/adapters/memsource/memtest` against a fixture store of its type built in the test.
- **Collection.** The `<collection>` part of an item id comes from a stable native name of the
  store (collection, table, directory), never from what else is present.
- **Stores without a change marker.** A source that cannot ask its store "what changed" starts
  over on the next run and emits the live state again; unchanged items keep their content hash
  and the host stores nothing new. Where the store has a usable marker the source reads only
  the changes.
- **Vectors and the model name.** A store does not know which model produced its vectors, so
  the connection states it (`model`); without it the space is unknown and vectors are not read.
  A source that cannot read the store's vectors reliably reports the unknown space and says so
  in the documentation.
- **Mapped tables.** `pgvector` and `sqlite-vec` take table and column names only; names are
  checked against an identifier pattern and quoted. A free-text `where` is not accepted in 0.32.
- **Presets.** `claude-memory` is its own source with the file rules of `folders`; `mem0` is a
  payload mapping over `qdrant` and `pgvector` in 0.32 (over `chroma` when both are merged).
- **Engram.** The source emits `engram:<collection>:<sync id>`; a record written earlier by
  `brain migrate --from engram` is met by the exact-duplicate check of the digest.

Decisions (2026-12-06, before WP8):

- **`brain unify report [--source <connection>] [--project <id>] [--json]`** is read-only. Without
  `--source` it covers every connection whose source emits memory items.
- **Where the numbers come from.** Items read: the raw items of the connection (live and
  tombstoned, counted apart) and the last run of the connection. Duplicates, near-duplicates and
  too short: a dry run of the memory digest over all items (nothing is written). Proposed,
  promoted, rejected: stored proposals of the connection by status (`pending`, `promoted`,
  `dismissed`; `stale` is shown apart). Vectors reused: sidecar rows of origin
  `foreign:<connection id>`. Vectors re-embedded: promoted records of the connection whose vector
  has origin `embedded`. Not embedded yet is shown apart. Space: the space the source reports now
  and how it compares with the active space (`equal`, `normalised`, `different`, `unknown`).
- **Not in 0.32.** Per-run read statistics of a source (skipped lines, invalid rows) are not
  stored and are not in the report. Server mode prints the report without the vector columns.
- **Cosine as a third dedup signal** uses only vectors that already exist: the foreign vector of
  the item, when the space of the source equals the active space (or differs only by
  normalisation), is compared with the vectors of curated records of the project; cosine of at
  least 0.92 marks the proposal `near_duplicate_of`. No item text is sent to an embedder for
  this. With another space, no sidecar or no foreign vector the signal is off. The digest counts
  such matches in `vector_near_duplicates`, a part of `near_duplicates`.
- **Acceptance 1** is an end-to-end test of WP8: 100 lines, 10 exact duplicates, the report shows
  100 read, 10 duplicates, 90 proposed; a second run reads nothing new.

## 5. Identity map

One memory can come from several stores (the same note in a vault and in a vector store). The
index gains a table `external_ids(record_key, system, external_id, first_seen)`, a projection of
the `source.external_id` list in frontmatter, which becomes a list (the single value stays
readable). `brain record show` prints all origins. Merging two records unions their origins.

Decisions (2026-12-06, before WP2):

- **Shape.** `SourceRef` keeps its single `external_id` (and `connection_id`) as the primary
  origin, written and read as today, and gains the list `external_ids` of
  `{system, id, first_seen}` for further origins. A record written by an older version is read
  unchanged.
- **System of an origin.** For an entry of the list it is stored. For the primary origin it is
  derived: the connection id when one is set; otherwise the prefix before the first `:` when the
  id has the form `<slug>:<rest>` and is not a URL (this covers `engram:<sync_id>`); otherwise
  `unknown`.
- **Merge.** Merging records unions the origins of every merged record into the survivor
  (primary first, no duplicates, earliest `first_seen` kept).
- **Index.** `external_ids(record_key, system, external_id, first_seen)` is a projection built
  with the other document rows; the local index schema becomes 14 and is rebuilt from Markdown.
- **Server mode.** No Postgres migration in 0.32. If the server drops the list on a round trip,
  that is documented as a limit, and nothing else may break.

## 6. Embedding sidecar

### 6.1 Storage

`index/vectors.db`, a separate SQLite file, git-ignored, removable at any time:

```sql
CREATE TABLE spaces(id INTEGER PRIMARY KEY, model TEXT, dim INTEGER, metric TEXT, normalised INTEGER, UNIQUE(model, dim, metric));
CREATE TABLE vectors(doc_key TEXT, content_hash TEXT, space_id INTEGER, vec BLOB, origin TEXT, PRIMARY KEY(doc_key, space_id));
```

`vec` is int8-quantised (one byte per dimension, scale stored per row). `origin` is `embedded` or
`foreign:<source>`. The main index schema is not touched, so a damaged or absent sidecar can
never block lexical search.

### 6.2 Embedder

New port `ports.Embedder{Embed(ctx, texts) ([][]float32, error); Space(ctx) (domain.VectorSpace, error)}`.
One adapter in this release: an OpenAI-compatible `/v1/embeddings` client, which also covers
Ollama, LM Studio and a corporate gateway. Nothing is bundled into the binary.

```yaml
embeddings:
  enabled: false
  base_url: http://127.0.0.1:11434/v1
  model: …
  api_key: $keychain
  allow_remote: false       # a non-loopback base_url is refused unless true
  batch: 32
  kinds: [note, decision, attempt, handoff, takeaway]
```

`brain index --vectors` embeds records whose `(doc_key, content_hash)` has no row in the active
space, in batches, resumable, with a progress line. Writes never wait for it: a new record gets
its vector on the next index pass or from the background agent.

### 6.3 Foreign vectors

A foreign vector is stored only when its space equals the active space exactly (model name,
dimension, metric, normalisation). Otherwise the text is embedded locally and the report counts
it under "re-embedded". With the sidecar disabled, vectors are not read from the source at all.
`brain unify report` shows the spaces seen per source so the owner can decide which model to
make active.

Decisions (2026-12-06, before WP5):

- **Port.** `ports.Embedder` is `Space(ctx) (domain.VectorSpace, error)` and
  `Embed(ctx, texts) ([][]float32, error)` (`internal/ports/embedder.go`). An adapter returns
  unit-length vectors and reports `normalised: true`; the active space is always `cosine`. The
  dimension comes from `embeddings.dim` when set (and is then checked against the answer) or from
  one probe request.
- **Shared endpoint rules.** The endpoint checks of the reflection provider (loopback guard, no
  redirects, no cookies, response cap, own transport) move unchanged into a shared adapter
  package used by both HTTP adapters. The credential is the secret `embeddings/api_key`.
- **What is embedded.** Title and body of a projected record of the configured kinds, cut to a
  fixed length, keyed by the document key and the content hash of the index projection.
- **Foreign vectors.** A promoted record whose primary origin belongs to a connection with a
  `VectorSource` takes the vector of that origin when the spaces are equal. A foreign vector
  whose space differs only in `normalised: false` under `cosine` is normalised and accepted.
  The vector describes the imported text; an edit of the record changes its content hash and the
  record is then embedded locally.
- **Sidecar port.** The sidecar is reached through a port that also answers the nearest-vector
  query WP6 needs (brute force over the active space).
- **Server mode.** No sidecar and no `brain index --vectors` in server mode.

### 6.4 Hybrid search

- Lexical candidates as today (top 50) plus vector candidates: brute-force cosine over the active
  space (top 50). The query vector comes from the embedder with a 300 ms timeout; on timeout or
  error the search is lexical and the response says so in `explain`.
- Fusion by reciprocal rank (k = 60) produces the relevance term that replaces the 0.55 bm25
  share; recency, pin, importance and trust keep their weights. Support tiers keep their meaning:
  a result with no lexical hit can be at most `related`.
- Switch: `search.hybrid: off | on` (default `off`), and `--hybrid`/`--lexical` per call.

### 6.5 The gate

Hybrid becomes selectable only when all hold on the repository fixtures and on the real-query set
with a local model: recall@5 and MRR not below the lexical baseline, superseded-leak still 0,
p95 under 100 ms at 10,000 records. `brain eval --hybrid` prints both columns. The numbers go
into the release notes. If the gate fails, the importers and the sidecar still ship and hybrid
stays hidden.

A 10,000-record corpus at 384 dimensions is about 4 MB of int8 data and one pass over it per
query; the brute-force choice is revisited only if a real corpus passes 200,000 vectors.

Decisions (2026-12-06, before WP6; they replace the wording of 6.4 and 6.5 where it differs):

- **Lexical mode does not change.** With hybrid off the results, scores and `explain` are byte for
  byte what they are today; `eval/baseline.json` stays valid without an edit.
- **Where fusion lives.** In `internal/app`, not in the index adapter. A hybrid search asks the
  lexical index for `max(limit, 50)` candidates (never above the index maximum) with `explain` on,
  and the sidecar for 50 nearest vectors of the active space, filtered by project and kind.
- **Score (amended 2026-12-07 after the gate measurement; see 11.7).** The first formula,
  reciprocal-rank fusion divided by its maximum, failed the gate with a real model (recall@5
  0.905 against 0.968, MRR 0.782 against 0.948): it compressed relevance until pin and recency
  filled the page. In force: `relevance = max(0.7 * bm25_norm + 0.3 * cos_norm, bm25_norm)`,
  where `bm25_norm` is the lexical relevance exactly as lexical mode computes it (0 for a
  vector-only hit) and `cos_norm` is the cosine, min-max normalised over the nearest vectors at
  or above the floor (0 without a vector hit). A vector signal can add to the lexical relevance
  and never subtracts from it. `score = lexical_score - bm25_contribution + 0.55 * relevance`, so
  recency, pin, importance and trust keep their value and weight. Strict-pass hits stay ahead of
  relaxed and vector-only hits. The support gate runs before the page cut, every supported hit
  of the lexical page keeps its slot, and the page tier is never below the lexical tier.
- **Vector-only candidates.** A document the lexical pass did not return is loaded through a new
  optional index port that takes document keys and the same `ports.Query` and applies the same
  filters as search (validity, stubs, kinds, project, scope, since) with a zero lexical term.
  A document the filters refuse is dropped, so a superseded or stub record cannot enter through
  the vector side.
- **Similarity floor.** A vector-only candidate is kept only when its cosine is at least
  `search.min_similarity` (default 0.50, range 0 to 1). The floor depends on the model and is
  documented as a setting to tune.
- **Support tiers.** Documents with a lexical hit keep the tier the lexical evidence gives them.
  A vector-only hit is `related` with match reason `vector`. When the lexical tier is `none` and
  at least one vector-only hit passes the floor, the tier is `related` with reason `vector`;
  otherwise `none` stays `none`.
- **Fallback.** The query vector is requested with a 300 ms timeout. The search is lexical, with
  `notice` set to `hybrid search fell back to lexical: <reason>`, when: embeddings are disabled
  (`disabled`), the sidecar has no vector in the active space (`no-vectors`), the embedder timed
  out (`embedder-timeout`) or failed (`embedder-error`), the sidecar is unreadable or was closed
  by a running embedding pass (`index-unreadable`). A fallback is never an error and never changes
  the exit code. The report carries `hybrid: {requested, used, fallback}`.
- **Explain.** In a hybrid result `bm25` is 0 and a new `fusion` holds the relevance contribution;
  `lexical_rank`, `vector_rank` (0 when absent) and `cosine` are added. All additive, omitted in
  lexical mode.
- **Switch.** `search.hybrid: off | on` (default `off`) in `brain.yaml`; `brain search --hybrid`
  and `--lexical` override it for one call and exclude each other. The setting applies to
  `brain search`, MCP `brain_search` and local API `GET /v1/search`. `brain context` and the
  session hooks stay lexical in 0.32: they run under a tight time budget. No new MCP or local API
  parameter in 0.32; their answers gain only the notice. Server mode: `--hybrid` is refused as a
  local-only option, the setting is ignored.
- **`brain eval --hybrid`.** Prints a lexical and a hybrid column for the same corpus and the gate
  verdict. Without `--config` it uses a built-in deterministic hashing embedder (`hash-v1`, for
  regression tests, labelled "not a gate measurement"). With `--config <brain.yaml>` it reads only
  the `embeddings` block of that file and sends the fixture texts to that endpoint; this is the
  gate measurement. `--baseline` keeps comparing the lexical column.
- **Gate.** Hybrid recall@5 and MRR not below lexical, superseded leak 0, the number of tasks
  answered `none` that have no expected record not lower than lexical, p95 under 100 ms at 10,000
  records (a test builds the corpus, 384 dimensions, embedding time measured apart). The numbers
  of the fixture corpus with a real local model go into the notes of WP6 and the release notes.
  The real-query set needs the owner's corpus; it is measured on a copy by the owner or the
  integrator and recorded as measured or not measured. Hybrid is off by default either way.
- **Digest dedup by cosine** is part of WP8, not WP6.

## 7. Graph export and local route

- `brain graph export [--project] [--kinds] [--since] --format json|graphml|dot|mermaid [--out]`.
  The JSON shape is the contract shared with S5:

```json
{"nodes":[{"id":"decision-…","kind":"decision","label":"…","project":"demo","ts":"…","weight":3}],
 "edges":[{"from":"…","to":"…","type":"supersedes","status":"accepted"}],
 "truncated":false,"stats":{"nodes":120,"edges":211}}
```

- Nodes: projects, records of every curated kind, sessions (S1), takeaways (S2), tags. Edges:
  typed relations, `[[id]]` links, record → session (`written_in`), takeaway → evidence,
  record → project. Pending relations are included with their status so a UI can dim them.
- Local API (additive): `GET /v1/graph` with the same filters and a node cap (default 2,000,
  ranked by degree then recency; `truncated: true` when cut).
- MCP `brain_graph` gains `action=knowledge` returning the same JSON, capped at 200 nodes.

Decisions (2026-12-06, before WP7):

- **Command.** `brain graph export` is a new command `graph`; the existing `brain graphs`
  (refresh of external code graphs) keeps its name and meaning.
- **Ids.** A record node uses its record id, a session its session id; projects and tags use the
  prefixes `project:` and `tag:`. Nodes and edges are sorted, so the same data gives the same
  bytes.
- **Text is untrusted.** Labels are cut to a fixed length and escaped per format; the Mermaid
  writer emits no directive taken from record text. A session node never carries a machine name.
- **Scope.** The local route honours the project allowlist of the token; `--project` is optional
  on the command line and required for the MCP action.
- **Schema.** The JSON contract is a JSON Schema file in the repository, checked by a test
  without a new dependency.

## 8. Server follow-up (not in 0.32)

On the server the sidecar maps to a `vectors` table. Two options for the owner: brute force in Go
over rows loaded per project (no new dependency, fine for tens of thousands of records), or the
`vector` Postgres extension, which needs a different database image than the pinned
`postgres:17-alpine`. Recommended: brute force first; the migration number is reserved (0021).

## 9. Security

- Import sources open files and databases read-only, with size and row limits per run.
- Imported text is redacted on ingest and is untrusted: it enters context only after promotion,
  and digests of it are proposals.
- Embedding sends record text to the configured endpoint; a remote endpoint needs
  `allow_remote: true`, and `brain doctor` states where text is sent.
- Database credentials for `pgvector` and `qdrant` come from the secret store.

## 10. Acceptance

1. `memory-jsonl` with 100 lines, 10 of them exact duplicates of curated records: the report
   shows 100 read, 10 duplicates, 90 proposed; a second run reads 0 new.
2. Each store source passes the same fixture set as `memory-jsonl` (a fixture store of that type
   built in the test).
3. An unknown store layout is refused with an error that names the supported versions.
4. With the sidecar off, no vector is read and `index/vectors.db` does not exist.
5. With a matching space, foreign vectors are stored as `foreign:<source>`; with a different
   space the same items are re-embedded.
6. Deleting `index/vectors.db` leaves search working; `brain index --vectors` rebuilds it.
7. With the embedder stopped, a hybrid search returns lexical results within the lexical time
   plus the 300 ms timeout and says it fell back.
8. `brain eval --hybrid` prints lexical and hybrid columns; the gate result is recorded.
9. `brain graph export --format json` validates against the schema; GraphML opens in a standard
   graph tool; the Mermaid output renders for a 30-node project.

## 11. Work packages

| WP | Content | File zone | Depends on |
|---|---|---|---|
| WP1 | Item kind `memory`, `VectorSource`, `VectorSpace`, `memory-jsonl` source, digest rules for memory items | `internal/domain/source.go`, `internal/ports/ingestion.go`, `internal/adapters/memsource/jsonl/`, `internal/app/digest*.go` | — |
| WP2 | Identity map: `external_id` list, index table, show output, merge union | `internal/domain/knowledge.go`, `internal/adapters/sqliteindex`, `internal/app/merge.go` | — |
| WP3 | Sources `chroma`, `sqlite-vec`, `claude-memory`, `engram` wrapper | `internal/adapters/memsource/{chroma,sqlitevec,claudememory,engram}/` | WP1 |
| WP4 | Sources `qdrant`, `pgvector`, `mem0` preset | `internal/adapters/memsource/{qdrant,pgvector,mem0}/` | WP1 |
| WP5 | Sidecar store, `ports.Embedder`, HTTP adapter, `brain index --vectors`, foreign vector intake | `internal/adapters/vectorindex/`, `internal/adapters/embedhttp/`, `internal/ports/embedder.go`, `internal/app/index.go` | WP1 |
| WP6 | Hybrid search, fusion, fallback, `brain eval --hybrid`, gate report | `internal/app/search.go`, `eval/` | WP5 |
| WP7 | Graph export, local API route, MCP action | `internal/app/graphexport.go`, `cmd/brain/graph.go`, `internal/adapters/localapi`, `internal/mcpserver` | — |
| WP8 | `brain unify report`, docs `import-memory.md`, `search.md`, `relations.md` | `cmd/brain/unify.go`, `docs/` | WP3–WP6 |

WP1, WP2 and WP7 have disjoint zones and can start together. WP3 and WP4 run side by side after
WP1. WP6 is alone in `internal/app/search.go`.

### 11.1 Notes from WP1

Recorded by the WP1 implementer; they describe the code as built.

- `memory-jsonl` scans a directory without recursion and skips symbolic links; a symbolic link
  or a relative path given in `paths` is refused. The collection is always
  `<sanitised lower-case stem>-<8 hex of sha256(cleaned absolute path)>`
  (`jsonl.CollectionName`), the same path the stream id hashes. It depends only on the file's
  own path, so adding a sibling never re-keys a file; moving or renaming a file makes it a new
  collection. A file swapped between the check and the open (`os.SameFile`) is skipped.
- A file is "changed" when its size, modification time or read offset differs; then sha256 of
  the 4 KiB before the offset and of the first 4 KiB decide between resume and restart. Not
  detected: an edit inside the file that keeps both windows, and a same-size replacement with
  the same modification time.
- A last line without a line break is read only when it is a complete JSON object; a BOM at
  offset 0 is dropped first. `Since` is ignored (files carry no reliable provider time). The
  adapter does not cut bodies: the host cuts a body over the item limit and marks it. An
  unknown layout fails closed (the error names the base name and "memory-jsonl v1"); the probe
  state is stored in the file's checkpoint (`probing`, `probed`), so a batch that stops inside
  the probe resumes it. The source sets `PersonalData`, so e-mail
  addresses are hashed on ingest, and `Deletes`, because tombstone lines are authoritative.
- `Stats` (per-line skip counters) and `ErrUnknownLayout` are exposed by the adapter; the host
  does not report the counters yet. WP8 (`brain unify report`) can read them.
- Exact dedup uses `domain.BodyFingerprint` over the would-be record's title and text, the same
  normalisation as the write-time duplicate check, not the projection content hash. Candidates
  are the project's current notes, decisions, attempts and handoffs, loaded once per digest on
  the first memory item.
- Duplicates and too-short items are counted apart from `skipped`; a near duplicate is also
  counted as created/updated/unchanged. Like the snooze, the marker is outside the payload hash,
  so a proposal written by 0.32 still validates under an older engine and the marker never makes
  a candidate stale; the digest compares the marker on its own when it decides "unchanged".
- `localapi-v1` `ProposalView` and the MCP surface were not extended; the marker is visible in
  CLI text, CLI JSON (`near_duplicate_of`) and `brain review`.
- `ports.VectorSource.VectorSpace` is now `VectorSpace(ctx) (domain.VectorSpace, error)`: the
  zero space with a nil error means unknown; an error means the space could not be determined
  now. The JSONL source caches each file's dimensions by size and modification time, reads each
  file once per `Vectors` call (the space comes from the same pass) and applies the line rules
  of `Read` (`parseLine`), so ids `Read` refuses never get a vector. No host code calls
  `Vectors` (a test asserts this), and no `index/vectors.db` is created.

### 11.2 Notes from WP2

- **Names.** `domain.ExternalOrigin{System, ID, FirstSeen}` (JSON `system`, `id`, `firstSeen`);
  `SourceRef.ExternalIDs` (JSON `externalIds`, YAML `source.external_ids` with `system`, `id`,
  `first_seen`); `SourceRef.Origins()`, `SourceRef.PrimaryOrigin()`, `domain.OriginSystemOf`,
  `domain.MergeOrigins(survivor, others...) (merged, changed, err)`.
- **System rule.** The connection id alphabet (`validateSlug`, 64 characters), so every connection
  id is a valid system. Derived system of the primary origin: connection id, else `<slug>:` prefix
  when the rest does not start with `//`, else `unknown`. The primary origin's first sighting is
  `source.observed_at`; a merge never changes it.
- **Cap.** `domain.MaxExternalOrigins = 32` listed origins (primary not counted). A merge over the
  cap is a plan conflict and writes nothing. The `lv24-notes` driver keeps "ours" over the cap and
  returns a `Result.Conflicts` entry (kind `notes`, field `source.externalIds`, note id and the
  origins not added), which `brain merge-driver` writes to `merge-conflicts/` like `MergeState`.
- **Sourceless survivor.** The first merged origin becomes the primary when its id derives its
  system, or by writing the system as `connection_id`; an `unknown` origin whose id looks like
  `<slug>:x` stays in the list (a list-only source is valid; an engine older than 0.32 rejects it,
  see `docs/schema-compat.md`).
- **Older engines.** They drop `external_ids` whenever they rewrite a record or marker (pin,
  validity, relations, merge). Every machine must run 0.32 before importers write lists.
- **Index.** Schema 14, table `external_ids(record_key, system, external_id, first_seen)` with
  `(external_id, system)` index (serves lookups with and without a system), written and cleared with the document row in both writers and
  in `Delete`; fingerprint format `fp4`. Lookup: optional port `ports.ExternalIDIndex`
  (`FindByExternalID`, bounded by `ports.MaxExternalIDMatches = 100`, empty system = any) and use
  case `App.FindByExternalID`, which validates a non-empty system and the id before the port
  check; an index without the port returns an empty result (relations precedent). No CLI lookup surface: WP8 (`brain unify report`) uses the port.
- **Show.** `brain record show` prints `origins:` and adds `origins` to `--json` only when the
  record has external ids; `brain record merge` prints the survivor's resulting origins and marks the primary the same way
  (`(primary)` in text, `primary: true` in `--json`; `ports.MergePlan.OriginsPrimary`). MCP
  `brain_record` does not expose `source` today and is unchanged; the local API merge plan is
  unchanged (`localapi-v1` untouched).
- **Server mode.** `httpclient` never sends `source` and Postgres has no column for it, so server
  mode drops the primary origin and the list alike (existing limit, no migration). LvEF bundles
  carry the list as plain JSON; LvEF import does not use `DisallowUnknownFields`, so an older
  engine ignores the list and keeps the primary origin.
- **Merge driver.** `lv24-notes` kept "ours" marker when both sides held the same note, which
  could drop origins recorded on the other side; it now unions `source` origins of both markers.
  It decodes `source` as raw JSON and replaces only `externalIds` (plus the primary keys when it
  creates the source), so unknown keys from a newer engine survive. The note read path
  normalises marker `firstSeen` with `domain.NormalizeOriginTime`.
  Decision/attempt/handoff files have no driver (git text merge, conflicts stay visible).
- **For WP1.** Promote keeps writing the classic single `external_id` (+ `connection_id`); that
  is the primary origin and is projected automatically. Do not write `external_ids` on promote.
- **For WP3/WP4.** Importers that see one memory under several store ids should either promote
  the first and let `brain record merge` union the rest, or set `ExternalIDs` on the promoted
  source; the system of a list entry must pass `domain.ValidateOriginSystem`.
- **For WP8.** Use `App.FindByExternalID(ctx, system, id)` / `ports.ExternalIDIndex` for "already
  imported" and cross-store overlap reports.

### 11.3 Notes from WP5

- **Shared endpoint package.** `internal/adapters/providerhttp` holds the moved rules (URL shape,
  loopback detection, remote permission, guarded own transport, no redirects or cookies, capped
  body, status classification, safe token). It depends on the standard library only and returns
  `*providerhttp.Error` with a `Kind` whose strings equal both port kinds; `llm` and `embedhttp`
  map it. `llm` behaviour and tests are unchanged except `TestLoopbackOnlyControl`, which moved.
  The body cap is now a per-request parameter (`llm` keeps 4 MiB).
- **Config.** `embeddings{enabled, base_url, model, api_key, allow_remote, batch, kinds, dim}`
  (`internal/config/embeddings.go`); secret `embeddings/api_key`
  (`BRAIN_SECRET_EMBEDDINGS_API_KEY`). The base-URL check is shared with the reflection block
  (`validateEndpointURL`).
- **Adapter.** `internal/adapters/embedhttp`: body `{"model", "input": [...]}` only, checked
  against the OpenAI embeddings reference and the Ollama OpenAI-compatibility page; neither
  `encoding_format` nor `dimensions` is sent. Answer ordered by `index`; count, index, dimension,
  non-finite and zero vectors are `bad_response`, a dimension other than `embeddings.dim` is
  `misconfigured`. Response cap = texts x 8,192 x 26 bytes + 64 KiB. The probe text is a fixed
  string, never record text. `Embed` sends exactly one request and learns the dimension from its
  own first answer; `Space` probes only while the dimension is unknown, as a ctx-aware single
  flight (a waiter whose ctx ends gets `unavailable`, the flight goes on for the others); a failed
  probe is not cached.
- **Sidecar port.** `ports.VectorIndex` (`internal/ports/vectorindex.go`): `Missing`, `Upsert`,
  `Delete`, `Prune`, `Stats`, `Nearest(ctx, space, query, limit, VectorFilter{ProjectIDs, Kinds})`
  (1..`MaxNearestLimit` = 1000, score desc then doc key), `Close`; plus
  `ports.VectorSourceLookup`, `RecordFailure`/`Failures` and `ports.ErrVectorIndexUnreadable`.
  Adapter `internal/adapters/vectorindex`: schema `meta(schema_version=2)`, `spaces(...,
  UNIQUE(model, dim, metric, normalised))` (deviation: `normalised` joins the unique key so a
  space differing only by it is its own row), `vectors(doc_key, content_hash, space_id,
  project_id, kind, vec, scale, origin)`, `failures(doc_key, space_id, content_hash, count,
  failed_at)`. Schema and version row are created in one immediate transaction; tables without a
  version row are `ErrSchemaIncomplete` (busy), never damage. Only SQLite CORRUPT/NOTADB (result
  code, not message) or a version that was read and differs counts as damage: reads (`Missing`,
  `Stats`, `Failures`, `Nearest`) then return `ErrVectorIndexUnreadable` and touch nothing; writes
  (`Upsert`, `RecordFailure`, `Delete`, `Prune`) delete and recreate the file. Cancellation,
  deadline, busy/locked, I/O and permission errors are returned and delete nothing. A cached handle
  is reused only while `os.SameFile` matches the path; `IndexVectors` closes the store after every
  run. WAL, `synchronous=NORMAL`, busy timeout 5 s, `_txlock=immediate`, one connection.
- **Use case.** `App.IndexVectors` (`internal/app/vectors*.go`) lists records with the index
  constructors and `contentHash`; text = title + "\n" + body cut to 2,000 runes
  (`MaxEmbedTextRunes`). Prune runs before any provider call. Foreign intake per connection in
  batches of `MaxVectorBatch`; the source-space status is `equal`, `normalised`, `different`,
  `unknown` or `error`. Records of a connection without a `VectorSource` count as `embedded`, not
  `re_embedded`. A record with empty text counts as `failed`. Dry run uses `embeddings.dim` or a
  single stored space of the model; otherwise it counts every record as pending.
- **Privacy rules.** Takeaways: accepted only (`TakeawayFilter{Status: accepted}`). A record with
  `Provenance.Quarantined()` never has its text sent; it may take a foreign vector, otherwise it
  is `held` (counted before `--limit`, embedded after review). Superseded/invalidated records are
  embedded like the lexical index keeps them; WP6 filters at query time.
- **Back-off.** Only single-record `refused`/`bad_response` failures go to `failures`; the record
  is skipped until `failed_at + min(1h x 2^(count-1), 24h)` or until its content hash changes;
  `--limit` applies after skipping; `--retry-failed` (`IndexVectorsOptions.RetryFailed`) ignores
  the table for one run; a success clears the row; prune removes rows of deleted records.
  `remaining` is a pointer: nil (text `unknown`, absent in JSON) when the run stopped before the
  space was known.
- **Lock.** `agent/vectors.lock` through `daemon.TryLock`, separate from `index/repair.lock`, so a
  long run never delays search-time repair; the lock function is passed in
  `IndexVectorsOptions.Lock` by `cmd/brain`, so `internal/app` and `internal/bootstrap` stay free
  of `daemon`. A dry run takes no lock and creates no directory.
- **Agent.** `daemon.Options.Embedding` (`EmbeddingRunner`), default interval 15 min, first run
  after 3 min, 500 records per pass, counters-only log; started only when embeddings are enabled.
- **Doctor.** Check `embeddings`: off; or scheme + host, loopback/REMOTE (warn), model, credential
  resolves (fail when missing), sidecar vectors per origin and the pending count when the space is
  known without a probe.
- **Guard.** `TestOnlyVectorIntakeCallsVectorSource` replaces `TestNoHostCodeCallsVectors`: the only
  production caller of `.Vectors(` / `.VectorSpace(` is `internal/app/vectors_run.go`.
- **Numbers.** `Nearest` at 10,000 x 384 (brute force over int8 rows read from SQLite): 14.4 ms
  per query (benchmark), p50 12.3 ms, p95 16.2 ms on the development machine. Quantisation moves
  the cosine by < 0.02 on random 384-dimension unit vectors and keeps the top hit.
- **For WP6.** Obtain the embedder through `deps.Vectors.Embedder(ctx)` on every query: the
  bootstrap seam (`sharedEmbedder`) builds it once per process and returns the same instance after
  (a failed build is not cached), so a query neither rebuilds the client nor re-reads the secret
  nor probes again. Call `Space(ctx)` and `Embed` under the 300 ms context; candidates from
  `Store.Nearest`. The sidecar file is absent until the first run and `Nearest` on a missing file
  returns no hits; treat `ErrVectorIndexUnreadable`, `ErrSchemaIncomplete`, busy and ctx errors as
  "no vector hits" and fall back to lexical. `IndexVectors` closes the store after each run; a
  concurrent `Nearest` reopens it on its next call.
- **For WP8.** `VectorIndex.Stats` gives vectors per space and origin; the per-source spaces of
  the last run are in `IndexVectorsResult.Sources`.
- **For WP3/WP4.** A store source implements `ports.VectorSource`; the intake validates every
  vector with `ForeignVector.Validate` against the reported space and normalises it.

### 11.4 Notes from WP7

- **Contract.** `domain.KnowledgeGraph` is the one JSON shape for the CLI, `GET /v1/graph` and
  `brain_graph(action=knowledge)`; schema `docs/schemas/knowledge-graph.schema.json`, checked by a
  dependency-free subset validator in `internal/graphformat`. The schema and the OpenAPI
  components are open objects (no `additionalProperties: false`) and a localapi test keeps them
  identical; strictness lives in the test (an emitted key the schema does not document fails).
  Edge `status` is always present; `stats.total_nodes`, `dangling_edges`, `cut_edges` and
  `unavailable_kinds` are additive. `ts` is UTC, whole seconds. User doc: `docs/graph-export.md`.
- **Ids.** Record ids are unique per project only, so an all-projects export qualifies record,
  session and takeaway ids as `<project>/<id>`; a cross-project link always targets the qualified
  id and is dangling in a one-project export; a `[[alias/id]]` project alias is resolved to the
  project id. Projects are `project:<id>`; tags are `tag:<key>` with the key lower-cased,
  whitespace-collapsed and stripped of control and invisible runes.
- **Exclusions.** Memos and state are never exported (the kinds filter refuses `memo`). Quarantined
  records and proposed takeaways (`--include-unreviewed`, the lesson-injection rule) and records
  whose validity ended (`--include-superseded`, so `supersedes` edges need it) are excluded unless
  asked; rejected relations, rejected or retired takeaways, global takeaways and commit evidence
  are always excluded. Idea relations are read from `Idea.Relations` in the export only:
  `Record.Relations` has no idea case because its setter has none either.
- **Joins.** Record → session uses `SessionHarnessSlug(provenance.harness)` + native session id; a
  takeaway gets `written_in` the same way and `evidence` edges to brain ids. Session labels are
  harness + start date only (no machine, user or paths).
- **Caps.** Nodes: CLI none by default, local API 2,000 (max 5,000), MCP 200. Edges: 4 × the node
  limit whenever one is in force. Nodes rank degree desc, time desc, id asc; edges rank by the sum
  of end degrees desc, then from, to, type. Cut edges are counted in `stats.cut_edges`, apart
  from `dangling_edges`; weight is the degree after the cuts. Building 10k records takes ~7.5 ms.
- **Deviation.** Server mode exports without sessions and takeaways (they are local-only) instead
  of refusing, and names them in `stats.unavailable_kinds` (CLI stderr warning, MCP text).
  A one-project token still sees the `dangling_edges` count of links into other projects. Writers live in a new leaf package `internal/graphformat` (domain-only import).
- **For WP8/UI.** Consume the JSON contract only; add fields additively and update the schema, the
  OpenAPI component and `testdata/localapi-v1.operations` together.

### 11.5 Notes from WP3

- **Packages.** `internal/adapters/memsource/{chroma,sqlitevec,claudememory,engram}`; providers
  `chroma`, `sqlite-vec`, `claude-memory`, `engram`; each exports `Name`, `Descriptor()`,
  `NewSource(conn, now)`, `ErrUnknownLayout` and `Stats`. Shared rules live in the internal helper
  `memsource/internal/memutil` (title, labels, times, ids, paths, vector settings, checkpoints,
  read-only SQLite open); `jsonl` and `memtest` are untouched.
- **Read-only SQLite.** `memutil.OpenSQLite` refuses a file with `-wal`, `-shm` or non-empty
  `-journal` side files (the program is running or crashed; advice: close it or copy the store); an
  empty `-journal` (TRUNCATE mode) is not hot and is accepted; PERSIST-mode stores and programs that
  keep `-wal` after close need a copy. Errors carry base names only (os path errors are unwrapped). A rollback-mode file
  opens `mode=ro` + `query_only`; a cleanly closed WAL file (header bytes 18/19 = 2) would make SQLite
  create `-wal`/`-shm` even read-only, so it opens with `immutable=1` and `Stable()` discards the
  batch when side files appear or size/mtime change. Tested: the store directory is byte-identical
  after reads in both modes; chroma and engram also pass `memtest.Run` on WAL-mode fixtures; a side
  file appearing mid-read discards the batch (sqlite-vec test).
- **Bounded cursors (review fix).** Ids and change keys over 1 KiB (`memutil.MaxKeyBytes`, the
  external id limit) never enter a cursor: sqlite-vec filters such ids out of the keyset in SQL and
  counts them once per run, maps an oversized `updatedcolumn` value to NULL and skips the row;
  engram maps an oversized change key to `''` (`migrate.EngramMaxChangeKeyBytes`) and skips the row;
  chroma's cursor holds only integers and loads no embedding id over 1 KiB. All counted as `BadID`.
- **Boundary second (review fix).** Keyed sqlite-vec and engram cursors written at the end of a pass
  carry `End` and `Seen` (<= 256 fingerprints = sha256(external id, item hash), 8 bytes each). The
  next run starts at key >= K, so a lower-id row changed within K is read, and rows already emitted
  at K are not emitted again (memtest's "second run reads nothing" still holds). Inside a pass the
  (K, id) keyset stays. Remaining gap (engram): rows imported by Engram's own sync with an
  `updated_at` older than the cursor are not seen until they change; the CLI has no per-connection
  checkpoint reset (documented in import-memory.md).
- **chroma.** Verified 2026-12-06 against the Chroma repository (main): `rust/sqlite/migrations`
  (metadb 00001-00006, sysdb 00001-00011), `rust/segment/src/sqlite_metadata.rs` (integer `seq_id`
  written on add/update/upsert, physical deletes), `chromadb/segment/impl/metadata/sqlite.py`
  (`chroma:document`). Supported: `migrations` metadb 5-6, sysdb <= 11, integer `seq_id`; release
  numbers were not mapped. Updates by (seq_id, row id) per collection; no tombstones; no
  `VectorSource` (vectors live in HNSW files). Deviation: no `model`/`metric`/`normalised` settings,
  because no vector is read. Hook for presets: `chroma.Mapping{DocumentKey, TitleKeys, AuthorKeys,
  LabelRules []LabelRule{Key, Prefix, Split}, URLKeys, CreatedKeys, UpdatedKeys}`,
  `chroma.DefaultMapping()`, `chroma.NewSourceWithMapping(conn, now, mapping)`. The `seq_id` type
  is checked per page (a non-integer value fails the batch) and over the whole table only by
  `Check`. Not read: `embeddings_queue` (records Chroma has not applied yet) and array metadata
  (`embedding_metadata_array`, metadb 6).
- **sqlite-vec.** Encodings verified against the sqlite-vec documentation (2026-12-06): float32
  little-endian BLOB (`vec_f32`, client serialisers) and JSON text. `vec0` virtual tables are
  refused (no extension loading); their shadow tables were not read. Identifiers match
  `^[A-Za-z_][A-Za-z0-9_]*$` (<= 64 bytes), are quoted, and the id column must be the single primary
  key or uniquely indexed; without `idcolumn` the table needs an INTEGER PRIMARY KEY (other rowids
  change on VACUUM). `Vectors` binds a canonical integer id both as text and as int64 (untyped id
  columns). Added `urlcolumn` (not in the brief) so the fixture's URL maps. Labels:
  JSON array or comma list. Updates by (updated, id) keyset with typed cursor values; without
  `updatedcolumn` full passes (`Rescans`). `VectorSource` implemented; the dimension scan is cached by
  file size and mtime; `Vectors` looks ids up with `IN (...)`.
- **claude-memory.** Id = the file stem (unique per directory) with `%XX` escapes decoded; two
  files decoding to one id are both skipped (`BadID`). Frontmatter `name` is a label (not unique,
  editable) and only a title fallback. Deviations: title = `description`, else `name`, else the first
  body line; times only from frontmatter (`created_at`,
  `updated_at`), never mtime (a touch must not change the hash, and the kit requires zero times when
  absent); no fixed label (the kit compares labels exactly). Checkpoint per directory: sorted 8-byte
  fingerprints of (name, size, mtime) of the last pass plus the pass in progress (<= 1,000 files per
  directory, refused beyond: <= ~22 KiB of the 64 KiB checkpoint). No tombstones (fingerprints cannot
  name a vanished file).
- **engram.** `internal/migrate/engram_read.go` adds `EngramObservation`, `EngramPage`,
  `ErrNotEngram`, `EngramHasChangeMarker`, `ReadEngramObservations(ctx, db, page)` and
  `ReadEngramExport(path, maxBytes, maxContentBytes)`; `loadEngram` and `brain migrate --from engram`
  are unchanged (migrate tests green). The adapter opens the database itself through
  `memutil.OpenSQLite`. Collection is the fixed `observations`; rows without a sync id use
  `local-<rowid>` (the migrate rule). Change key = max(created_at, updated_at, deleted_at) as text,
  so a delete that only sets `deleted_at` is still read; same-second changes behind the cursor are
  caught by the boundary rule above. Superseded rows stay live with the label `superseded`.
  Earlier `brain migrate` imports: plain notes meet the exact-duplicate check; decisions and
  policies (rebuilt into structured fields) can be proposed again and are met by the near-duplicate
  marker or review (a legacy-id check is planned elsewhere; the digest is unchanged).
- **Kit.** All four pass `memtest.Run`; engram and sqlite-vec run it twice (with and without a
  change marker), engram a third time on a JSON export and a fourth on a WAL store; chroma also on
  a WAL store. Capabilities: chroma `Updates`,
  `HostileIDs`; sqlite-vec `Updates`, `Vectors`, `HostileIDs` (+ `Rescans` variant); claude-memory
  `Updates`, `Unmapped{author,url}`; engram `Tombstones`, `Updates`, `Unmapped{author,url}` (+
  `Rescans`). Unknown layouts are tested with `memtest.UnknownLayout`.
- **For WP8.** Every source exposes `Stats()` (rows/records/files read, items, skip counters).

### 11.6 Notes from WP4

- **Sources.** `qdrant` (Qdrant REST API 1.x: `GET /`, collection info, scroll, retrieve),
  `pgvector` (one mapped table/view, column types checked before reading) and `mem0` (a preset
  with mem0's payload mapping over either; `store=qdrant|pgvector`; `store: chroma` is not
  available in this package yet). They pass `memtest.Run` against loopback fakes (`qdrantfake`,
  `pgvectorfake`). Not run against a
  live Qdrant or PostgreSQL in this release cycle; the pgvector integration test (column mode,
  payload mode, updated-mode late rows) runs when `BRAIN_TEST_DATABASE_URL` points at a database
  with the `vector` extension. Shared mapping helpers live in `memsource/memmap`; the read-only
  Postgres session rules moved from `dbschema` to `internal/adapters/pgread` (behaviour kept).
- **Ids.** `qdrant:<collection>:<point id>` (uint64 decimal or lower-case hyphenated UUID),
  `pgvector:<schema>.<table>:<id>`, `mem0:<collection or schema.table>:<id>`. Qdrant point ids
  cannot hold the kit's fixture ids, so `idkey` (a payload key with a stable id) was added; the
  kit runs with it, a separate test covers plain point ids. `idkey` must be unique per
  collection (duplicates in a page are counted, the first kept); integer payload ids are looked
  up with a typed `should` filter. Ids are never trimmed: surrounding whitespace is a bad id.
  pgvector skips ids over 1 KiB in SQL so a cursor never holds one.
- **Incremental.** Qdrant and mem0 rescan the whole collection every run (no change feed;
  mem0's update time is inside the JSONB payload). pgvector with `updatedcolumn` keeps a strict
  keyset `(COALESCE(updated, -infinity), id)` inside a pass; a finished pass stores its highest
  updated time K and the next pass reads `updated IS NULL OR updated >= K - 5 min`
  (`UpdatedOverlap`), so NULL-updated rows, boundary-instant updates and late commits inside the
  window are read; the column must only grow and be set by the writer. A second run over an
  unchanged table therefore re-emits the NULL rows and the overlap window with identical hashes.
  Updated mode passes `memtest.Run` with the kit's `Overlap` capability (fake, and the DB-gated
  run). Without `updatedcolumn` pgvector rescans. Deletes are not detected.
- **Payload typing.** In payload mode the text is read only when `jsonb_typeof(payload -> key) =
  'string'`; other keys come back as JSON and memmap checks their types. Qdrant answers over
  the response cap halve the page down to one point; a single oversized point is stepped over
  (`with_payload:false, with_vector:false`) and counted as too long. `connectors.HTTP` no longer
  retries an oversized body and marks it with `ErrBodyTooLarge`.
- **HTTP.** `connectors.HTTP` gained `PostJSON` (same retry, body cap and no-redirect rules)
  because Qdrant's scroll and retrieve are `POST`; it is for read endpoints only.
- **Deviation.** mem0 payload mode (text and scope keys inside a JSONB column) is a Go-level
  preset option of `pgvector`, not a user setting; the mem0 preset refuses mapping settings.
- **For other packages.** Sidecar intake: all three implement `ports.VectorSource` with
  `MaxVectorBatch` and return only vectors whose text is usable. Stats are per-source structs
  (`qdrant.Stats`, `pgvector.Stats`, `mem0.Stats` wrapping one of them); a common report shape is
  still open. mem0 over Chroma needs from the chroma source a preset constructor like
  `qdrant.NewPreset`: a provider override for ids and a fixed `memmap.PayloadMapping` applied to
  the record metadata (mem0 stores its payload, text in `data`, as Chroma metadata; not verified
  against mem0's chroma adapter in WP4), plus `ports.VectorSource`.

### 11.7 Notes from WP6

- **Where it lives.** `internal/app/search_hybrid.go` (mode, plan, fusion, gate, fallback);
  `search.go` only routes the local branch through `searchLocal` and passes an optional plan to
  the existing core (`searchWithPlan`), which widens the lexical candidate query, fuses before
  dedup without cutting, runs the support gate on the whole fused list and cuts the page after
  it (`hybridSupportGate`, fix round 2 below). With no plan the core is the old code path; the lexical
  SQL and arguments of the base commit are pinned as golden text in
  `sqliteindex/keys_test.go` (default query and every filter), and `eval/baseline.json` was not
  edited.
- **New index port.** `ports.KeyedHitLoader.HitsByKeys(ctx, keys, Query)`, implemented by
  `sqliteindex` through the same statement builder (`buildRankedStatement`: a key source swaps the
  FTS5 match for `d.id IN (...)`, the snippet for the leading 400 body characters and the
  relevance for 0; every filter clause is shared). `ports.Explain.Hybrid *HybridExplain` carries
  `fusion`, `lexical_rank`, `vector_rank`, `cosine`.
- **Config.** `search{hybrid: off|on, min_similarity}` (`internal/config/search.go`); unquoted
  `on`/`off` load as strings (yaml.v3). `SearchOptions.Hybrid` is the tri-state
  (`SearchHybridOff|Config|On`). The zero value is `Off`, so every internal search (context, raw
  excerpts, write hints, digests) stays lexical; only `brain search`, MCP `brain_search`
  (`SearchInput.Lexical`, internal and not in the schema, is set by the write hints) and local
  API `GET /v1/search` pass `Config` and follow the setting.
- **Active space and memo.** The active space is read from the sidecar `Stats` (the one space of
  the configured model, and of `embeddings.dim` when set), not probed from the embedder; none or
  several is `no-vectors` without an embedder call. The query is embedded once and its length
  checked against the space (`embedder-error`). One memo entry per `App` (query text + space,
  5 s, failures included) makes a multi-project local API search embed once and time out once;
  the local API joins the distinct notices.
- **Deviations.** (1) `--min-score` applies to the fused score in hybrid mode (the lexical
  candidate query runs without it); the decision block did not say. (2) An empty `Nearest` answer
  for the searched project and kinds is reported as `no-vectors` (the space itself comes from
  one `Stats` read per query). (3) The embedder call runs in its own goroutine, so an embedder that ignores its context
  still cannot hold a search beyond 300 ms. (4) Vector rank counts every nearest vector, also
  those under the floor; the floor only decides whether a vector-only document is loaded. (5) The
  `vector` match reason is set on vector-only hits only. (6) The local API `explain` keeps its frozen shape:
  `bm25` is 0 in a hybrid result and the fused contribution is not listed there.
- **CLI.** `brain search --hybrid|--lexical` (exit 2 together); JSON `hybrid: {requested, used,
  fallback}` only when hybrid was requested; text prints the notice on stderr and an `hybrid`
  explain line. The resolved mode (flag or setting) is part of the cursor fingerprint (a lexical
  search keeps its old cursors), and the cursor records whether its page was fused; a
  continuation that ranked the other way is refused with exit 2. MCP and local API cursors use
  their own mechanisms and are unchanged. `brain eval --hybrid [--config brain.yaml]`; `--config` alone is exit 2.
- **Fix round 2 (2026-12-07): the score formula used.** This replaces the score formula of the
  "before WP6" decision block (reciprocal-rank fusion):

  ```text
  bm25_norm   = lexical relevance as lexical mode computes it (0 for a vector-only hit)
  cosine_norm = cosine min-max normalised over the nearest vectors that pass min_similarity
                (best 1, worst 0, one vector 1; 0 without such a vector)
  relevance   = max(0.7 * bm25_norm + 0.3 * cosine_norm, bm25_norm)
  score       = lexical_score - bm25_contribution + 0.55 * relevance
  ```

  Recency, pin, importance and trust are unchanged; vector-only hits are at most `related`;
  `fusion` is still the relevance contribution, and `lexical_rank`, `vector_rank`, `cosine` keep
  their meaning. Why the reciprocal-rank formula lost: it compresses relevance (a lexical-only
  rank 1 gets 0.5, rank 50 gets 0.28, so about 0.12 of spread after the 0.55 weight) while pin,
  recency and importance keep their full range, so accepted decisions won every page.
- **Fix round 2: the tier defect.** Cause: the fused list was cut to the limit *before* the
  support gate, and the fused order dropped the lexical strict-first partition. Relaxed-pass
  decisions with a high pin and recency filled the page, the gate then saw only them, and the
  page tier fell (`supported` to `related`, `related` to `none` with no hits). Fix
  (`internal/app/search_hybrid.go`, `hybridSupportGate`, `hybridPage`, `sortHybrid`; caller in
  `search.go`): strict-pass hits stay first as on a lexical page; the gate runs before the cut;
  every supported hit of the lexical page keeps a slot; the page tier is the higher of the
  lexical page tier and the hybrid page tier. The relaxed-pass decision counts the strict hits
  a lexical page would hold (`min(len, limit) < 5`), so both modes take the same passes.
  Property tests over all fixture tasks (`eval/hybrid_property_test.go`): tier never lower,
  supported lexical hits kept (with `hash-v1` and an embedder that makes every record a perfect
  neighbour), and with floor 1.0 hybrid equals lexical exactly. With the old formula and without
  the structural fix the property test fails (q-doctor, q-crdt); with the old formula and the fix
  it passes.
- **Variant comparison (fixtures, 52 records, 63 tasks, K 5; structural fix in place).** Lexical:
  recall@5 0.968, MRR 0.948, leak 0/13, paraphrase recall 0.88, every other category 1.00.

  | Variant | Embedder | recall@5 | MRR | leak | paraphrase | worse / better than lexical |
  | --- | --- | --- | --- | --- | --- | --- |
  | V0 RRF k=60 (shipped) | all-minilm | 0.937 | 0.836 | 0/13 | 0.76 | 11 / 1 |
  | V0 | hash-v1 | 0.937 | 0.831 | 0/13 | 0.76 | 12 / 1 |
  | V1 RRF min-max | all-minilm | 0.968 | 0.902 | 0/13 | 0.88 | 5 / 1 |
  | V1 | hash-v1 | 0.968 | 0.903 | 0/13 | 0.88 | 6 / 1 |
  | V2 a=0.8 | all-minilm | 0.968 | 0.948 | 0/13 | 0.88 | 0 / 0 |
  | V2 a=0.8 | hash-v1 | 0.968 | 0.948 | 0/13 | 0.88 | 0 / 0 |
  | V2 a=0.7 (chosen) | all-minilm | 0.968 | 0.948 | 0/13 | 0.88 | 0 / 0 |
  | V2 a=0.7 | hash-v1 | 0.968 | 0.948 | 0/13 | 0.88 | 0 / 0 |

  V0 worse: q-update-windows, q-lock-age (dropped from the top 5), q-doctor, q-desktop-terminal,
  q-crdt, q-eval-gate, s-http2, s-bcrypt, s-latency-metrics, s-september-deploy,
  st-asof-fixtures-august (+ st-write-lock with hash-v1); V1 worse: q-update-windows, q-lock-age,
  q-doctor, q-crdt, q-eval-gate (+ st-write-lock with hash-v1); better in both: q-two-sessions.
  V2 changes no top 5 at either share; a = 0.7 is chosen over 0.8 (equal results, equal
  formula) because it gives the vector signal more room on a corpus where it can help. V3 was not
  needed.
- **Gate verdict (2026-12-07, `all-minilm`, 384 dimensions, loopback, 0 fallback tasks):
  PASS (1 check not exercised)**: recall@5 0.968 = 0.968, MRR 0.948 = 0.948, leak 0/13, search
  p95 8.5 ms without the query vector (query vector p95 7.2 ms). `hash-v1`: the same metrics,
  not a gate measurement. 10,000 records x 384 dimensions: hybrid without the query vector p95
  56.2 ms (68.8 ms with the floor at 0), lexical 14.7 ms. The lexical column and the
  `--baseline` comparison are unchanged (0.968 / 0.948 / 0 of 13).
- **For WP8 and the release notes.** The gate passes with a real model on the fixtures, but on
  them hybrid returns the same top 5 as lexical: it is safe, not yet shown to help. Hybrid stays
  off by default until the real-query set on the owner's corpus is measured (Q-S3-2). Docs:
  `docs/search.md` § Hybrid search, `docs/eval.md` § Hybrid column and gate.
- **Fixed (found in WP6).** Writing a stub note, attempt or handoff into a project with other
  records panicked: `relationDupRecord` (`internal/app/relations.go`) indexed `records[0]` of a
  helper that skips stubs. All three kinds now guard with `len(records) == 1` like decisions, so a
  stub has no relation candidates (`TestStubWriteProposesNoRelationCandidates`). The hybrid test
  fixture writes a stub note again.

### 11.8 Notes from WP8

- **Unify report.** `App.UnifyReport` (`internal/app/unify.go`), CLI `brain unify report`
  (`cmd/brain/unify.go`). Per connection: raw items live/tombstoned (`ItemStore.List` with
  `IncludeDeleted`), the newest run of the connection among the newest 200 runs of its provider,
  a memory digest dry run (`All`, limit = item count, rule `memory`), stored proposals by status,
  and with the vector state on: `reused` / `re_embedded` / `not_embedded` and the source space
  (`equal`, `normalised`, `different`, `unknown`, `error`). JSON keys are snake_case. Without
  `--source` a connection whose project cannot be resolved is listed with `problem`; with
  `--source` that is a validation error (exit 2), as are an unknown and a non-memory connection.
- **Memory connections without a name list in app.** `connectorbuild.Registration` gained host
  metadata `ItemKinds` (not in the descriptor, so the local API is unchanged);
  `Registry.ProvidersEmitting(domain.ItemMemory)` gives the eight memory providers and the CLI
  passes them in `UnifyReportOptions.MemoryProviders`.
- **Deviation: server mode.** The decision said the report prints without vector columns in server
  mode. The raw zone and the proposals live only in a local or git data directory, so the CLI
  refuses server mode with exit 2, as `brain digest --source` does; the app-level vector state
  would say "server mode has no sidecar".
- **Deviation: what "reused" counts.** Not sidecar rows by origin over all spaces, but the current
  vector (same content hash, active space) of each record of the configured kinds whose primary
  origin is the connection, read with the new narrow port method
  `ports.VectorIndex.Origins(ctx, space, keys)` (missing file: empty answer, nothing created).
  A vector replaced after a model change is therefore counted as re-embedded, not reused.
- **Vector state.** On only with embeddings enabled and the active space known without a request
  (`embeddings.dim`, or the single stored space of the model); otherwise every vector column is
  `off` with a reason and the sidecar is not opened (acceptance §10.4 covered by a test that wires
  a sidecar path with embeddings off and checks that no file appears).
- **Cosine signal.** Runs after exact, already-imported and simhash; uses only the item's foreign
  vector (source space equal or normalised-only), prefetched per page in batches of
  `ports.MaxVectorBatch`, and `VectorIndex.Nearest` (limit 1) over notes, decisions, attempts and
  handoffs of the project; threshold `VectorNearDuplicateThreshold = 0.92`. Counted in
  `VectorNearDuplicates` (`vector_near_duplicates`), a part of `NearDuplicates`. Any vector-side
  error turns it off for the rest of the digest; `ProposalDigest.VectorSignal` says on/off and why;
  a cancelled context is returned, not swallowed. The signal starts lazily on the first page with
  memory items of the project, so a digest without memory items never touches vectors.
- **Shared foreign-vector helpers.** `readSourceSpace`, `classifySourceSpace` and
  `readForeignVectors` moved to `internal/app/vectors_foreign.go`, now the only host file that
  calls `VectorSource.VectorSpace`/`Vectors` (guard test updated); IndexVectors, the digest signal
  and the report share them.
- **Already imported.** Before simhash, the digest looks the item's external id up with
  `FindByExternalID` (any system) and counts a match in the same project as `duplicates`.
  `domain.LegacyExternalIDs` maps the current engram form `engram:observations:<id>` to the form
  `brain migrate --from engram` wrote (`engram:<id>`, `engram:local-<row>`). It lives in `domain`
  because both forms are persisted data formats and `app` may not import the adapter or migration
  packages that produce them. Without an index the identity map is empty and the check is a no-op.
- **mem0 over chroma.** `store: chroma` with `path` and `collection` (default `mem0`), through
  `chroma.NewPreset` (provider override for ids, fixed mapping, document key `data` required).
  Verified 2026-12-06 against `mem0/vector_stores/chroma.py` (insert = `collection.add(ids,
  embeddings, metadatas=payloads)`, no documents) and `mem0/configs/vector_stores/chroma.py`
  (default `collection_name` "mem0"). Ids `mem0:<collection>:<id>`. A store whose first 20 records
  carry no `data` key is refused as an unknown layout. No vectors (Chroma keeps them in HNSW
  files), so the preset reports the unknown space. Passes `memtest.Run` (updates, hostile ids,
  unmapped) and an unknown-layout test on a fixture store built in the test.
- **Digest output.** Text: `near duplicates: N (by vector: M)` and `vector signal: on|off (reason)`
  when the memory rule ran; JSON adds `counts.vector_near_duplicates` and `vector_signal` through
  a wrapper type in `cmd/brain/digest.go` (the shared JSON helpers were left untouched; they can
  be folded at integration).
- **Not in the report.** Per-run read statistics of a source (not stored), server mode, and a
  per-space history of vectors.
- **Review fixes (WP8).**
  - The cosine check names only records the exact and simhash checks compare with
    (`memoryDedupIndex.current`): it asks `Nearest` for 5 hits and takes the first current one at
    or above 0.92, so superseded/rejected/invalidated decisions and deleted records whose vectors
    are not pruned yet are never named.
  - Budget per digest run: `VectorSignalMaxLookups = 2000` sidecar lookups and
    `VectorSignalTimeBudget = 20 s` wall clock; past either the signal is off for the rest of the
    run with the reason `budget exceeded`. A cancelled context still stops the digest;
    `brain digest --source` and `brain unify report` cancel on Ctrl-C/SIGTERM.
  - The report reads each source's space once and passes it to the digest dry run
    (`SourceSpaceReading`); the digest reads it itself when run alone.
  - `UnifyDigest` gained `skipped` and `truncated` (SKIP column, `WOULD+` when truncated):
    read (live items) = duplicates + too short + skipped + would propose; near duplicates are part
    of would propose.
  - `--project` is resolved once up front; an unknown id or alias is a validation error (exit 2).
  - The digest JSON wrapper lists the fields explicitly so existing keys keep their order; new keys
    are appended (`counts.vector_near_duplicates`, `vector_signal`).
  - `vectorindex`: `Missing`, `Origins` and `Prune` now check `rows.Err()` after their loops
    (`finishRows`); `Failures`, `Stats` and `Nearest` already did.
  - **mem0 `Streams`, not restored.** The 0.32 draft descriptor listed `points` (qdrant) and the
    pgvector stream. Over chroma the checkpoint streams are per-collection hashes of the store
    directory and the collection id (`chroma-<hash>`), so they cannot be listed, and a host that
    checks declared streams (`ingestiontest`) would reject them under a fixed list. The descriptor
    therefore declares no streams (dynamic), as `chroma`, `folders` and `notion` do. The field was
    never released, so no released consumer loses it; a fixed chroma stream for mem0 would lose
    the reset on a recreated collection and is left out.

## 12. Questions (closed 2026-12-07)

- Q-S3-1. Which stores does the owner actually have data in today? **Closed by the S8 inventory
  (S8 §3.1):** one Engram database holds data; the note-style store and the agent memory
  directories are empty; no vector database with data exists in a live project. The Engram source
  is the one that matters; the other sources stay tested on fixtures.
- Q-S3-2. Default embedding model for the gate run (multilingual, because the corpus is English
  and Russian). **Closed by measurement:** the real-query set was run with `all-minilm` (384
  dimensions), `bge-m3` (1024) and `paraphrase-multilingual` (768) on a copy of the data
  directory. Hybrid found the same answers at the same ranks as lexical with every model
  (recall@5 0.967, MRR 0.933) and added latency. No default model is chosen and `search.hybrid`
  stays `off`; `docs/eval.md` has the numbers. `multilingual-e5-small` was not measured, it is
  not installed and needs a download.
- Q-S3-3. Should promoted imports default to `reviewed: false` (recommended) or go through
  quarantine like agent writes? **Closed: `reviewed: false`,** as shipped in 0.32.0 (§4.3); bulk
  review is `brain record review --source <connection>`.
