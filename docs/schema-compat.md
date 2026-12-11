# Schema compatibility and engram fields

This page documents the additive record fields introduced for engram
compatibility, the topic-upsert rules, the scope values and the opt-in prompt
zone. The data schema stays **`schema_version: 1`**: every field below is
optional, omitted when it has its default value, and a file written by this
engine is still valid for an older one that ignores unknown keys.

See also: [architecture](architecture-deep.md), [security](security.md),
[runbook](runbook.md).

## Record fields

`Note`, `Decision`, `Attempt` and `Handoff` share the same optional
classification.

| Frontmatter key | Type | Default | Meaning |
|---|---|---|---|
| `subtype` | string, ≤120 characters, one line | empty | Free-form record subtype. The engram observation type maps here: `architecture`, `bugfix`, `discovery`, `session_summary`, `feature`, `policy`, ... |
| `scope` | `project` \| `personal` \| `global` | `project` | Where the record applies. The default is omitted from the file, so an old record is project-scoped. |
| `topic_key` | string, ≤120 characters, lowercase | empty | Stable identifier of an evolving topic. Empty means the record is append-only. Normalized: trimmed, lowercased, runs of spaces and `_` become `-`; letters, digits and `- . / :` are allowed. |
| `occurrences` | integer ≥1 | `1` | How many topic writes the record represents. Written only when greater than one and only changed by a topic upsert. |
| `source.external_id` | string | empty | External identity of an imported record (for example `engram:<sync_id>`). `source` already existed on notes, decisions and attempts; handoffs now carry it too. It is the record's **primary origin**. |
| `source.external_ids` | list of `{system, id, first_seen}` | omitted | Further origins of a record known in several external stores (0.32, the identity map). Omitted when empty, so a record without one is written byte for byte as before. See [Identity map](#identity-map). |

Note frontmatter is stored in the JSON marker line of the daily notes file;
decisions, attempts and handoffs store the same keys in YAML frontmatter. The
keys and their meaning are identical in both encodings, except that the note
marker keeps the existing camelCase spelling of `source` (`externalId`) that
notes have always used.

A record written before these fields existed has no keys, reads with the
documented defaults, and is never rewritten just because it was read.

## Identity map

One record can come from several external stores (the same memory in an
Engram database and in a vector store). `source.external_id` (with
`source.connection_id`) stays the primary origin, written and read exactly as
before; `source.external_ids` lists the further origins:

```yaml
source:
  connection_id: chroma-main
  external_id: c-1
  external_ids:
    - system: engram
      id: engram:2f6c
      first_seen: "2026-11-01T08:00:00Z"
```

In the note marker the same list is `source.externalIds` with
`{system, id, firstSeen}`.

- **system** uses the connection id alphabet (lowercase `a-z`, `0-9`, `-`, at
  most 64 characters). The system of the primary origin is derived: the
  connection id when set; otherwise the prefix before the first `:` when the id
  is `<slug>:<rest>` and not a URL (`engram:<sync_id>` is `engram`); otherwise
  `unknown`.
- **id** is one line of valid UTF-8, at most 1024 bytes.
- **first_seen** is RFC 3339 UTC in whole seconds and may be absent. The
  primary origin's first sighting is `source.observed_at`.
- At most **32** listed origins; no entry may repeat another or the primary
  origin. A malformed list makes the file a validation problem that names its
  path, like any other bad frontmatter.
- `brain record merge` unions the origins of every merged record into the
  survivor (survivor first, no duplicates, earliest `first_seen` kept) and
  refuses a merge that would exceed 32 before writing anything. The plan and
  its `--json` mark the primary origin like `brain record show`.
- A survivor without a source gets one built from the first merged origin: it
  becomes the primary origin when its id derives its system (`engram:<id>`),
  or its system is written as `connection_id`. The exception is an origin of
  system `unknown` whose id looks like `<slug>:<rest>` (an id the primary
  rule would read as another system): it stays in `external_ids` and the
  source has no primary origin (a **list-only source**). This arises only from
  merging into a record without a source; importers and promote always write
  a primary origin. An engine older than 0.32 rejects such a file as a
  validation problem (its `source` has no `url` and no `external_id`).
- The `lv24-notes` merge driver keeps the union of both sides' origins when
  both sides hold the same note. Only the origin keys of the marker's
  `source` change; unknown keys in the marker and in `source` keep their
  bytes. When the union would exceed 32, the driver keeps "ours" and writes a
  conflict record to `merge-conflicts/` naming the note id and every origin
  that was not added, so nothing is dropped silently.
- Times in a note marker are read in any RFC 3339 form and normalised to UTC
  whole seconds, like frontmatter.
- The local index projects every origin into the `external_ids` table
  (schema version 14); `brain record show` prints them.
- **Server mode** does not store `source` at all (no Postgres column), so
  neither the primary origin nor the list travels to a server; there is no
  migration in 0.32. LvEF bundles (`brain export`/`brain import`) carry the
  list, and an older engine ignores the unknown field and keeps the primary
  origin.
- **Older engines drop the list on rewrite.** An engine older than 0.32 reads a
  file with `external_ids` but does not know the key, so it drops
  `external_ids` whenever it rewrites that record or note marker: pin,
  validity, relations, `brain record merge`, a topic upsert. The primary
  origin survives. Upgrade every machine that shares a data repository to
  0.32 before any importer writes origin lists.

## Imported relations

`brain unify relations` writes only relation values every engine since 0.18.0
reads. Every engine validates each relation entry when it reads a record, and
an entry it does not know hides the record from listings, search and the index;
for a note, the whole daily notes file fails to parse and is later moved aside
as `.corrupt-…` on that engine's next note write. Because data repositories are
shared between machines on different engine versions, the command writes:

| Field | Values written |
|---|---|
| `relation` | `relates_to`, `compatible`, `scoped`, `supersedes`, `conflicts_with`, `not_conflict` |
| `status` | omitted (accepted) or `pending` |
| `verdict_by` | `human` or `agent` on an accepted relation; omitted on a pending one |
| `judged_at` | the store's judgment time on an accepted relation; omitted on a pending one |
| `reason` | at most 500 bytes; never empty on an accepted relation |
| `confidence` | 0 to 1, omitted when 0 |

No new key and no new value: an imported relation has no import marker, and
the run summary is what records the import. The rules of these values are
unchanged from the 0.18.0 tag through 0.29.0 and this release (checked in
`internal/domain/relations.go` and the fsstore relation codec); a test pins
the list so widening it is a deliberate compatibility decision.

## Topic upsert

A write with a topic key updates one record instead of appending a copy:

```bash
brain note --project lv24-brain --topic architecture/auth-model --body "..."
brain decision --project lv24 --topic architecture/storage --title "Use SQLite" ...
```

Rules:

1. The upsert form is a write with `--topic` and **no** explicit id and no
   `--supersedes`/`--superseded-by`. An explicit id or a supersede link is a
   normal create, so history is never rewritten silently.
2. Lookup is by `(project, kind, topic_key)`. The oldest matching record is the
   one updated; a legacy duplicate stays untouched and is reported by review
   and dedup like any other duplicate.
3. The stored current body is prepended to a `## History` section, newest
   first. History is bounded to **20 entries**; older entries are dropped.
   The current body is never history.
4. `occurrences` is incremented, `updated_at` moves to now, and `created_at`,
   the record id and provenance (`origin`, `reviewed`, `trust`, `source`) are
   preserved.
5. Validity, supersede links, typed relations and the decision status are
   preserved: an upsert changes text and classification only. Use
   `brain record status` to change a decision's lifecycle.
6. An identical body (ignoring surrounding whitespace) is a no-op: the stored
   record is returned and the CLI prints `(unchanged)`. Nothing is written.
7. Concurrent upserts of the same topic are serialized per
   `(project, kind, topic_key)` by the store lock, so two agents cannot both
   create the first record.

An upsert that finds no record creates one with `occurrences: 1` under the
same lock.

## Filters

`brain search`, `brain record list` and `brain context` accept:

| Flag | Values | Effect |
|---|---|---|
| `--subtype` | free text | keep records with exactly this subtype |
| `--scope` | `project`, `personal`, `global` | keep records with this effective scope |
| `--topic` | topic key | keep records with this normalized topic key |

Omitting a flag keeps the previous behaviour: no classification filter is
applied and every scope is searchable. The search index stores the fields as
derived columns (schema version 6) with indexes on `(project_id, subtype)`,
`(project_id, scope)` and `(project_id, kind, topic_key)`. Search ranking,
the context packer, review, dedup and relation logic are unchanged.

JSON search hits and record listings include `subtype`, `scope`, `topic_key`
and `occurrences` when set.

## Scopes

* `project` — the default; the record belongs to its project.
* `personal` — a record about the person, stored in the project it was written
  in.
* `global` — a rule that applies beyond one project.

Scope is a classification, not an access-control boundary. A scope filter
narrows a result set; it never grants or denies access to a project.

## Prompt zone (opt-in, local-only)

Prompts are the most sensitive text the tool can see, so they are disabled by
default.

```yaml
prompts:
  enabled: true
  retention_days: 30   # omit for 30; 0 keeps forever
```

```bash
brain prompt save --project lv24-brain --text "..." [--session <id>]
brain prompt list [--project lv24-brain] [--limit 20] [--json]
```

Privacy guarantees:

1. Prompts live in `projects/<id>/prompts/YYYY-MM-DD.md` with
   `visibility: local` in the frontmatter.
2. A `projects/<id>/prompts/.gitignore` containing `*` is written and
   repaired on every save, so `git add --all` cannot publish a prompt.
3. `CurrentRevision` skips the prompt directory: saving a prompt does not
   change the data revision and cannot make a sync commit it.
4. Prompts are not records: they are not listed by record commands, not
   indexed by the search index, and never returned by `brain search`,
   `brain context`, `brain bootstrap` or MCP tools.
5. `brain prompt save` and `brain prompt list` refuse with a validation error
   while `prompts.enabled` is false.
6. `brain doctor` reports whether the zone is enabled, that it is local-only,
   the retention window and how many prompts are older than it. Retention is a
   report: nothing is deleted automatically.

The prompt zone exists only in local and git mode. Server mode has no prompt
store, so the commands report that the feature is unavailable.

## Project registry consent

Each entry in `registry.json` (`version: 1`) accepts an optional `dataset` key:

| Key | Values | Default | Meaning |
|---|---|---|---|
| `dataset` | `allow` \| `deny` | omitted (`deny`) | Whether `brain dataset build` may read the project's data in `local` and `git` modes (`brain project set <id> --dataset allow\|deny`). |

Compatibility guarantees when a data repository is shared across machines:

1. **Fail closed on read.** An absent `dataset` key or any unknown non-empty value reads as `deny`.
2. **Older engines still read the registry.** An older engine ignores the unknown `dataset` key when
   loading `registry.json`. If an older engine rewrites a project entry (for example during an
   unrelated `brain project set`), it drops the `dataset` key, which reads back as `deny` — acceptable
   because consent fails closed; re-run `brain project set <id> --dataset allow` if needed.
3. **Merge driver (`lv24-registry`).** Keeps `dataset` on merges. When both sides agree, the value
   stays; when one side changed consent relative to the common base (including an older engine
   dropping the key), that side wins; when two branches created the same project with `allow` vs
   `deny` (or absent) and no common base, the merge resolves to `deny` and writes a conflict record
   (`<id>-dataset`). See [datasets.md](datasets.md).

## Idea backlog keys (0.33)

Three optional top-level YAML mappings on an idea file (`projects/<id>/ideas/<id>.md`), each
omitted when unset, so an idea without them is written byte for byte as before. No
`schema_version` change.

| Frontmatter key | Fields | Written by |
|---|---|---|
| `claim` | `session`, `harness`, `machine`, `at` (RFC3339), `from` (status before `start`: `open` or `someday`) | `brain idea start`; cleared when the idea leaves `doing` |
| `completion` | `session`, `harness`, `commit` (7-64 hex), `by` (`owner` \| `agent`), `confirmed` | `brain idea done`, a status edit to `done`, `confirm`; cleared when the idea leaves `done` |
| `deferred` | `session`, `harness`, `why` (one line, ≤200 characters), `seen` (≥1), `last_seen_at` | `brain idea defer` |

No update path (CLI `edit`, MCP `update`, `PATCH /v1/ideas/{id}`) sets them.

Compatibility with 0.32.0 (established from the v0.32.0 sources, covered by
`TestIdeaBacklogKeysReadByV032Rules` in `internal/adapters/fsstore`):

1. **Read.** 0.32.0 decodes idea frontmatter with plain `yaml.Unmarshal` into a fixed struct
   (`internal/markdown.Parse`: "unknown keys are ignored") and checks only
   `schema_version <= 1`. A file with the three keys reads exactly as the same file without them.
2. **Rewrite.** 0.32.0 renders an idea from its struct, so a status or field edit by an old engine
   drops the three keys. The idea stays valid; it loses its claim (the item is free again), its
   completion record (it reads as an old-style done idea) or its deferred marker (it reads as an
   ordinary agent-origin idea, still unreviewed through `provenance`).
3. **Merge.** 0.32.0 has no idea merge driver and no `.gitattributes` rule for ideas: git's line
   merge applies, so on a 0.32 machine the three new blocks merge as plain text. 0.33 adds
   `projects/*/ideas/*.md merge=lv24-ideas` (`brain merge-driver ideas`), a key-by-key three-way
   merge: a key changed on one side wins; keys that are only valid together merge as one unit
   taken whole from one side (`status` with `completed_at`, `completion_note`, `completion` and
   `claim`; `due_at` with `due_date` and `remind_before_minutes`); two claims keep the one with the
   later `at`; `deferred.seen` takes the larger value (at most 99); tags keep both sides' additions
   minus either side's removals; the body merges line by line. Any other key changed on both sides
   takes the later-updated side and writes a conflict record under
   `projects/<id>/ideas/merge-conflicts/` that names the kept side (`brain review` and
   `brain doctor` list it). The merged file is checked with the reader's own rules; a result the
   reader would refuse, or two edits of the same body lines, exits non-zero and git records an
   ordinary conflict, so the driver never writes an unreadable idea. Unknown keys survive. A clone
   whose git config lacks the driver falls back to the normal text merge.
4. **Downgrade.** A data repository whose `.gitattributes` names `lv24-ideas` and whose git config
   points the driver at an older `brain` binary (0.32 has no `merge-driver ideas`) gets exit 2
   from the driver: git keeps both sides as an ordinary conflict, nothing is lost.

Claim times (`claim.at`, the 3-day stale limit) come from each machine's clock; a skewed clock
makes a claim look younger or older than it is. Claims are advisory, so the limit is documented,
not enforced.
