# LV24 Exchange Format (LvEF v1)

Curated records can be moved between brain instances with `brain export` and
`brain import`.

## Export

```powershell
brain export --out <dir-or-zip> [--project <id>] [--since <RFC3339>]
             [--include-ideas] [--include-memos] [--include-sessions] [--json]
```

Writes `manifest.json`, `records.jsonl`, `projects.jsonl` and
`tombstones.jsonl` (empty in v1). Records are state, note, decision, attempt
and handoff by default. Ideas and memos are opt-in kinds: `--include-ideas`
adds live ideas and `--include-memos` adds live (not trashed) memos, which are
personal notes and stay out otherwise (see [memos.md](memos.md)).
`--include-sessions` adds session records (metadata, counters, the reflection
`outcome` and `outcomeNote` when set, and summary); the machine-local event
logs and harness transcripts are never exported.
Ordering is deterministic and LF-terminated.

## Import

```powershell
brain import --from <dir-or-zip> [--dry-run] [--json] [--create-projects]
```

Import is idempotent by content hash. Existing records with identical content
are reported as `unchanged`; differing content is reported as `conflict` and
never overwritten. Missing projects are created only with `--create-projects`.
Idea and memo lines in a bundle are imported with the same create-only rule on
a local or git store: an id already stored with the same content is
`unchanged`, other content under that id is a `conflict`, and a line the store
cannot hold (server mode, an invalid record) is skipped and reported.
Session lines follow the same rule, compared without `updated_at` (the store
stamps its own revision on write); the same harness session already stored
under another id is a `conflict`. An engine older than 0.30 does not know the
`session` kind: it imports the records that sort before the first session line
of a project, then stops with `unknown kind session` and marks the import run
`failed`. Export with `--include-sessions` only for 0.30 or newer engines.
Skips, conflicts and quarantined rows are reported but are not treated as
failures (exit 0 unless a real read/write/system error occurs).

0.21.1 parallel-write hardening: imports take a global import lock when the
store can serialize runs, compute a staged plan before publishing, write an
import manifest under `backups/import-*` when a data directory is available, and
report reruns idempotently without leaving ambiguous partial state.

## Round trip

`export -> import -> export` is byte-identical for the same data. Zip
containers use store/deflate only and are guarded against path traversal and
zip bombs.
