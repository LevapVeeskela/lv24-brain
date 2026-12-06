# Context budget

`brain context` and the `brain_context` MCP tool return one curated answer for
a task. The answer is packed in ordered layers under a single token budget, so
a large brain cannot flood an agent prompt and a small one still gets the state
first.

## Layers

Layers are filled in order: state and handoff first, then the records that match
the task, then the curated background. A layer's cap is a **share of the total
budget**, so the same packer behaves for 500 and 32 000 tokens; a layer may
borrow the part of an earlier share that was left unused, which makes the caps
fungible.

| # | Layer | Contents | Share of the budget |
|---|---|---|---|
| 1 | `core` | project state, next action, open questions, latest handoff, review findings | 25 % |
| 2 | `query` | search-v2 hits for the task, plus failed attempts matching it | 35 % |
| 3 | `decisions` | current and pinned (accepted) decisions not already in the query layer | 20 % |
| 4 | `attempts` | recent attempts and their outcome not already in the query layer | 12 % |
| 5 | `linked` | 1-hop `[[...]]` neighbours of the packed records, same project only | 8 % |

The default total is **6 000 tokens**. The maximum a caller may request is
**32 000**.

The core layer is never dropped: if it alone exceeds its share, its prose is
truncated with a `(truncated)` marker and `truncated[]` gets an entry with
`id: "core"`. Everything else follows one rule: **a record is never split**.
There is no fixed record count: the budget decides how many records of a layer
fit, so a large budget returns every matching record.

### Lessons layer

Besides the shared layers, the answer carries a `lessons` layer: accepted
takeaways (spec S2 §8) of the project and global ones whose trigger or
recommendation match the task, in lessons order (negative first). It works like
the ideas pointer, with a fixed cap rather than a share:

- **Cap:** `min(400, round(10 % of the total budget))` tokens, so 100 tokens at a
  1 000-token budget and 400 tokens from 4 000 up; at most 5 lessons. A total
  budget below 1 000 has no lessons layer.
- **Placement:** the tokens are reserved before the other layers are packed, and
  the section sits right after `core` in `sections[]` and in the Markdown. The
  total never exceeds the budget.
- **Eligibility:** the same as the session-start `## Lessons` block. Each index
  hit is read back from the takeaway store, so a stale index row (a takeaway
  retired, rejected, edited or removed since indexing) injects nothing; a
  proposed takeaway, another project's, and with `security.quarantine_agent` an
  agent takeaway only auto-accepted, never appear. A harness-scoped lesson
  needs the matching harness; no surface of `brain context` (CLI, MCP,
  local API) passes a harness, so harness-scoped lessons appear only in the
  session-start block, never here.
- **Ranking:** lessons matching every term of the task (strict hits) always come
  before lessons matching only some (relaxed hits); within each group the
  lessons order applies, then the groups are joined and capped at 5. With three
  or more task terms a relaxed hit must match at least two of them, so a
  heavily seen lesson sharing one word never outranks or displaces a lesson
  that matches the whole task.
- A lesson is never cut: lessons that do not fit the cap are dropped whole from
  the end.
- **Absent, never an error:** in server mode, without an index, with
  `reflection.mode: off`, or when nothing matches. A search failure adds a
  `skipped` entry and the rest of the answer is unchanged.
- `--explain` adds `lessons: <tokens>/<cap> tokens, <n> lessons` after the
  `core` line; `--json` and `brain_context` carry `lessons[]` with only `id`,
  `polarity`, `trigger` and `recommendation`, each one line, sanitised and
  capped like the Markdown block.

## Truncation policy

- A record that does not fit the remaining room in its layer is skipped whole
  and listed in `truncated[]` as `{id, section, reason}` and in `excluded[]` as
  `{id, kind, reason, score}`.
- The Markdown summary ends every layer that left records out with
  `- … N more dropped (over-budget, lower-rank)`: the count and the distinct
  reason codes, in a fixed order. A layer that packed nothing still prints its
  heading and that line when the budget dropped its candidates.
- The query layer also prints `- … N lower-ranked omitted` when it kept near
  misses (see below). The text answer reports their count, not their ids.
- Because candidates are ordered best first, the tail of a layer is what gets
  dropped: lowest score first, then oldest update, then id. A very large
  high-score record can be skipped while smaller lower-score records still fit;
  the reason names the token need and the room left.
- The rendered answer is measured after packing: if it would still exceed the
  budget (a marker line, an empty-section placeholder), the lowest-priority
  packed records are dropped until it fits. The budget is a hard limit.
- Duplicates never appear twice: a decision or attempt selected for the query
  layer is not repeated in the background layers, and a linked record already
  present is skipped.
- The `linked` layer only exists when the earlier layers left room; its store
  lookup is skipped entirely when they did not.
