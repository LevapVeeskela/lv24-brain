# Retrieval evaluation harness

`brain eval` scores the retrieval path against authored golden fixtures. It is
the quality gate for `search v2`, temporal validity and context packing
(WB-1.9). It runs fully offline: a temporary brain data directory, the local
SQLite index, no network, no model and no external service.

```sh
go run ./cmd/brain eval --fixtures eval/fixtures
go run ./cmd/brain eval --fixtures eval/fixtures --json
go run ./cmd/brain eval --fixtures eval/fixtures --baseline eval/baseline.json
go run ./cmd/brain eval --hybrid                              # lexical and hybrid columns, hash-v1
go run ./cmd/brain eval --hybrid --config /path/to/brain.yaml # the gate measurement with a real embedder
go run ./cmd/brain eval --corpus /path/to/a/copy --tasks questions.json # a real corpus, read-only
```

The command exits 0 when the run matches its baseline (or when no baseline is
given), 1 on a metric regression or a fixture error, and 2 on a usage error.
A corpus run adds labelling and task file errors to exit 1
([a question set against a real corpus](#a-question-set-against-a-real-corpus)).
The hybrid gate verdict is a report, not an exit code.

## Metrics

Every task is a query plus labelled record ids. The harness takes the top 5
search hits and computes:

| Metric | Definition |
| --- | --- |
| `recall@5` | Fraction of tasks where at least one `expected` id is in the top 5. |
| `precision@5` | Mean of `|expected ∩ top5| / 5`. The denominator is always 5, so with one expected id a perfect single hit scores 0.2. This measures noise in the answer, not recall. |
| `mrr` | Mean reciprocal rank of the first `expected` id; a miss contributes 0. |
| `superseded_leak_rate` | Fraction of tasks that declare `forbidden` ids where any forbidden id appears in the top 5. On a current-state task the forbidden record is superseded; on an `as_of` task it did not exist yet. Target: **0**. With a zero baseline any increase fails the gate. |
| `tokens_per_answer` | Mean estimated tokens of the answer pack: title plus snippet for each of the top 5 hits, `ceil(bytes/4)`. It measures the retrieval answer only; the full context pack (state, handoff, findings) has its own budget. |
| `p95_latency_ms` | Nearest-rank p95 of the per-task search call after one warm-up. The only non-deterministic metric; p50 is reported too. |

`brain eval` prints the overall metrics and a compact table per fixture
`category`. On the committed fixtures two runs produce the same recall,
precision, MRR, leak and first-expected ranks; latency varies, and so can the
order of lower hits and with it tokens/answer.

Known limit: the fixture records are written without `updated_at`, so the store
stamps them with the wall-clock time of the run. The recency term of the
ranking then depends on when each record was written, and a run that crosses a
second boundary can order some lower hits differently (tokens/answer moved
between 120.5 and 120.8 on 2026-12-07). The fix is to write fixture records
with `UpdatedAt: createdAt` and refresh `eval/baseline.json` and the recorded
gate numbers in the same change; it is not done yet.

## Fixture format

One YAML file is one synthetic project: its records and its tasks. All
`*.yaml`/`*.yml` files in the fixture directory are loaded in file-name order.

```yaml
version: 1
project: lv24-brain
notes: "What this corpus covers."

records:
  - id: decision-2026-10-14-fts5-search
    kind: decision              # decision | attempt | note
    title: "Keep SQLite FTS5 as the only retrieval backend"
    status: accepted            # proposed | accepted | rejected | superseded
    created_at: 2026-10-14T09:20:00Z
    context: |
      In October 2026 the decision was to keep FTS5 bm25 with prefix word
      forms. The adapter lives in internal/adapters/sqliteindex.
    alternatives: ["Local embeddings"]
    consequences: ["Golden fixtures gate search v2"]
    evidence: ["search_recall_test.go"]
    paths: ["internal/adapters/sqliteindex"]
    # Temporal fields (all optional):
    valid_from: 2026-10-14T09:20:00Z
    valid_to: 2027-01-01T00:00:00Z
    superseded_by: decision-2027-01-01-newer-id
    supersedes: decision-2026-01-01-older-id
    confidence: 0.8

tasks:
  - id: q-fts5
    query: "sqliteindex FTS5 bm25"
    category: identifier        # free label; default "retrieval"
    expected: [decision-2026-10-14-fts5-search]
    forbidden: [decision-2026-01-01-older-id]
    as_of: 2026-11-01T00:00:00Z # optional point-in-time query
    notes: "Why this label is correct."
```

Rules enforced by the loader:

- `version` must be `1`; unknown YAML keys are rejected (typos cannot drop a
  label silently); a file holds exactly one YAML document.
- A project appears in one file. Record ids and task ids are unique.
- `created_at` and any `as_of`, `valid_from`, `valid_to` are RFC 3339.
- `expected` is non-empty and every id must exist in the same project.
- `forbidden` ids must exist, must not overlap `expected`, and mean "must not
  rank". Use them for superseded records on current-state tasks and for
  not-yet-valid records on `as_of` tasks.
- Decision paths must be repo-relative (same rule as `brain decision`).
- A `superseded_by`/`supersedes` reference must name a record in the project.
- At least one record and one task per file.

`valid_from`, `valid_to`, `superseded_by` and `supersedes` map to the temporal
validity fields. A record with `valid_to` set is excluded from default (current)
queries and included only in an `as_of` window that contains it.

## Adding a task

1. Pick a category: `identifier`, `paths`, `morphology`, `paraphrase`,
   `temporal`, `natural`, `staleness`, `as_of`.
2. If the corpus has no governing record, add a small one (one to three
   sentences) with the terms a user would actually type.
3. Label `expected` with the record that **should** answer the query, not the
   record that currently ranks first. Keep a known miss when search lacks the
   synonym: that is the measurement, and rewriting the record to make the test
   pass destroys it. Note the gap in `notes`.
4. For a current-state question, add the obsolete decision to `forbidden`. For
   a historical question, add `as_of` and put records that were not valid yet
   in `forbidden`.
5. Run `go run ./cmd/brain eval --fixtures eval/fixtures`. Inspect a surprising
   result with `--json` (each task reports its top-5 ids and first expected
   rank).
6. Regenerate the baseline only when the change is intentional, and review the
   diff:

   ```sh
   go run ./cmd/brain eval --fixtures eval/fixtures --write-baseline eval/baseline.json
   ```

The committed corpus currently has 52 records and 63 tasks: 50 retrieval
(identifier, path, morphology, paraphrase, natural, temporal), 10 staleness and
3 `as_of` history questions.

The committed corpus lives in `eval/fixtures/`:

| File | Project | Focus |
| --- | --- | --- |
| `engine.yaml` | `lv24-brain` | identifiers, paths, Russian morphology, paraphrase, temporal language, known synonym gaps |
| `ops.yaml` | `brain-server` | server operations, deployments, migrations, Russian notes |
| `staleness.yaml` | `lv24-brain-stale` | 10 superseded decisions and 3 `as_of` history questions |

## Baselines

`eval/baseline.json` is the committed snapshot. `--baseline` compares the run
with these tolerances:

| Metric | Allowed worsening |
| --- | --- |
| `recall@5`, `precision@5`, `mrr` | 0.02 absolute |
| `superseded_leak_rate` | 0 (any increase fails) |
| `tokens_per_answer` | 10% |
| `p95_latency_ms` | 2× plus 5 ms |

A failed check prints the baseline, current and allowed values and exits 1.
An improvement always passes. The baseline stores a SHA-256 digest of the
fixture files; if the digest differs, the gate still runs and prints a warning,
so a label change cannot silently reuse an old baseline. The digest is computed
over LF-normalized file bytes, so LF and CRLF checkouts yield the same value. Latency is
machine-relative: regenerate the baseline after a deliberate change and treat
small latency moves as noise.

Baseline files are stable JSON (`version`, `fixture_digest`, `task_count`,
`metrics`) and belong in review like code.

## Hybrid column and gate

`--hybrid` embeds the fixture corpus into a temporary sidecar and runs every task
twice over the same brain: once lexical (the column `--baseline` compares: the
same tasks and corpus as a run without `--hybrid`; tokens/answer can differ
slightly between runs because the fixture records carry wall-clock timestamps,
see the known limit under [Metrics](#metrics)) and once with hybrid search
([search.md](search.md#hybrid-search)). Text output prints both columns side by
side and the gate verdict; `--json` adds `report.hybrid` with the column
metrics, per-task results (`support`, `embed_ms`, `fallback`), the query-vector
latency (`embed_p50_latency_ms`, `embed_p95_latency_ms`), the hybrid latency
without it (`search_p95_latency_ms`) and `gate`.

The embedder:

- **Without `--config`**: the built-in `hash-v1`, a deterministic feature-hashing
  embedder (384 dimensions, no model, no network). It keeps the hybrid path under
  regression test and is labelled **not a gate measurement**.
- **With `--config <brain.yaml>`**: only the `embeddings` block of that file is
  read (`base_url`, `model`, `api_key`, `allow_remote`, `dim`); `base_url` and
  `model` are required even when `enabled` is false there. The fixture texts and
  queries (public, from this repository) are sent to that endpoint. This is the
  gate measurement. `--config` without `--hybrid` is a usage error.

The gate (spec S3 §6.5) holds when every check passes:

| Check | Rule |
| --- | --- |
| `recall_at_5` | hybrid ≥ lexical |
| `mrr` | hybrid ≥ lexical |
| `superseded_leak_tasks` | hybrid = 0 |
| `none_without_expected` | hybrid ≥ lexical (tasks without an expected record answered `none`) |
| `fallback_tasks` | hybrid = 0 (a fallback would measure the lexical path) |
| `search_p95_ms` | hybrid < 100 ms without the query vector, on the fixture corpus |

A check no task can fail is printed as `not exercised (0 tasks)` (`status` in
JSON, with `gate.not_exercised` counting them) and does not decide the verdict,
which then reads, for example, `PASS (1 check not exercised)`. On the authored
fixtures every task expects a record, so `none_without_expected` is not
exercised; the fixtures stay unchanged because the baseline is pinned to them.

The p95 bound at 10,000 records is a separate test that builds a synthetic
corpus (384 dimensions, `hash-v1`) and is skipped unless asked for:

```sh
BRAIN_HYBRID_BENCH=1 go test ./eval -run TestHybridLatency10k -count=1 -v
```

The real-query set needs the owner's corpus. It is measured with
`brain eval --corpus <copy> --tasks eval/realqueries.json` on a copy of the data
directory ([below](#a-question-set-against-a-real-corpus)), not by the fixture run.

Measured on 2026-12-07 (development machine, Windows, fixtures of digest
`d2c0bc15…`, loopback embedding server):

| | lexical | hybrid, `hash-v1` | hybrid, `all-minilm` (384) |
| --- | --- | --- | --- |
| recall@5 | 0.968 | 0.968 | 0.968 |
| MRR | 0.948 | 0.948 | 0.948 |
| superseded leak | 0/13 | 0/13 | 0/13 |
| search p95 (without the query vector) | 4.7 ms | 6.8 ms | 8.5 ms |
| query vector p95 | | below timer resolution | 7.2 ms |
| fallback tasks | | 0 | 0 |
| gate | | PASS (1 check not exercised), not a gate measurement | **PASS (1 check not exercised)** |

On these fixtures hybrid returns the same top 5 as lexical for every task with
both embedders: the vector side neither helps (paraphrase recall stays 0.88) nor
hurts. At 10,000 records the hybrid search without the query vector measured
p95 56.2 ms (68.8 ms with `min_similarity: 0`, every nearest vector loaded);
lexical p95 was 14.7 ms.

The real-query set was measured on 2026-12-07 on a copy of the owner's data
directory (5,165 indexed records, 30 questions, `all-minilm` with 384
dimensions on a loopback llama.cpp server):

| | lexical | hybrid |
| --- | --- | --- |
| recall@5 | 0.967 | 0.967 |
| MRR | 0.933 | 0.933 |
| search p95 (without the query vector) | 48.8 ms | 78.4 ms |
| query vector p95 | | 10.1 ms |
| fallback tasks | | 0 |
| gate | | PASS (1 check not exercised) |

Hybrid found the same 29 of 30 answers at the same ranks, and the one missed
answer stayed missed. On this set it adds latency and finds nothing more, so
hybrid stays off by default. Two limits of this measurement:

- The model is English-first, and part of the corpus is Russian. Two
  multilingual models were measured afterwards, see below.
- 3,321 of 5,152 record texts were cut to 600 runes by a proxy in front of the
  server. The measurement was taken before the engine handled this case: it
  sent up to 2,000 runes for a record, and llama.cpp rejects an input above the
  model's 512-token window with HTTP 500 instead of truncating it, which
  stopped the run. The engine now shortens and retries such a text (see
  [embeddings.md](embeddings.md#limits)).

Two multilingual models were measured on 2026-12-07 with the released 0.32.0
on a fresh copy (5,186 indexed records, the same 30 questions, a loopback
Ollama server, no proxy; the machine ran other work at the time):

| | lexical | hybrid, `bge-m3` (1024) | hybrid, `paraphrase-multilingual` (768) |
| --- | --- | --- | --- |
| recall@5 | 0.967 | 0.967 | 0.967 |
| MRR | 0.933 | 0.933 | 0.933 |
| search p95 (without the query vector) | 77.0 and 83.3 ms | 195.5 ms | 173.3 ms |
| query vector p95 | | 308.2 ms | 135.2 ms |
| fallback tasks | | 20 | 0 |
| gate | | FAIL (fallbacks, p95) | FAIL (p95) |

Neither model finds an answer that lexical misses. `bge-m3` needs more than
the 300 ms query-vector timeout on 20 of 30 questions, so those searches fall
back to lexical. Hybrid stays off by default; the latency figures are from a
loaded machine and are not a clean latency measurement.

The run was repeated the same day with the fixed engine, directly against the
server and without the proxy (5,172 indexed records by then): 5,128 records
were embedded, the server rejected 8 requests in the whole run, and the result
was the same for lexical and hybrid search: recall@5 0.967, MRR 0.933, the
same 29 of 30 answers. Search p95 was 45.4 ms and 50.0 ms. The latency of the
two runs differs more than lexical and hybrid differ within one run, so the
latency figures are an order of magnitude, not a comparison.

## A question set against a real corpus

`--corpus` and `--tasks` run a JSON question set against the curated records of
an existing data directory, with the same metrics, the same lexical and hybrid
columns and the same gate as the fixture run. It answers two questions the
fixtures cannot: whether hybrid search helps on real records, and whether the
brain answers real questions as well as the tool a store is migrated from
(stage M3 of the S8 migration).

```sh
brain eval --corpus /path/to/a/copy --tasks questions.json
brain eval --corpus /path/to/a/copy --tasks questions.json --project lv24-brain --limit 10
brain eval --corpus /path/to/a/copy --tasks questions.json --hybrid                      # hash-v1, not a gate measurement
brain eval --corpus /path/to/a/copy --tasks questions.json --hybrid --config brain.yaml  # the gate measurement
brain eval --corpus /path/to/a/copy --tasks questions.json --json
```

`--corpus` and `--tasks` come together, and neither goes with an explicit
`--fixtures`. `--project` keeps the tasks of one project; `--limit N` runs the
first N of the remaining tasks. A directory without a `projects` directory is
refused, and so is a `--project` that matches no task.

Each task runs the search use case of `brain search` for one project, with
the same defaults except the limit: the top 5 hits are scored (`brain search`
shows 20 by default), and `--hybrid` switches hybrid on per task instead of
reading `search.hybrid`.

### What is indexed

The corpus index holds the curated Markdown kinds the live index holds:
project states, notes, decisions, attempts, handoffs, ideas, memos, sessions
and takeaways, read with the same rules the live reindex applies. Connector
dumps (`mail/`, `github/`, `gitlab/`) and raw connector items are not read:
they can hold mail and connector data, and a question set about curated
memory should not depend on them. Default search shows only some of these
kinds (memos, sessions and takeaways need an explicit kind filter), but every
indexed document counts in the BM25 term statistics, and because dumps and raw
items are missing those statistics differ from the live index; on a data
directory with many dumps the ranking of curated records can differ from a
live `brain search`. Text output prints this as a `scope:` line; JSON lists it
as `run.indexed_kinds` and `run.excluded_kinds`.

### Task file

The format is backward compatible with `eval/realqueries.json`:

```json
{
  "version": 1,
  "source": "free text",
  "queries": [
    {
      "id": "q-release-keys",
      "project": "lv24-brain",
      "query": "How are releases signed?",
      "expected_id": "decision-lv24-brain-20261106-180908",
      "expected_ids": ["note-2026-11-07-release-keys"],
      "forbidden_ids": ["decision-2026-01-02-unsigned-releases"],
      "category": "identifier",
      "reference_hit": true,
      "note": "Why the label is correct."
    }
  ]
}
```

- `version` must be 1. Unknown keys are rejected at every level, so a typo
  cannot drop a label silently; the file holds one JSON document. A leading
  UTF-8 byte-order mark is ignored.
- `project` and `query` are required. `expected_id` and `expected_ids` merge;
  at least one expected id is required. `forbidden_ids` must not overlap them.
- `id` is optional; an unnamed task is reported as `task-<position>`. Ids are
  unique. `category` defaults to `retrieval`.
- `reference_hit` says whether the old tool answered the question; it feeds
  the parity verdict.
- Every expected and forbidden id must be an indexed document of the task's
  project: a record id, or `state:<project>` for the project state. A missing
  one is a labelling error, not a search miss: every such label is listed on
  stderr (and, with `--json`, on stdout as `label_errors` with `task`,
  `project`, `field` and `id`) and the command exits 1, so a stale label never
  looks like a miss.

### Read-only guarantee

The corpus is never written: no index, no `index/dirty`, no sidecar, no lock
file, no checkpoint, and no git command runs in it (the reindex asks git about
the temporary directory only). The path is resolved once (trimmed, made
absolute) and opened by a store constructor that creates nothing: it refuses
a directory whose `projects` directory is missing instead of recreating it.
The run reads through a read-only view of the Markdown store that offers the
read methods of the kinds above; every write method returns an error. The view
lacks the other optional store capabilities, so no index-repair lock is taken
next to the records and dumps, raw items, connector state and secrets are not
read. The index, the vector sidecar and every marker live in a temporary
directory, which is also the data directory of the use case. It is removed
after the index and the sidecar are closed, when the run ends, on an error and
on an interrupt (Ctrl-C cancels the run). That directory holds a full-text
copy of every indexed record, so a failed removal prints
`could not remove <dir>` on stderr after the report and the command exits 1.
Tests hash every directory and file of a synthetic corpus, including bait (a
`.git` directory, `brain.yaml`, a mail dump, a file under `dumps/`, a raw item,
an idea, a memo and a takeaway), before and after a lexical and a hybrid run,
and check that the temporary directory is gone after success, a labelling
error, an embedder failure and a cancelled run.

Run it on a copy anyway: a migration rehearsal (stage M2) works on a copy
with the git remote removed, and the parity set belongs to that copy.

### Hybrid with a real embedder

With `--hybrid --config <brain.yaml>` the embedder is the one of the
`embeddings` block, as in the fixture run, and the **record text of the
corpus** plus the queries are sent to that endpoint. The block is read as a
description of the embedder: the text is sent even when it says
`enabled: false`. The usual rules apply: a non-loopback `base_url` needs
`allow_remote: true`, https and the key from the secret store. Before the
first request the command prints one line on stderr with the scheme, host and
model (never the key). Without `--config` the built-in `hash-v1` runs and the
output says it is not a gate measurement.

Unreviewed (quarantined) records get no vector, as in the product; they can
only rank lexically and the hybrid header counts them as held. A record that
fails to embed stops the run; a query whose vector fails falls back to lexical
and counts in `fallback_tasks`, which fails the gate.

### Output

Text output prints numbers and record ids only: the metrics, the category
table, the run facts (documents indexed, index build and embed time), the
`scope:` line, one line per task (id, rank of the first expected id, hit or
miss, leaked forbidden ids; with `--hybrid` the same for the hybrid column),
the hybrid table and gate, and the parity verdict. It never prints a record
title, snippet or body. `--json` uses the envelope of the fixture run with
`corpus` and `tasks` instead of `fixtures`, and the report adds `run`
(`records_indexed`, `indexed_kinds`, `excluded_kinds`, `tasks_run`,
`index_build_ms`, `embed_ms`), `parity`, per-task `reference_hit` and, in the
hybrid column, `held`. The per-task JSON includes the hit ids and the query
text from the task file.

`--baseline` and `--write-baseline` work unchanged: `fixture_digest` holds the
digest of the task file, so editing the questions triggers the digest warning;
a change of the corpus does not. A baseline must cover every task, so
`--limit` and `--project` do not combine with either flag.

### Parity verdict

When at least one task has `reference_hit`, the report adds:

- `reference_recall`: the share of those tasks the old tool answered;
- the brain's recall@5 on the same tasks, for the lexical and the hybrid
  column;
- a verdict per column: `pass` when brain recall@5 ≥ `reference_recall` − 0.02,
  else `fail`.

Like the hybrid gate, the verdict is a report line and a JSON field; it does not
change the exit code. A `fail` needs the owner's sign-off or a fix before
stage M4.

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | the run finished (and matched its baseline, if given) |
| 1 | labelling error, task file error, setup error, baseline regression, or a work directory that could not be removed |
| 2 | usage error, including a `--corpus` without a `projects` directory and a `--project` that matches no task |

### Measuring `eval/realqueries.json`

```sh
brain eval --corpus /path/to/a/copy --tasks eval/realqueries.json
brain eval --corpus /path/to/a/copy --tasks eval/realqueries.json --hybrid --config embed.yaml
```

where `embed.yaml` holds only an `embeddings` block (for example `base_url:
http://127.0.0.1:11434/v1` and `model: all-minilm`). `TestRealQueries` (build
tag `realcorpus`, `BRAIN_DATA_DIR` set) runs the same runner, on the same
indexed population, and keeps its own 0.80 top-5 floor.

## Temporal and staleness tasks

Current-state tasks already exercise validity: records with `valid_to` and
`superseded_by` are filtered by the default search, so a stale decision cannot
rank and the leak rate stays 0. Historical questions use `as_of`:

```yaml
  - id: st-asof-sync-june
    query: "how does sync pull remote changes"
    category: as_of
    as_of: 2026-06-01T00:00:00Z
    expected: [decision-2026-03-02-cron-sync]     # current then
    forbidden: [decision-2026-09-12-bounded-rebase] # did not exist yet
```

When adding a temporal record, set `valid_to` on the old record and
`superseded_by` to the new id, plus `supersedes` on the new record; then add
both the current-state task and the `as_of` task. The harness validates the
cross-references and passes `as_of` to `app.SearchOptions.AsOf`, so it tests the
product, not fixture-side filtering.

## Licensing and scope

The fixtures are authored for this repository and covered by the repository
licence (Apache-2.0). No text or labels are copied from LoCoMo (CC BY-NC 4.0),
MemBench or MemoryAgentBench (no licence file), BEAM or τ-bench. Those are
deliberately not used in CI.

LongMemEval (MIT) is the only external benchmark considered, and only as a
future adapter: ingest each history as note records in a throwaway project, map
evidence session ids to `expected`, run retrieval-only, and score recall@10,
knowledge-update correctness (latest fact in the top 5, superseded fact absent
or marked) and abstention for `_abs` questions. No adapter or dataset is
shipped in this release; the fixture interface above is the contract it would
target.

## CI

`go test ./eval ./cmd/brain -count=1` is deterministic and suitable as a
blocking job. The metric run is documented as **non-blocking** because latency
is machine-relative and a quality baseline should inform, not block, unrelated
changes. This snippet is documentation only; WB-1.9 does not add a workflow or
any paid CI service. If added to the existing `ci.yml`, it uses the same free
GitHub-hosted runner minutes as the other jobs:

```yaml
  eval:
    if: github.event_name == 'push'
    continue-on-error: true
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - run: go test ./eval ./cmd/brain -count=1
      - run: go run ./cmd/brain eval --fixtures eval/fixtures --baseline eval/baseline.json --json
```

Do not make the metric job required until the baseline has been stable across
two machines for a week.