- Raw-zone excerpts (`--raw`) are outside this accounting: they are opt-in,
  grant-gated and untrusted, and are added only when the curated context is
  thin.

## Exclusions and near misses

Every record that did not make the answer carries a stable reason code. The
same code appears in JSON `excluded[].reason` and in the Markdown dropped line,
so a reader can tell a filtered record from a budget cut.

| Code | Meaning |
|---|---|
| `over-budget` | the record did not fit the room its layer had left. |
| `lower-rank` | the record matched but ranked below a record that fit. |
| `superseded` | the record's validity ended: an approved supersede or an explicit invalidation. `--include-superseded` / `--all-time` keeps it. |
| `stale` | outside the `--since` window. |
| `quarantined` | untrusted provenance; `--include-unreviewed` keeps it. |
| `other-owner` | a `[[...]]` neighbour that resolves outside the curated project; only same-project links are followed. |
| `other` | fallback for a truncation written before the codes existed. |

The default answer is current knowledge. A record whose validity ended — by an
approved supersede or by an explicit invalidation — is filtered before packing,
so it consumes no budget. `--include-superseded` / `--all-time` opens the
archive; the list API names the filter `include_invalidated` and context uses
the same validity filter. `--as-of` takes precedence and selects the record set
valid at that instant. `brain_context` over MCP has no archive switch: it always
answers with current records. An invalidated record keeps its file and text, and
`brain record show` still reads it by id; the archive is history, not trash.

`brain context --json` and `brain_context` return two record-level lists beside
`truncated[]`:

```json
{
  "excluded": [
    {"id": "decision-2026-11-02-cache", "kind": "decision",
     "reason": "superseded"},
    {"id": "note-2026-11-10-cache", "kind": "note",
     "reason": "lower-rank", "score": 0.62}
  ],
  "excluded_total": 12,
  "near_misses": [
    {"id": "note-2026-11-10-cache", "kind": "note",
     "reason": "lower-rank", "score": 0.62}
  ]
}
```

- `excluded[]` is the record-level view of `truncated[]`: one entry per record,
  with the layer's code and the score at the moment it was dropped. A record
  rejected before ranking has no score (zero).
- `excluded_total` is the honest count before the transport caps the list at 50
  entries. `total_truncated` still counts truncations, including block-level
  ones (`core`, `summary`).
- `near_misses[]` keeps at most three records from the query layer that only
  missed the cut (`over-budget` or `lower-rank`), best first, with their
  positive score. It is the list a reader would ask about next; more than three
  is noise.
- `truncated[]` keeps its own cap of 20 entries and its raw detail strings, so
  an older client still reads the same field.

## Ordering

The ordering is deterministic:

1. layer order (`core`, `query`, `decisions`, `attempts`, `linked`);
2. within a layer, score descending;
3. then `updated_at` descending;
4. then id ascending.

Two runs over the same store and clock produce the same sections, tokens and
summary.

## Path signal

A task usually names work in one checkout, and a decision often names the files
it governs (`brain decision ... --paths`). The path signal adds a small bonus to
query-layer decisions whose `paths` overlap the files changed in that checkout.

The signal is **off by default**. Enable it with `BRAIN_RANKING_PATHS=1` (also
`true`, `yes` or `on`; any other value leaves it off). The YAML key
`ranking.paths` is the intended configuration spelling but is not wired in
0.27.1: only the environment switch has an effect.

When the switch is on, the engine reads the checkout that owns the resolved
project:

- `git diff --name-only HEAD` plus untracked
  `git ls-files --others --exclude-standard`;
- the current branch from `git rev-parse --abbrev-ref HEAD`;
- two seconds for both reads, at most 2 000 changed files.

Paths are normalized to the project checkout, lowercased and compared as slash
paths. A directory that is not a repository, a missing git binary or a timeout
produces no signal and no error. The read is skipped entirely when no record in
the catalog carries `paths`.

Only decisions carry `paths` in 0.27.1, and only candidates in the **query**
layer are rescored. The background decisions layer keeps its status-based score.
The bonus is additive and capped at **0.05** per record. The strongest matching
tier wins:

| Tier | Bonus | Match |
|---|---|---|
| exact | 0.05 | a decision path is a changed file |
| directory | 0.03 (0.6 × cap) | a decision path is a changed file's directory or an ancestor |
| branch | 0.013 (0.25 × cap) | a decision path shares a word of at least three letters with the branch name |

A default branch (`main`, `master`, `trunk`, `develop`), a detached HEAD and a
branch with no word of three letters contribute no branch match. The bonus is
folded into the score before sorting, and the sum is rounded to three decimals,
so the printed score and the order agree.

`--explain` reports the switch and every contribution:

```text
paths: on, 12 changed files, branch feature/ret-5
paths: decision-2026-11-19-paths +0.050 exact internal/app/context.go
paths: decision-2026-11-19-paths +0.030 dir internal/app
paths: decision-2026-11-19-paths +0.013 branch feature/ret-5
```

JSON adds `path_signal` to `records[]` and `failed_attempts[]` when the bonus is
non-zero; the same value travels through `brain_context`. `sections[].records[]`
carry the adjusted `score` but not the separate field, and the `paths:` lines
are in `explain[]` only when `explain` is requested. The signal never changes a
record's preview or token count, and it does not change the layer caps.

## Token counting

Tokens come from `internal/textbudget`: Latin text packs about four characters
per token, while Cyrillic, Greek, CJK, Hangul and the other dense scripts pack
about two. The estimate is deliberate and dependency-free: a budget is a limit
to respect, not a billing figure. The rendered Markdown line of each record is
what gets counted, so the budget and the printed answer cannot drift apart.

## Since and as-of

`--since` compares the record's **content** change time, not its revision.
`content_updated_at` in the frontmatter moves only when the title, body or tags
change; review, snooze, supersede links, validity and merge bookkeeping rewrite
the file without changing the text, so they do not make a record recent. A
redaction that actually rewrites the text is a text change and does move it.
Records written before the field existed fall back to `updated_at`. Search,
`brain context` and `brain record list` use the same rule.

`--as-of` selects the records and the handoff valid at that instant. State and
review findings have no history: `state_as_of` is `"current"` in JSON and the
text summary prints one warning line, so a past-instant answer never pretends
the state was historical.


## Surfaces

### CLI

```sh
brain context "add retry to sync push" --budget 6000
brain context "add retry to sync push" --budget 6000 --explain
brain context "add retry to sync push" --json
```

- `--budget` is the total token budget. `0` selects `context.budget` from
  `brain.yaml`, then the 6 000 default.
- `--explain` prints the per-layer table (`core: 240/500 tokens, 3 records`,
  `total: 1200/6000 tokens, 4 dropped`). With `--json` the same lines are in
  `explain[]`.
- `--json` returns `budget`, `total_tokens`, `sections[]`
  (`name`, `cap`, `tokens`, `records[]` with `id`, `kind`, `title`, `path`,
  `tokens`, `score`), `truncated[]` (at most 20 entries), `total_truncated`,
  `excluded[]` (at most 50 entries), `excluded_total`, `near_misses[]` (at most
  3), `state_as_of`, and `quarantined_count`. With the path signal on,
  `records[]` and `failed_attempts[]` also carry `path_signal`, and
  `explain[]` carries the `paths:` lines.
- `--include-unreviewed`, `--as-of`, `--include-superseded`, `--all-time`,
  `--kind`, `--since` and `--raw` keep their meaning. Quarantined and ended
  records (superseded or invalidated) are filtered before packing, so a filtered
  hit cannot consume budget.

`brain open` uses the same packer for its full summary (state + handoff +
recent decisions + recent attempts). `brain open --brief` stays state-only.

### Configuration

```yaml
# brain.yaml
context:
  budget: 6000   # tokens; 0 or omitted selects the default
```

The value is validated: negative and above 32 000 are configuration errors.

### MCP

`brain_context` takes `budget` (default 6 000, max 32 000) and `explain`
(boolean). Its structured result carries the same `sections`, `truncated`,
`total_truncated`, `excluded`, `excluded_total`, `near_misses`, `state_as_of`,
`total_tokens` and `quarantined_count` fields as `--json`; `truncated[]` is
capped at 20 entries, `excluded[]` at 50 and `near_misses[]` at 3, while
`total_truncated` and `excluded_total` keep the full counts. A bad budget is a
validation refusal, not a silent clamp. Ranked records carry `path_signal` when
the switch is on; `explain[]` carries the `paths:` lines. `brain_context` has no
archive switch and always answers with current records.

## Tuning

| Goal | Change |
|---|---|
| A model with a small window | lower `--budget`; core and query come first, so the state and the task hits are still there |
| More task-specific hits | raise the total: every layer's cap is a share of it, so all caps grow together |
| Less background noise | pass `--kind decision` (or `note`/`attempt`) to skip the other background layers |
| A larger curated baseline | raise `context.budget`; 12 000–16 000 is a comfortable ceiling for one task |
| Debugging a drop | run `--explain` and read `excluded[]` / `near_misses[]`; the code says whether a filter or the budget dropped it |
| Prefer decisions about the files you are changing | set `BRAIN_RANKING_PATHS=1`; the bonus is capped at 0.05, so it reorders near-ties rather than replacing relevance |

Because the caps are shares, raising the total raises every cap with it. A layer
that does not spend its share does not waste the tokens: the unused part is
borrowed by the next layer, and only what no layer packs stays free. A record
that is still dropped did not fit the room its layer had; the reason names the
need and the room left.
