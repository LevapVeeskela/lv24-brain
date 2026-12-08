# Migrating a memory or RAG store into the brain

This is the operator's runbook for moving one existing memory store into a brain, stage by stage
(stages M0 to M7 of spec S8,
[2026-12-07-s8-rag-consolidation-design.md](superpowers/specs/2026-12-07-s8-rag-consolidation-design.md)).
The commands are described in full in [import-memory.md](import-memory.md); this page puts them in
order, says what each output must show before you go on, and how to go back.

## Who this is for and what it does not do

- For the person who owns a data directory and wants an agent memory store (class A: Engram, mem0,
  memory JSON Lines, agent memory directories, a vector store used as memory) emptied into it.
- **Text and identity move, vectors do not.** Each memory becomes a Markdown record with
  `origin: import` and the store's id in `source`. Vectors live in a sidecar that each machine
  builds from the records; a stored vector is reused only when its space matches, otherwise the
  text is embedded again ([embeddings.md](embeddings.md)).
- **The old store is only read.** Every source opens its store read-only; the runbook works on a
  snapshot copy and proves with a fingerprint that the copy did not change.
- Each migrated memory goes through the review path: digest, proposal, promotion (quarantined),
  review.

What is not migrated:

- **Code indexes (class C).** A code graph or graph report is derived from code and can be
  generated again. Replace it with `brain code` where the language is covered (Go, TypeScript,
  JavaScript, Python; `graph.engine: native`, off by default, see [code-graph.md](code-graph.md));
  keep the old tool for other languages. Nothing is copied.
- **Product RAG (class D).** A vector store that a shipped product reads to answer its users is
  production data of that product. It stays where it is.
- **Document corpora (class B)** are not imported chunk by chunk. Read the source documents again
  through a content connector (`folders`, `web`, `confluence`, ...) and search them with
  `brain search --dumps`. This runbook does not cover that path.

## Before you start

1. **Engine.** You need the commands of engine 0.32: `brain unify verify`, `brain promote
   --source`, `brain record review --source`, `brain unify relations` and `brain eval --corpus`.

   ```sh
   brain version
   ```

   A release build prints its version: it must be 0.32.0 or newer. A build from source prints
   `brain 0.1.0 (commit dev, …)` because the version is only injected by the release build; in
   that case check that the commands exist: `brain unify relations --help` must print
   `Usage of unify relations:`, while an older engine prints `brain: unknown command "unify"`.
   (Do not rely on the exit code of `--help`.)

   Upgrade every machine that writes to the same data repository first: engines older than 0.32
   drop `source.external_ids` when they rewrite a record ([release-0.32.0.md](release-0.32.0.md)).

   Engine 0.33 adds what this runbook now relies on: the digest and the report recognise a memory
   that a record of **any** project already carries (`imported elsewhere`) or only a trashed
   record carries (`removed earlier`), `brain unify report` prints an overlap line and takes
   `--max-new`, and `brain promote --source` takes `--dismiss-duplicates`. With 0.32 these lines and
   flags do not exist and a store imported into another project is proposed again.
2. **Local or git mode.** Every migration command refuses server mode (exit 2), and a server-mode
   brain stores no `source` field at all. Run the migration on the machine that owns the data
   directory.
3. **One writer per data directory.** Do not run a second `brain` process that writes (another
   import, `brain sync` from a second shell, a second agent) against the same data directory while
   a stage runs. A new connection has `schedule="manual"`, so the background agent does not run it.
   Raw items, proposals and checkpoints are machine-local (they are git-ignored), so run every stage
   of one store on one machine.
4. **What never goes into the brain.** Secrets (tokens, passwords, `.env` values), personal data
   you have no reason to keep, and data that belongs to an employer. A store that holds an
   employer's data goes only into a brain whose data repository and server belong to that employer,
   or it stays ([security.md](security.md), spec S8 §9). Secrets in imported text are redacted on
   ingest, but do not rely on it: if the store holds secrets, clean or exclude it first.
5. **A rehearsal copy of the data directory.** The rehearsal (stages M2 and M3) runs on a copy
   whose git remote is removed, so nothing it writes can reach the shared data repository. The
   target folder must not exist yet (copying onto an existing folder nests the copy inside it):

   ```sh
   test -e /path/to/rehearsal && echo "rehearsal folder exists; stop"
   cp -a /path/to/brain-data /path/to/rehearsal
   git -C /path/to/rehearsal remote remove origin
   git -C /path/to/rehearsal remote -v          # prints nothing
   ```

   The copied `brain.yaml` still names the original directory in `data_dir`. Edit it in the copy
   so that it reads `data_dir: .` (a relative `data_dir` is resolved from the file's folder):

   ```sh
   sed -i 's|^data_dir: .*|data_dir: .|' /path/to/rehearsal/brain.yaml
   brain status --config /path/to/rehearsal/brain.yaml
   ```

   ```text
   mode: git
   data_dir: /path/to/rehearsal
   …
   ```

   Gate: `data_dir` is the copy. If it shows the original directory, stop and fix `brain.yaml` of
   the copy.

   **Every command of M2 and M3 carries `--config /path/to/rehearsal/brain.yaml`.** Do not rely on
   `BRAIN_CONFIG` or a `brain.yaml` in the current folder: an environment variable lasts for one
   shell, and a command without `--config` in a new shell would write to whatever configuration
   that shell resolves. `brain eval --corpus` is the exception: it takes the directory itself
   (`--corpus /path/to/rehearsal`), and its `--config` means something else (the embedder of a
   hybrid run).

   Never run `brain sync` on the copy. It would commit locally and then fail at `git fetch`
   (exit 1, "'origin' does not appear to be a git repository"), so nothing leaves the machine, but
   there is no reason to run it.

   PowerShell 7 (`pwsh`; tested with 7.6; Windows PowerShell 5.1 has no `utf8NoBOM` encoding):

   ```powershell
   $src = 'C:\path\to\brain-data'; $dst = 'C:\path\to\rehearsal'
   if (Test-Path $dst) { throw "$dst exists; remove it or pick another path" }
   Copy-Item -Recurse $src $dst
   git -C $dst remote remove origin
   git -C $dst remote -v                                   # prints nothing
   $yaml = "$dst\brain.yaml"
   (Get-Content $yaml) -replace '^data_dir: .*', 'data_dir: .' | Set-Content -Encoding utf8NoBOM $yaml
   brain status --config $yaml                             # data_dir: C:\path\to\rehearsal
   ```

6. **One connection maps a store to one project.** A connection has one project
   (`--project`); every memory it reads goes there, whatever project the store itself names (an
   Engram `project` column becomes a label, not a target). A store that holds memories of
   several projects therefore needs one of:
   - one connection per part a source setting can select (a file of `memory-jsonl`, a
     `collection` of Chroma or Qdrant), each with its own `--project` and, for the same provider,
     its own `--account`; for Engram, whose source reads the whole database, an Engram JSON export
     per project read by its own connection;
   - or `brain migrate --from engram --project-map <file>` ([import-engram.md](import-engram.md)),
     which maps Engram projects to brain projects in one step, without proposals.

   A memory that an earlier import already wrote into another project is not proposed again: the
   digest counts it as `imported elsewhere`, and the overlap line of `brain unify report` shows it
   before the digest (M2.3).
7. **A place for the evidence.** Keep the outputs this runbook asks you to save (fingerprints,
   counts, the parity set, the promotion JSON) in the private inventory of stores, never in the
   public engine repository and never as brain records.

## The worked example

One Engram SQLite store in WAL mode, read through a connection named `eng`, into project `demo`.
The outputs below come from a run of this runbook against a small synthetic store (7 observations,
one of them deleted, one too short to propose; 5 relations). The digest limit was also run against
a second synthetic store of 620 memories. Ids and paths are shortened or replaced.

| Placeholder | Meaning |
|---|---|
| `/path/to/engram.db` | the store where its tool keeps it |
| `/path/to/snapshot/engram.db` | the snapshot copy every connection reads |
| `/path/to/brain-data` | the real data directory (`<data-dir>`) |
| `/path/to/rehearsal` | the rehearsal copy of it |
| `<fingerprint>` | the store fingerprint recorded in stage M2 |
| `<live>` | the number of live memories, `items_live` of stage M2.3 |

## M0 Inventory

Goal: know the store before anything reads it.

1. Find the store, its size, the tool that owns it and who reads it (which agents, through which MCP
   server).
2. Assign a class (A to D, see above) and a decision: migrate, replace or stay.
3. Write the row into the private inventory with the owner of the data (personal or employer).

Gate: the owner approved the row. Operator step; there is no command.

Go back: nothing has changed.

## M1 Snapshot

Goal: a copy of the store that no tool writes to, and its hash.

1. Close the tool that owns the store (for Engram: stop its MCP server and close its CLI). A SQLite
   store with a `-wal`, `-shm` or non-empty `-journal` file beside it is in use.
2. Copy and hash it. For a SQLite store the safe copy is the SQLite backup API (`.backup` of the
   `sqlite3` shell): it copies a consistent state, WAL content included, even when a side file is
   left behind. The copy keeps the WAL journal mode in its header, so switch the copy to the
   rollback journal before anything opens it; otherwise the first reader creates `-wal` and `-shm`
   beside it and the source refuses it as in use:

   ```sh
   mkdir -p /path/to/snapshot
   sqlite3 /path/to/engram.db ".backup '/path/to/snapshot/engram.db'"
   sqlite3 /path/to/snapshot/engram.db "PRAGMA journal_mode=DELETE;"   # prints: delete
   ls /path/to/snapshot                                    # engram.db only
   sha256sum /path/to/snapshot/engram.db
   wc -c /path/to/snapshot/engram.db
   ```

   The snapshot then hashes differently from the original (the backup rewrites pages); the
   reference is the hash of the snapshot. A plain file copy works for a store that is not SQLite,
   or a SQLite store with no side file at all:

   ```sh
   mkdir -p /path/to/snapshot
   cp -p /path/to/engram.db /path/to/snapshot/engram.db
   ls /path/to/snapshot                                    # engram.db only
   sha256sum /path/to/engram.db /path/to/snapshot/engram.db
   wc -c /path/to/snapshot/engram.db
   ```

   ```text
   engram.db
   1f6af148…123b */path/to/engram.db
   1f6af148…123b */path/to/snapshot/engram.db
   ```

   PowerShell: `Get-FileHash -Algorithm SHA256 <file>` and `(Get-Item <file>).Length`.
3. Optional, for an Engram store: the counts of the snapshot, to compare with M2. Count distinct
   item ids, not rows: the source names an item by its sync id (`local-<row id>` without one), so
   two rows with one sync id are one item. Open it with the `immutable=1` URI. A plain
   `sqlite3 -readonly` open of a WAL-mode database creates `engram.db-wal` and `engram.db-shm`
   next to it (observed), and the source then refuses the snapshot as in use.

   ```sh
   sqlite3 'file:/path/to/snapshot/engram.db?immutable=1' \
     "SELECT count(DISTINCT coalesce(sync_id,'local-'||id)),
             count(DISTINCT CASE WHEN deleted_at IS NULL THEN coalesce(sync_id,'local-'||id) END)
        FROM observations;
      SELECT count(*) FROM memory_relations;"
   ls /path/to/snapshot                                    # still engram.db only
   ```

   ```text
   7|6
   5
   engram.db
   ```

   PowerShell: `sqlite3 "file:C:/path/to/snapshot/engram.db?immutable=1" "SELECT …"` (forward
   slashes in the URI), then `Get-ChildItem C:\path\to\snapshot`.

Gate: the snapshot folder holds the database file only, checked after the counts, and for a
plain copy both hashes are equal (a `.backup` snapshot hashes differently from the original by
design). Record size and SHA-256 of the snapshot.

When it fails: the tool was still writing. Close it and copy again. If the tool keeps its `-wal`
file even when closed, copy the database together with its side files to the snapshot folder and
fold them into the copy (this is what the engine's refusal message suggests):

```sh
sqlite3 /path/to/snapshot/engram.db "PRAGMA wal_checkpoint(TRUNCATE);"
ls /path/to/snapshot                                    # engram.db only
sha256sum /path/to/snapshot/engram.db
```

```text
0|0|0
engram.db
1f6af148…123b */path/to/snapshot/engram.db
```

In that case the original and the snapshot hash differently. The reference is the hash taken after
the checkpoint, and the gate is the same: no side file in the snapshot folder.

Go back: delete the snapshot folder.

## M2 Rehearsal: read, digest, promote, review on the copy

Goal: the whole import on the rehearsal copy, with every count reconciled. Every command carries
`--config /path/to/rehearsal/brain.yaml` (see [Before you start](#before-you-start)).

Gate at the start: `brain status --config /path/to/rehearsal/brain.yaml` shows the copy as
`data_dir`.

Then check the copy with `brain doctor --config /path/to/rehearsal/brain.yaml`. A `self-relations`
warning names records whose relation list still points at the record itself (left by a merge of
engine 0.32 or older; older engines hide the whole file, 0.33 ignores the relation): run
`brain doctor --fix --config /path/to/rehearsal/brain.yaml` once and check that the warning is gone.

Then build the search index of the copy, before the first report or digest:

```sh
brain index --rebuild --config /path/to/rehearsal/brain.yaml
```

The digest, `brain unify report` and `brain unify verify` look every memory up in the identity map
of that index (which record of which project already carries it). Without a built index, or with
one older than the data directory (its git HEAD moved since the last reindex, for any reason other
than `brain sync` of this engine: a `git pull`, a checkout, or a sync by an older engine against the
same index), they stop with exit 1 instead of proposing everything again, until `brain index
--rebuild`:

```text
brain digest: the identity map cannot recognise memories imported earlier: the search index was never built (or a schema upgrade emptied it); run brain index --rebuild and try again
```

A copy made with `cp -a` carries the index of the original; rebuilding it costs little and rules
out a stale one.

### M2.1 Add the connection and record the fingerprint

```sh
brain connection add engram --id eng --setting path=/path/to/snapshot/engram.db --project demo \
  --config /path/to/rehearsal/brain.yaml
brain unify verify --source eng --fingerprint --config /path/to/rehearsal/brain.yaml
```

```text
eng provider=engram account="" base-url="" projects=demo schedule="manual" publish=local-only backend=native
  last-run=never

brain unify verify — eng (engram)
fingerprint: 9bab3d42…8285
```

Save the fingerprint as `<fingerprint>`. It is not the file's SHA-256: it hashes the base name,
the size and the contents, so the same store hashes the same in any folder (the rehearsal and the
real run read the same snapshot and print the same value).

A data directory holds one connection per provider, base URL and account. A second Engram store
in the same data directory needs its own `--account <label>`; without it `brain connection add`
answers `conflict: connection "<new>" duplicates "eng"`.

### M2.2 Read the store twice

```sh
brain connection run eng --config /path/to/rehearsal/brain.yaml
brain connection run eng --config /path/to/rehearsal/brain.yaml
```

```text
source: engram
status: success
…
count indexed: 6
```

The second run must change nothing; `last_run_clean` checks that below.

### M2.3 Check the read before any proposal

```sh
brain unify report --source eng --config /path/to/rehearsal/brain.yaml
brain unify verify --source eng --config /path/to/rehearsal/brain.yaml
```

```text
CONNECTION  PROVIDER  PROJECT  READ  TOMB  DUP  ELSEWHERE  REMOVED  SHORT  SKIP  WOULD  NEAR (VEC)  PENDING  …
eng         engram    demo     6     1     0    0          0        1      0     5      0 (0)       0        …

eng: last run … (6 seen, 6 new or changed, 0 deleted); stage incomplete; overlap: 0 live in the project, 0 live in other projects, 0 only in the trash, 5 new, 1 too short, 0 skipped

CHECK              STATUS  NUMBERS                                                                     …
digest_reconciles  pass    duplicates=0 not_proposed=5 pending=0 scanned=6 skipped=0 too_short=1 would_propose=5  …
source_count       pass    host_skipped=0 items_live=6 items_tombstoned=1 runs_counted=2 source_skipped=0 store…
last_run_clean     pass    deleted=0 seen=0 skipped=0 upserted=0                                                  …

not finished: not_proposed=5 pending=0; --expect-stage proposed|promoted turns this into a gate

result: pass
```

The `source_count` line ends with `source_skipped=0 store_deleted=1 store_live=6`. The
`not finished` line is expected here: nothing is proposed yet. `not_proposed` counts the memories
that would be proposed but have no proposal; `pending` counts the proposals that are not promoted
or dismissed yet.

Gate: `result: pass` (exit 0). `READ` = `DUP` + `ELSEWHERE` + `REMOVED` + `SHORT` + `SKIP` +
`WOULD`, and `store_live` and `store_deleted` match the counts of M1. Note `items_live` (here 6)
as `<live>`: the digest gate compares `scanned` with it. See
[Reading the results](#reading-the-results) for a failed check.

**Overlap gate.** The `overlap` line reads the same digest dry run as the columns, with the same
filters, by where each memory already is: a live record of the mapped project holds it (by id or
by exact text, `DUP`), only live records of other projects carry its id (`ELSEWHERE`), only
trashed records do (`REMOVED`), it is new (`WOULD`: the digest would propose it), too short
(`SHORT`), or skipped (`SKIP`: tombstoned, mapped to another project, outside the window, or its
proposal is already promoted or dismissed). The six add up to `READ`, and `new` always equals
`WOULD`. It is counts only: it never names the other project or a record. Decide what you expect
before the digest and gate on it:

- a store never imported before: `new` = `READ` − `SHORT` − `SKIP`;
- a store imported before (into this or another project, for example by `brain migrate --from
  engram` or by an earlier connection), with nothing added since: `new` is 0 (too short and
  skipped memories do not count), checked with

  ```sh
  brain unify report --source eng --max-new 0 --config /path/to/rehearsal/brain.yaml
  ```

  which exits 1 with `brain unify report: <n> items are new (the digest would propose them), more
  than --max-new 0; …` when more memories are new than allowed (the report is still printed).
  Without `--source` the gate covers every memory connection and also exits 1 when one of them
  has a problem (`brain unify report: --max-new cannot pass: connection <id> has a problem (…)`):
  a connection whose digest did not run has no overlap to count.

Any `live in other projects` above 0 means part of the store is already in another project: stop
and check the project mapping (see [Before you start](#before-you-start), point 6) before the
digest. `only in the trash` counts memories whose records were removed after an import (trashed,
archived, or absorbed by a merge whose survivor was removed later); the digest does not propose
them again (`removed earlier`) unless you pass `--propose-removed`.

### M2.4 Digest every stored memory

`--all` without `--limit` scans every stored item of the connection. Do not pass `--limit` here.

```sh
brain digest --source eng --all --config /path/to/rehearsal/brain.yaml          # preview
brain digest --source eng --all --write --config /path/to/rehearsal/brain.yaml  # writes
brain unify verify --source eng --expect-stage proposed --config /path/to/rehearsal/brain.yaml
brain review --project demo --config /path/to/rehearsal/brain.yaml
```

```text
brain digest --source eng — demo (preview)
window: all
scanned: 6
created: 5
…
too short: 1
vector signal: off (embeddings are disabled)
truncated: false
…
written: 5
```

The digest prints `imported elsewhere: N` (a live record of another project carries the memory)
and `removed earlier: N` (only trashed records carry it); neither is proposed. Pass
`--propose-removed` to propose the `removed earlier` memories anyway (for example after the owner
decided that a whole earlier import should come back as new records; the documented rollback and
redo of an import uses `--reopen` instead, see [Going back after M4](#going-back-after-m4)).

Gate: `truncated: false`, `scanned` equals `<live>`, and the verify ends with
`stage  pass  not_proposed=0 pending=5` and `result: pass` (exit 0). `--all` is needed: without
it the digest window (30 days) applies to the memories' own dates, and the digest scans at most
500 stored items.

An explicit `--limit N` still caps the scan at N items, and a rerun starts again from the first
item, so a capped run never reaches the rest. On a store of 620 live memories:

```text
$ brain digest --source big --all --limit 500 --write --config …
brain digest: the scan stopped after 500 stored items; a rerun starts again from the first item, so only a larger --limit, or --all without --limit, reaches the rest
brain digest --source big — demo (write)
…
scanned: 500
created: 500
truncated: true (raise --limit to scan more)
…
written: 500

$ brain unify verify --source big --expect-stage proposed --config …
digest_reconciles  pass  … not_proposed=120 pending=500 scanned=620 … would_propose=620  …
stage              fail  not_proposed=120 pending=500  stage proposed not reached: 120 items have no proposal yet
result: fail

$ brain digest --source big --all --write --config …          # no --limit
scanned: 620
created: 120
unchanged: 500
truncated: false
written: 120
```

The first line of the first run is one extra line on stderr, printed before the summary on stdout;
the exit code stays 0.

### M2.5 Bulk promotion: dry run, then real

```sh
brain promote --source eng --dry-run --config /path/to/rehearsal/brain.yaml
brain promote --source eng --yes --json --config /path/to/rehearsal/brain.yaml > /path/to/evidence/rehearsal-promote-1.json
brain promote --source eng --yes --config /path/to/rehearsal/brain.yaml       # a second run finds nothing
```

```text
dry-run: nothing was written
connection eng, project demo
selected: 5
would promote: 5
skipped_stale: 0
…
failed: 0
remaining: 0

connection eng, project demo: no pending proposals
```

The JSON file holds `"selected": 5`, `"promoted": 5`, `"failed": 0`, `"remaining": 0` and the
`record_ids`. A large store can be split with `--limit N`; each run continues where the last one
stopped.

Gate: the real run promotes what the dry run predicted, `failed` is 0, the second run promotes 0,
and nothing is left to propose or promote:

```sh
brain unify report --source eng --config /path/to/rehearsal/brain.yaml
brain unify verify --source eng --expect-stage promoted --config /path/to/rehearsal/brain.yaml
```

```text
CONNECTION  PROVIDER  PROJECT  READ  TOMB  DUP  SHORT  SKIP  WOULD  NEAR (VEC)  PENDING  PROMOTED  …
eng         engram    demo     6     1     0    1      5     0      0 (0)       0        5         …
```

**Leftover duplicates.** A proposal whose memory became an exact duplicate of a curated record
after the digest (a record written meanwhile, or two memories with the same text) is refused at
promotion and counted as `skipped_duplicate`; it stays pending, so `PENDING` stays above 0 and
`--expect-stage promoted` fails. Dismiss exactly those, under the same per-proposal lock, with the
reason (`duplicate of <kind> <record id>`) stored on the proposal:

```sh
brain promote --source eng --dismiss-duplicates --dry-run --config /path/to/rehearsal/brain.yaml   # would_dismiss_duplicates: N
brain promote --source eng --dismiss-duplicates --yes --json --config /path/to/rehearsal/brain.yaml
```

The JSON gains `"dismissed_duplicates": N` (a part of `skipped_duplicate`); a rerun dismisses
nothing more. The same flag dismisses the proposals counted as `skipped_imported_elsewhere` (their
memory was imported into another project after the digest) with the reason `imported elsewhere`
(`dismissed_imported_elsewhere`). Skip this step when both counters are 0.

In the report `WOULD` and `PENDING` are 0 and `PROMOTED` + `SHORT` + `DUP` + `ELSEWHERE` +
`REMOVED` = `READ` (plus `DISMISSED` when duplicates were dismissed); the details line says
`stage promoted`, and the verify ends with `stage  pass  not_proposed=0 pending=0` and
`result: pass` (exit 0). The report's stage and the verify use one definition: `pending` is the
number of stored pending and stale proposals of the connection in the project (`PENDING` +
`STALE` of the report). A `stage` fail names the counts: `not_proposed` above 0 means the digest
did not reach every item (run M2.4 again without `--limit`, then promote again); `pending` above
0 means proposals are still waiting.
`brain promote --source --yes` leaves near duplicates, snoozed, low-confidence and stale-source
proposals pending (its `skipped_near_duplicate`, `skipped_snoozed`, `skipped_low_confidence` and
`skipped_stale` counters), so on a store that has them `--expect-stage promoted` fails after the
promotion. Three ways out: merge a near duplicate into its record by hand, promote again with
`--include-near-duplicates`, or dismiss the rest with `brain promote <id> --dismiss`. Without `--expect-stage` the verify still passes on a partly proposed
or partly promoted store and only prints a `not finished: not_proposed=… pending=…` line.

### M2.6 Verify with a sample and the recorded fingerprint

```sh
brain connection run eng --config /path/to/rehearsal/brain.yaml
brain unify verify --source eng --sample 20 --expect-fingerprint <fingerprint> --expect-stage promoted \
  --config /path/to/rehearsal/brain.yaml
```

```text
brain unify verify — eng (engram), project demo
fingerprint: 9bab3d42…8285

CHECK              STATUS  NUMBERS                                                                     …
digest_reconciles  pass    duplicates=0 not_proposed=0 pending=0 scanned=6 skipped=5 too_short=1 would_propose=0  …
source_count       pass    host_skipped=0 items_live=6 items_tombstoned=1 runs_counted=3 source_skipped=0 store…
last_run_clean     pass    deleted=0 seen=0 skipped=0 upserted=0                                                  …
sample_matches     pass    matched=5 mismatched=0 missing_item=0 not_comparable=0 sampled=5                       …
fingerprint        pass    -                                                                                      …
stage              pass    not_proposed=0 pending=0                                                               …

result: pass
```

Gate: all six checks pass. Then read three or four records by hand. `brain record list` shows 50
records by default; pass a `--limit` above the project's record count. Confirm that a record is an
import through its `origins`, not its title:

```sh
brain record list demo --limit 100000 --json --config /path/to/rehearsal/brain.yaml
brain record show <record-id> --project demo --json --config /path/to/rehearsal/brain.yaml
```

```text
{
  "schema": 1,
  "data": [
    {
      "kind": "note",
      "id": "note-2026-12-07-release-order-01m9…",
      "project_id": "demo",
      "title": "Release order",
      …

(record show --json, the end)
    "origins": [
      {
        "system": "eng",
        "id": "engram:observations:obs-2",
        "first_seen": "2026-12-07T11:56:29Z",
        "primary": true
      }
    ]
```

### M2.7 Relations (Engram only)

```sh
brain unify relations --source eng --dry-run --config /path/to/rehearsal/brain.yaml
brain unify relations --source eng --yes --config /path/to/rehearsal/brain.yaml
brain unify relations --source eng --yes --config /path/to/rehearsal/brain.yaml   # writes 0
brain relation list demo --pending --config /path/to/rehearsal/brain.yaml
```

```text
brain unify relations — eng, project demo (dry run: nothing written)
  read                  5
  written               3
  replaced pending      0
  already               0
  kept existing         0
  unresolved            1
  skipped unjudged      0
  skipped orphaned      1
  …
  failed                0
  remaining             0
  records changed       3
  by verb: compatible=1 relates_to=1 supersedes=1

brain unify relations — eng, project demo
  read                  5
  written               0
  replaced pending      0
  already               3
  …

[pending] decision decision-2026-12-07-export-retention-01m9… -compatible-> note-…-derived-index-… pending 0 days
[pending] note note-2026-12-07-ranking-ties-01m9… -supersedes-> note-…-release-order-… pending 0 days
```

Gate: the real run writes what the dry run predicted, `failed` is 0, a second run writes 0.
`unresolved` counts relations with an end that is not a current record (here: the too-short memory
that was never proposed). Judge the pending `supersedes` relations by hand, one by one:

```sh
brain relation judge <from-id> <to-id> --verdict supersedes --reason "Checked against the old tool." \
  --by human --project demo --config /path/to/rehearsal/brain.yaml
```

```text
judged: note-2026-12-07-ranking-ties-01m9… supersedes -> note-2026-12-07-release-order-01m9… [accepted]
```

Skip this step for every source other than `engram`: they keep no relations, and the command exits 2.

### M2.8 Bulk review

Review only after the sample of M2.6 was right and the gate of M2.5 holds (nothing pending).

```sh
brain record review --source eng --project demo --dry-run --config /path/to/rehearsal/brain.yaml
brain record review --source eng --project demo --yes --config /path/to/rehearsal/brain.yaml
brain record review --source eng --project demo --yes --config /path/to/rehearsal/brain.yaml   # reviews 0
```

```text
dry-run: nothing was written
connection eng, project demo
selected: 5
would review: 5
already_reviewed: 0
skipped_malformed: 0
failed: 0
remaining: 0

connection eng, project demo
selected: 5
reviewed: 5
already_reviewed: 0
…

connection eng, project demo
selected: 5
reviewed: 0
already_reviewed: 5
…
```

### M2.9 Index and a search check

```sh
brain index --rebuild --config /path/to/rehearsal/brain.yaml
brain search "sync retries" --project demo --config /path/to/rehearsal/brain.yaml
brain doctor --config /path/to/rehearsal/brain.yaml
```

```text
projects: 1
…
notes: 5
decisions: 1
items: 6
documents: 12
…
rebuilt: true

note/demo/Sync retries
  [Sync] [retries]
```

Gate: the search finds an imported record; `brain doctor` shows no `fail:` line.

With embeddings enabled (`embeddings.enabled: true`), embed the reviewed records next:
`brain index --vectors --config …`. Quarantined records are held (never sent) until reviewed. With
embeddings off the command answers `brain index: unsupported: embeddings are disabled; …` (exit 1);
that is the normal state, because hybrid search is off by default (see
[Known limits](#known-limits)).

Go back from M2: delete `/path/to/rehearsal`. Nothing real changed.

## M3 Parity question set

Goal: show that the brain answers the questions the old tool answers, before the real import.

Gate at the start: `brain status --config /path/to/rehearsal/brain.yaml` shows the copy as
`data_dir`, and the M2 gates held.

1. Write 20 to 50 real questions for this store. Ask each one in the old tool and note whether it
   gave the right memory (`reference_hit`).
2. Label each question with the record that should answer it in the rehearsal copy. Find the record
   with `brain record list demo --limit 100000 --json --config …` and confirm it with
   `brain record show <id> --project demo --json --config …`: its `origins` name the memory
   (`engram:observations:<sync id>`).
3. Save the set as a task file ([eval.md](eval.md#task-file)):

   ```json
   {
     "version": 1,
     "source": "parity set for connection eng (stage M3)",
     "queries": [
       {"id": "q-sync-retries", "project": "demo", "query": "How often does sync retry a failed push?",
        "expected_id": "note-2026-12-07-sync-retries-01m9…", "reference_hit": true},
       {"id": "q-release-order", "project": "demo", "query": "what is the last step before the version tag",
        "expected_id": "note-2026-12-07-release-order-01m9…", "reference_hit": false}
     ]
   }
   ```

4. Run it against the rehearsal copy and record the result as the reference:

   ```sh
   brain eval --corpus /path/to/rehearsal --tasks /path/to/eng-questions.json
   brain eval --corpus /path/to/rehearsal --tasks /path/to/eng-questions.json --write-baseline /path/to/eng-baseline.json
   ```

   ```text
   corpus: 6 records, 4 tasks (4 run, top-5)
     recall@5          1.000
     …
   scope: indexed state, note, decision, attempt, handoff, idea, memo, session, takeaway; not indexed dump, item (…)

   task                rank  result
   q-sync-retries      1     hit
   …

   parity: 4 tasks with a reference answer, reference recall 0.750 (rule: brain recall@5 >= reference - 0.02)
     lexical  recall@5 1.000  pass
   brain eval: baseline written: /path/to/eng-baseline.json
   ```

   `--hybrid` adds the hybrid column; without `--config` it uses the built-in `hash-v1` embedder,
   which is "not a gate measurement". `--hybrid --config <brain.yaml>` sends the record text of the
   corpus to the configured embedder ([eval.md](eval.md#hybrid-with-a-real-embedder)).

Gate: `parity` says `pass` (brain recall@5 is at least the old tool's minus 0.02), or the owner
signs off the difference. The verdict does not change the exit code; read the line. Exit 1 means a
labelling error (a label names a record the corpus does not hold) and is listed per task.

`brain eval --corpus` never writes the directory it is given. Keep from the rehearsal: the
fingerprint, the output of M2.3 to M2.8, the promotion JSON, the task file and the baseline.

## M4 Import on the real data directory

Goal: the same commands on the real directory, with the same counts as the rehearsal.

1. Every command now carries `--config /path/to/brain-data/brain.yaml`. Gate:
   `brain status --config /path/to/brain-data/brain.yaml` shows the real directory as `data_dir`.
2. Run M2.1 to M2.9 again, in the same order, with the same digest flags (`--all`, no `--limit`). For bulk
   promotion keep the JSON of every run, an interrupted one (exit 130) included, because it is the
   only list of the records the import created (there is no command that lists records by
   connection). `--json` lists at most 1,000 record ids per run, so promote in batches of 1,000:

   ```sh
   brain promote --source eng --dry-run --config /path/to/brain-data/brain.yaml
   brain promote --source eng --yes --json --limit 1000 --config /path/to/brain-data/brain.yaml \
     > /path/to/evidence/promote-eng-1.json
   ```

   ```text
   {
     "schema": 1,
     "data": {
       "project": "demo",
       "connection": "eng",
       "selected": 5,
       "promoted": 2,
       "skipped_stale": 0,
       …
       "failed": 0,
       "remaining": 3,
       "dry_run": false,
       "interrupted": false,
       "record_ids": [
         "note-2026-12-07-sync-retries-01m9…",
         "note-2026-12-07-derived-index-01m9…"
       ],
       "record_ids_truncated": false,
       "failures": [],
       "failures_truncated": false
     }
   }
   ```

   (This sample is from a run with `--limit 2`.) Repeat with the next file name (`-2`, `-3`, …)
   until `remaining` is 0, then once more until `failed` is 0. A proposal that failed with reason
   `status` or `write` may already have its record, which that run's `record_ids` does not list; a
   rerun repairs it and counts it as promoted. Then dismiss leftover duplicates as in M2.5
   (`--dismiss-duplicates`, dry run first) and check the gate of M2.5 (`WOULD` and `PENDING` 0,
   `stage promoted`).
3. Publish the records. Promotion creates no git commit, and `brain sync` without `--push` only
   commits. On a git-mode brain:

   ```sh
   brain sync --push --config /path/to/brain-data/brain.yaml
   ```

   ```text
   provider: git
   branch: main
   ahead: 0
   behind: 0
   …
   ```

   Gate: `ahead: 0`. Raw items and proposals stay on this machine (git-ignored); the connection and
   its run records are committed.
4. Run the parity set on the real directory. `brain eval --corpus` reads the directory it is given
   through a read-only view, never its `brain.yaml`, and builds its index in a temporary folder, so
   it runs on the real directory directly. Record ids carry a time-based suffix, so the real records
   have other ids than the rehearsal records, and the rehearsal task file fails:

   ```sh
   brain eval --corpus /path/to/brain-data --tasks /path/to/eng-questions.json
   ```

   ```text
   brain eval: labelling error: task q-sync-retries (project demo): expected id note-…-01m985stq1kqc2tvhkxyqhrj48 is not in the corpus
   …
   ```

   Make a copy of the task file with the real ids (found and confirmed through `origins` as in M3),
   then compare with the rehearsal baseline:

   ```sh
   brain eval --corpus /path/to/brain-data --tasks /path/to/eng-questions-real.json --baseline /path/to/eng-baseline.json
   ```

   ```text
   parity: 4 tasks with a reference answer, reference recall 0.750 (…)
     lexical  recall@5 1.000  pass

   baseline /path/to/eng-baseline.json
   metric                baseline  current  allowed  status
   recall@5              1.000     1.000    0.020    ok
   precision@5           0.200     0.200    0.020    ok
   mrr                   1.000     1.000    0.020    ok
   superseded_leak_rate  0.000     0.000    0.000    ok
   tokens_per_answer     58.000    58.000   5.800    ok
   p95_latency_ms        3.546     4.237    8.546    ok
   warning: baseline was produced from different fixtures
   ```

   The warning is expected: the baseline keeps a digest of the task file, and the ids changed. Any
   check outside its tolerance exits 1. The checks are recall@5, precision@5, MRR, the superseded
   leak rate, tokens per answer and p95 latency. Latency depends on the machine and its load: a
   failure on `p95_latency_ms` alone is the owner's call.

Gate: the counts equal the rehearsal: the sum of `promoted` over all batch files equals
`promoted` of the rehearsal and every batch ends with `failed` 0 (do not compare `selected` of
one batch); the digest, relation and review counters are the same;
`brain unify verify --source eng --sample 20 --expect-fingerprint <fingerprint> --expect-stage promoted --config …`
passes; `WOULD` and `PENDING` are 0; parity still passes; `brain sync --push` shows `ahead: 0`.

When it does not: stop. Do not run M5. Compare the output with the saved rehearsal output; the
tables in [Reading the results](#reading-the-results) say what each difference means.

### Going back after M4

Before you decide, rerun `brain promote --source eng --yes --json --limit 1000 --config …` until
`failed` is 0 and keep that file too: only then do the saved `record_ids` cover every record of the
import. Then move every saved id to the trash and publish:

```sh
for f in /path/to/evidence/promote-eng-*.json; do
  jq -r '.data.record_ids[]' "$f"
done | while read -r id; do
  brain record trash "$id" --yes --project demo --config /path/to/brain-data/brain.yaml
done
brain sync --push --config /path/to/brain-data/brain.yaml
```

PowerShell 7:

```powershell
$cfg = 'C:\path\to\brain-data\brain.yaml'
foreach ($f in Get-ChildItem C:\path\to\evidence\promote-eng-*.json) {
  foreach ($id in (Get-Content $f -Raw | ConvertFrom-Json).data.record_ids) {
    brain record trash $id --yes --project demo --config $cfg
  }
}
brain sync --push --config $cfg
```

```text
trashed note note-2026-12-07-sync-retries-01m9… (brain record restore note-2026-12-07-sync-retries-01m9…)
…
```

What a rollback leaves behind, observed on the fixture: the proposals stay `promoted`. After the
trash, `brain promote --source eng --yes` answers `connection eng, project demo: no pending
proposals`; a new digest counts the items as `skipped`; `unify verify --sample` fails with "no
promoted record of this connection exists in the project"; and `brain promote <proposal-id>`
answers that the record is gone and names the two ways forward:

```text
already promoted: proposal-eng-… -> note note-2026-12-07-sync-retries-01m9…
record note-2026-12-07-sync-retries-01m9… is not among the live records (trashed or deleted)
restore it: brain record restore note-2026-12-07-sync-retries-01m9… --project demo
or reopen the proposal and promote it again: brain promote proposal-eng-… --reopen --project demo
```

**Undo the rollback**: `brain record restore <id> --project demo --config …` for the same saved
ids brings the same records back (observed: every record restored, the sample check passes again).

**Redo the import**: put the proposals whose records are gone back to pending, then promote them
again. Reopen writes no record and deletes nothing; a proposal whose record is still live is
counted as `skipped_live` and left alone. Without `--trashed-since`, bulk reopen brings back
**every** proposal of the connection whose record is no longer live, including records you trashed
on purpose after the import. Bulk reopen skips (`skipped_consolidated`) records a merge absorbed
(marked on the trash copy) and records that an applied consolidation manifest on this machine
lists; `backups/` is not synced, so a consolidation run on another machine, or one whose manifest
was lost, is not recognised, which is one more reason to pass `--trashed-since`. A consolidation
manifest that cannot be read stops the run before any write: fix or remove the file, or reopen
single proposals by id. So pass the time of the rollback, preview first, read the list, then
write:

```sh
brain promote --source eng --reopen --project demo --trashed-since 2h --dry-run --config /path/to/brain-data/brain.yaml
brain promote --source eng --reopen --project demo --trashed-since 2h --yes --json --config /path/to/brain-data/brain.yaml
brain promote --source eng --project demo --yes --json --limit 1000 --config /path/to/brain-data/brain.yaml
```

```text
dry-run: nothing was written
connection eng, project demo
selected: 2
would reopen: 2
skipped_live: 0
skipped_consolidated: 0
skipped_not_trashed_since: 0
skipped_locked: 0
skipped_gone: 0
failed: 0
remaining: 0
would reopen: proposal-eng-… (old record note-2026-12-07-sync-retries-01m9…)
…
```

Each line names the proposal and the old record it pointed to; `--json` gives the same pairs as
`proposal_ids` and `record_ids`. Check that every old record id is one of the ids you trashed in the
rollback. `--trashed-since` takes a duration (`2h`, `7d`), a date (`2026-12-07`, local midnight) or
an RFC3339 time, never a time in the future (exit 2). The trash times come from the journal (one
`trash` event per record, read in full however many there are) and use the clock of the machine
that trashed the record, so a record trashed without a journal entry (moved to the trash by hand),
or one with no trash copy, is not selected and counts as `skipped_not_trashed_since`. A record a
consolidation archived, that you restored by hand and later trashed again, still counts as
`skipped_consolidated`; reopen it by id.

The redo creates **new record ids**: keep the new promote JSON as the record of the import, run
bulk review and `unify verify --sample` again, and label the parity set again for the new ids. The
old records stay in the trash; `brain record restore` of one of them is now refused while its
proposal's new record is live (trash one of the two first), and so is `brain record merge --rollback`
of a merge that absorbed one of them. A second reopen run finds nothing to reopen. Proposals are
machine-local, so reopen on the machine that ran the import. When one connection was promoted into
two projects, pass `--project`: without it the run refuses to pick one. The old store was never
written to.

## M5 Parallel run

Operator step; not executed when this runbook was written.

Goal: show on real work that the brain answers what the old tool answered.

1. Both tools stay on for 7 days (the recommended length, spec S8 Q-S8-7) or the agreed number.
2. Agents ask the brain first. Every question the brain misses is written down with what the old
   tool answered.
3. A miss is fixed (promote, edit or relate a record) or explained.

Gate: no miss that the old tool would have answered, or each one explained and accepted by the
owner.

Go back: nothing to undo; the old tool is still on.

## M6 Cutover

Operator step, done by the owner; not executed when this runbook was written. No configuration is
named here because it differs per harness.

1. Back up every harness configuration that names the old tool's MCP server.
2. Remove the old MCP server from each of them.
3. Change the shared agent instructions so they no longer name the old tool, and distribute them
   with `brain agents sync`.
4. Check (test T6 of the spec):

   ```sh
   brain doctor --config /path/to/brain-data/brain.yaml       # no fail: line
   brain search "<a question from the parity set>" --project demo --config /path/to/brain-data/brain.yaml
   ```

   Search every harness configuration and instruction file for the old tool's name; there must be
   no hit. Start a new session in every harness the owner uses; it must start without an error.

Go back: restore the configuration backup; the old server answers again, because its store was
never written to.

## M7 Archive

Goal: keep the snapshot as a read-only archive.

```sh
chmod a-w /path/to/snapshot/engram.db
sha256sum /path/to/snapshot/engram.db
brain unify verify --source eng --expect-fingerprint <fingerprint> --config /path/to/brain-data/brain.yaml
```

PowerShell: `Set-ItemProperty C:\path\to\snapshot\engram.db -Name IsReadOnly -Value $true`.

The hash and the fingerprint must still equal the reference values of M1 and M2. The connection can
stay; a run against the read-only snapshot still works and reads nothing new. Deletion of the
snapshot or of the original store only on the owner's word, never by an agent on its own.

Engram prompts and sessions are not imported (spec S8 Q-S8-8): they stay in this archive.

Delete the rehearsal copy once M4 is accepted: it holds the same private records. Delete the
snapshot too if the owner does not keep it as the archive.

## Rehearsal first

Run all of M2 and M3 on the copy, then the same commands on the real directory (M4). Keep these
outputs from the rehearsal and compare them line by line with the real run:

| From the rehearsal | Compare in M4 |
|---|---|
| fingerprint (M2.1) and SHA-256 (M1) | must be equal |
| `brain unify report` and `brain unify verify` (M2.3) | same `READ`, `TOMB`, `DUP`, `ELSEWHERE`, `REMOVED`, `SHORT`, `WOULD`, `store_live`, `store_deleted` |
| overlap line and `--max-new` gate (M2.3) | same six counts (`new` = `WOULD`); the gate passes with the same `--max-new` |
| digest `scanned`, `created`, `too short`, `truncated: false` (M2.4) | same |
| bulk promotion `promoted`, every `skipped_*` (M2.5) | the sum over the batches is the same; `failed` 0 |
| `dismissed_duplicates` of `--dismiss-duplicates` (M2.5) | same |
| report after promotion (M2.5) | `WOULD` and `PENDING` 0, `stage promoted` |
| verify with sample (M2.6) | all six checks pass (`stage` included) |
| relation counters (M2.7) | same |
| bulk review counters (M2.8) | same |
| parity result and baseline (M3) | parity passes; each baseline check `ok` (latency alone: the owner's call) |

A difference that a change in the real directory explains (a record written between the two runs
that makes a memory a duplicate) is fine once explained. Any other difference stops the store.

## Reading the results

### `brain unify verify` checks

Exit 0 when every check passes or does not apply, 1 when one fails, 2 on a usage error. Details
never quote memory text. The checks are defined in
[import-memory.md](import-memory.md#verifying-an-import).

| Check id | What a fail means | What to do |
|---|---|---|
| `digest_reconciles` | The digest dry run did not account for every live item (each is one of `duplicates`, `imported_elsewhere`, `removed_earlier`, `too_short`, `skipped`, `would_propose`); it can only fail when the dry run stopped at its limit. A pass does not mean everything was proposed: `not_proposed` counts memories without a proposal, `pending` the stored proposals not promoted or dismissed yet, and the detail names both when above 0 | Run it again; if it repeats, keep the output and report it as a defect. Use `--expect-stage` to turn `not_proposed` and `pending` into a gate |
| `source_count` | The store's own count minus the raw zone is not explained by the skips the source and the host recorded: a memory may not have been read. A store part a run skips whole (a file over a size cap, a symlink) fails with its base name; "could not be counted" means the store is over a source limit. A removed run file, a deleted checkpoint or an item refused once and accepted later also make it fail (never pass wrongly) | Read the numbers; run `brain connection run` again; if the store changed after the snapshot, take a new snapshot. A store over a limit needs another path (for example an export to JSON Lines) |
| `last_run_clean` | The newest run failed, was cut short, or stored a new, changed or deleted memory | Run `brain connection run <connection>` once more and verify again. After the first import this check always needs that second run |
| `sample_matches` | A sampled promoted record no longer holds the text promote derives from its memory (`mismatched`), or nothing could be compared | Open the ids listed under "mismatched records"; a record edited by hand after promotion is expected to differ, anything else is a defect. `missing_item`: the raw item was deleted; `not_comparable`: the mapping cannot rebuild the record. After a rollback it fails with "no promoted record of this connection exists in the project" |
| `fingerprint` | The store is not byte-identical to the recorded one, or it is in use (a side file exists) | Something wrote to the snapshot: find out what, and start again from M1. "In use": close the program or fold the side files in as in M1 |
| `stage` (only with `--expect-stage`) | `proposed`: `not_proposed` is above 0, so some memories have no proposal. `promoted`: `not_proposed` or `pending` is above 0. It also fails when the dry run stopped at its limit. `pending` counts the stored pending and stale proposals of the connection in the project, the same number as `PENDING` + `STALE` of `unify report`, which prints the same stage: a pending proposal whose memory is now an exact duplicate of a curated record keeps the stage at `proposed` until it is dismissed (`brain promote --source <c> --dismiss-duplicates --yes`). The check is per project: with a `--project` the connection's memories do not belong to, every item is skipped and the stage passes with nothing proposed, so the stage check alone does not prove that records exist. The M4 gate therefore keeps report `PENDING` 0 and runs `--expect-stage promoted` together with `--sample` and `source_count`, and the project printed by verify must be the one being migrated. | `not_proposed`: run M2.4 again (`--all`, no `--limit`). `pending`: read the `skipped_*` counters of the last `brain promote --source` run; `skipped_duplicate` proposals are dismissed with `--dismiss-duplicates`; a near duplicate is merged by hand or promoted with `--include-near-duplicates`; snoozed, low-confidence and stale-source proposals are promoted one by one or dismissed with `brain promote <id> --dismiss` |

### Counters of bulk promotion (`brain promote --source`)

| Counter | Meaning |
|---|---|
| `selected` | pending proposals of the connection in the project |
| `promoted` (`would promote` in a dry run) | records written, including proposals repaired after an interrupted run |
| `skipped_gone` | the proposal was deleted after the listing |
| `skipped_locked` | another writer promoted or dismissed it meanwhile |
| `skipped_rule` | another digest rule made it, not the memory rule |
| `skipped_kind` | its kind is not `--kind` |
| `skipped_low_confidence` | below `--min-confidence` |
| `skipped_snoozed` | snoozed |
| `skipped_stale` | stale, or its connection or source item is gone |
| `skipped_near_duplicate` | marked `near_duplicate_of`; merge it by hand or pass `--include-near-duplicates` |
| `skipped_duplicate` | a record of the same kind already holds the same text |
| `skipped_imported_elsewhere` | a live record of another project already carries the memory's external id (it was imported there after the digest); `brain promote <id> --allow-duplicate` writes it anyway |
| `dismissed_duplicates` (`would_dismiss_duplicates` in a dry run) | with `--dismiss-duplicates`: the `skipped_duplicate` proposals dismissed, with the reason `duplicate of <kind> <record id>` stored on the proposal; a part of `skipped_duplicate`, printed only when above 0 (always in `--json`) |
| `dismissed_imported_elsewhere` (`would_dismiss_imported_elsewhere` in a dry run) | with `--dismiss-duplicates`: the `skipped_imported_elsewhere` proposals dismissed, with the reason `imported elsewhere` (no project or record named); printed only when above 0 (always in `--json`) |
| `failed` | an error; the reason class (`lock`, `read`, `protected`, `limit`, `validation`, `conflict`, `status`, `write`, `dismiss`) is printed; rerun the same command |
| `remaining` | not reached because of `--limit` or Ctrl-C; rerun to continue |

Exit 0, 1 when a proposal failed, 2 on a usage error (also a non-memory connection or a protected
project), 130 on Ctrl-C (the summary is printed).

### Counters of bulk reopen (`brain promote --source --reopen`)

| Counter | Meaning |
|---|---|
| `selected` | promoted note, decision and attempt proposals of the connection in the project (of `--kind` when given) |
| `reopened` (`would reopen` in a dry run) | proposals put back to pending because their record is not live (trashed or deleted) |
| `skipped_live` | the record is live (also when it was restored or promoted again after the listing); trash it first to reopen the proposal |
| `skipped_consolidated` | a merge absorbed the record (marker on its trash copy), or an applied consolidation manifest on this machine lists it as archived; reopen it by id if you really want it back |
| `skipped_not_trashed_since` | with `--trashed-since`: the record has no trash copy, or the journal shows no trash event for it at or after that time |
| `skipped_locked` | another writer changed the proposal before its lock was taken: reopened it, or promoted it to a record that is not live |
| `skipped_gone` | the proposal was deleted after the listing |
| `failed` | an error; the reason class is printed as for bulk promotion; rerun the same command |
| `remaining` | not reached because of `--limit` or Ctrl-C; rerun to continue |

Exit codes as for bulk promotion. The text output lists up to 50 `reopened: <proposal-id> (old
record <record-id>)` lines (`would reopen:` in a dry run). `--json` has the keys `project`,
`connection`, `selected`, `reopened`, `skipped_live`, `skipped_consolidated`,
`skipped_not_trashed_since`, `skipped_locked`, `skipped_gone`, `failed`, `remaining`, `dry_run`,
`interrupted`, `proposal_ids` and `record_ids` (index by index, at most 1,000 each, with
`proposal_ids_truncated` and `record_ids_truncated`), and `failures` with `failures_truncated`.

### Counters of bulk review (`brain record review --source`)

| Counter | Meaning |
|---|---|
| `selected` | records of the project whose primary origin is the connection |
| `reviewed` (`would review`) | records marked reviewed by this run |
| `already_reviewed` | records reviewed before |
| `skipped_malformed` | the record's origin is malformed; it stays quarantined until a hand edit |
| `failed` | `write` (not stored) or `journal` (stored, journal line missing) |
| `remaining` | not reached because of `--limit` or Ctrl-C |

### Counters of `brain unify relations`

| Counter | Meaning |
|---|---|
| `read` | relations read from the store |
| `written` | relations written onto records |
| `replaced pending` | an accepted import replaced an unjudged `relates_to` candidate |
| `already` | the record already has this relation with the same verb and status |
| `kept existing` | the record already has another relation for the pair; it is kept |
| `unresolved` | an end is not a current record of the project (not promoted, dismissed, too short, in another project) |
| `skipped unjudged` | no verb yet, or `ignored` in the store |
| `skipped orphaned` | `orphaned` in the store |
| `skipped superseded` | the relation was superseded in the store |
| `skipped unknown verb` | a verb the brain does not map |
| `rejected invalid` | the relation is not valid (for example both ends are one record) |
| `failed` | a record whose relations changed during the run; rerun |
| `remaining` | planned changes not reached because of Ctrl-C |
| `records changed` | records whose relation list was rewritten |

A later promotion can resolve more relations: run `brain unify relations` again after it.

## How long it takes

One measurement, on one Windows workstation, of a rehearsal of a store of a few thousand
memories through the CLI (not a benchmark; your machine and project size change it):

| Step | Time |
|---|---|
| bulk promotion (`brain promote --source`) | about 1 s per record; slower when the target project already holds several thousand records, because several steps of each write list the project's records |
| bulk review (`brain record review --source`) | about 0.2 s per record |
| relations (`brain unify relations`) | about a minute per thousand relations |

An earlier Go benchmark of the promotion use case alone (`TestBulkPromoteThroughput`, temporary
data directory, index and journal wired like the CLI) gave 9.6 records per second for 300
proposals and 5.7 for 2,000. Use `--limit` batches; every run can be interrupted and continued.

## Flags added in engine 0.33

| Command | Flag | Meaning |
|---|---|---|
| `brain digest --source <c>` | `--propose-removed` | also propose memories that only trashed records carry (`removed earlier`) |
| `brain unify report` | `--max-new N` | exit 1 when the digest would propose more than N memories (overlap `new` = `WOULD`), or when a listed connection has a problem; the report is printed first |
| `brain promote --source <c>` | `--dismiss-duplicates` | dismiss the proposals refused as exact duplicates (reason `duplicate of <kind> <record id>`) and the ones whose memory a live record of another project carries (reason `imported elsewhere`); bulk promotion only (refused with a proposal id and with `--reopen`) |
| `brain promote <id>` | `--allow-duplicate` (existing) | also promotes a memory proposal that a live record of another project already carries; without it the promotion is refused |
| `brain doctor` | `--fix` (existing) | also removes relations from a record to itself (check `self-relations`) |

New output: digest `imported elsewhere: N` / `removed earlier: N` (`--json`: `counts.imported_elsewhere`,
`counts.removed_earlier`, appended); report columns `ELSEWHERE` and `REMOVED`, the details `stage
<incomplete|proposed|promoted>` and `overlap: …` (`--json`: `digest.imported_elsewhere`,
`digest.removed_earlier`, `overlap{live_in_project, live_in_other_projects, trash_only, new}`,
`stage`, and `totals.overlap`; the overlap also has `too_short` and `skipped`); verify numbers
`imported_elsewhere` and `removed_earlier` of `digest_reconciles`; bulk promotion
`dismissed_duplicates`, `skipped_imported_elsewhere` and `dismissed_imported_elsewhere` (appended
to `--json`).

Changed behaviour to check when a migration started under 0.32:

- `unify verify` counts as `pending` every stored pending and stale proposal of the connection in
  the project (`PENDING` + `STALE` of the report), not only the ones the digest would still
  propose. A migration whose `--expect-stage promoted` passed under 0.32 can fail now because of
  leftover proposals whose memories became duplicates: dismiss them with `brain promote --source
  <c> --dismiss-duplicates --yes` (dry run first), or promote or dismiss the rest one by one, then
  verify again.
- The digest, the report, verify and promotion of memory proposals need a built, current search
  index (see M2).
- `brain promote` refuses a memory proposal whose memory a live record of another project already
  carries; bulk promotion skips it as `skipped_imported_elsewhere`.

## Other store kinds

The eight memory sources of engine 0.32 (`ProvidersEmitting(memory)` in the connector registry;
settings per source in [import-memory.md](import-memory.md#sources)):

| Source | Count (`source_count`) | Fingerprint | Stored vectors reused | Relations | Tested against |
|---|---|---|---|---|---|
| `memory-jsonl` | yes | yes, the configured files | yes, with `model` | no | local fixtures |
| `chroma` | yes | yes, `chroma.sqlite3` only | no (re-embedded) | no | fixtures; layout checked against Chroma's source |
| `sqlite-vec` | yes | yes, the database file | yes, with `model` | no | local fixtures |
| `claude-memory` | yes | yes, every regular `.md` file | no | no | local fixtures |
| `engram` | yes, live and deleted | yes, the database or export | no | yes (`brain unify relations`) | local fixtures; the relation import was not run against a real Engram store |
| `qdrant` | yes; cannot report its own skips | no (network store) | yes, with `model` | no | a local fake server only |
| `pgvector` | yes; skip count is a lower bound | no (network store) | yes, with `model` | no | an in-memory fake; a real-database test runs only with `BRAIN_TEST_DATABASE_URL` |
| `mem0` | as the store it wraps | over Chroma only | over Qdrant and pgvector, with `model` | no | fakes and fixture stores; layout checked against mem0's source |

The rest of the stages are the same for every source. Network stores have no fingerprint: read
them with a read-only account instead (spec S8 §9), and leave out `--fingerprint` and
`--expect-fingerprint`. The byte-identical check of `brain unify verify` (data directory and store
directory unchanged) was tested over `memory-jsonl` and `engram` only.

## When to use `brain migrate --from engram` instead

`brain migrate --from engram` ([import-engram.md](import-engram.md)) is the older one-shot import:
one command writes the observations straight into curated records (decisions accepted, rows of
unmapped projects quarantined), with a dry run, a manifest and `brain migrate --rollback`, but
without proposals, a sampled review, a source count or a repeatable incremental read. Use it when
the store is frozen and one reversible step is wanted. Use this runbook when the store keeps
changing until the cutover, when each memory should go through review, or when the move has to be
proven with counts and a fingerprint. The digest looks every memory up in the identity map, under its own id and under the
`engram:<sync id>` form that `brain migrate` wrote, in every project and in the trash: a memory a
live record of the mapped project carries is counted as `duplicates`, one only a live record of
another project carries as `imported elsewhere`, one only a trashed record carries (trashed,
archived, or absorbed by a merge whose survivor was removed) as `removed earlier`. None of them is
proposed (`--propose-removed` proposes the last). This needs a built index (M2): without one the
digest stops instead. Before engine 0.33 only the mapped project was looked up and the trash not at
all, so a memory `brain migrate` had put into another project, or whose record was trashed, was
proposed again.
([migration.md](migration.md) is a third, unrelated path: a legacy `.brain` directory.)

## Known limits

- **A capped digest never reaches the rest.** `brain digest --source <c> --all` without `--limit`
  scans every stored item; without `--all` the digest scans at most 500, and an explicit `--limit N`
  scans at most N. A rerun starts again from the first item, so a capped run proposes the same first
  items again. A truncated `--write` run says so on stderr. Plain `unify verify` passes a partly
  proposed or promoted store; gate with `--expect-stage proposed` after the digest and
  `--expect-stage promoted` after the promotion.
- **A rollback after M4 is undone or redone explicitly.** Trashed records leave their proposals
  `promoted`; neither `brain promote --source` nor `brain promote <id>` writes them again, and the
  digest skips their items, until `brain promote --source <connection> --reopen
  --trashed-since <rollback time> --yes` (or `brain promote <proposal-id> --reopen`) puts them back
  to pending. Without `--trashed-since` the bulk run also brings back records trashed on purpose;
  it skips records a merge absorbed and records a consolidation manifest on this machine lists
  (`backups/` is not synced). The redo gives new record
  ids. `brain record restore` undoes the rollback instead; it refuses a record whose proposal already
  has a new live record. Idea proposals and dismissed proposals are not reopened.
- **The identity map needs a built, current index.** The digest, `unify report`, `unify
  verify` and the promotion of memory proposals stop (exit 1) when the index was never built or is
  older than the data directory. Any git HEAD move outside `brain sync` of this engine counts: a
  `git pull`, a checkout, or a `brain sync` by an older engine against the same index. Run `brain
  index --rebuild`. They never build the index themselves. "Verify writes nothing" covers the
  records, proposals, raw zone and store, not `index/`: a pending index repair (`index/dirty`) is
  completed first, as a search would, and that writes under `index/`.
- **Handoffs carry no external ids in the trash**, so a memory whose only record was a trashed
  handoff is counted as `new`, not `removed earlier`.
- **A pending proposal whose memory another project imported later** (two connections over one
  store mapped to different projects, or a `brain migrate` after the digest) stays pending: the
  digest counts the memory under `imported elsewhere` but leaves the stored proposal as it is.
  Promotion checks again under the proposal lock and does not write it: `brain promote <id>`
  refuses it (`--allow-duplicate` writes it anyway), bulk promotion counts it as
  `skipped_imported_elsewhere`, and `--dismiss-duplicates` dismisses it with the reason `imported
  elsewhere`. Until then it keeps `PENDING` above 0 and the stage at `proposed`.
- **A dismissal as `imported elsewhere` is final.** If the other project's record is trashed
  later, the memory is not proposed again: the digest skips dismissed proposals (even with
  `--propose-removed`), and `--reopen` refuses a dismissal. No command reopens it. To bring the
  memory back, restore the other project's record (`brain record restore`), or write it by hand
  in this project (`brain note`); a record written by hand carries no external id, so a later
  digest still skips the memory.
- **Do not run two connections over one store at the same time.** The promote-time check is
  exclusive per proposal and project, not across projects: two promotions that run at once in
  two projects can both write the same memory. Promote one connection, then the other. A later
  `brain unify report` does not single out such a pair: each connection's overlap counts the
  memory as `live in the project`, because its own project is asked first. Compare the
  `record_ids` of the two bulk runs (`--json`) or `brain record show --json` (`origins`) to
  find it.
- **Bulk promotion slows with the size of the project.** Several steps of each write list the
  project's records, so a run is quadratic in the number of records.
- **No command lists records by connection.** The `--json` output of bulk promotion
  (`record_ids`, at most 1,000 per run) and `brain record show --json` (`origins`) are the ways back
  to the records of one import.
- **`brain record list` shows 50 records** unless `--limit` is raised.
- **Record ids differ between the rehearsal and the real run.** A parity set labelled on the
  rehearsal must be labelled again for the real directory.
- **An imported relation has no import marker.** It looks like a relation written in the brain;
  the run summary is the record of what was imported. A verdict changed in Engram after the import
  is not followed.
- **`supersedes` is imported as pending**, even when Engram judged it; a person accepts it with
  `brain relation judge` (`brain migrate --from engram` keeps writing it accepted).
- **Hybrid search is off by default.** On the real-query set of 30 questions over 5,165 records,
  hybrid found the same 29 answers as lexical search and was slower (search p95 78.4 ms against
  48.8 ms) ([eval.md](eval.md#hybrid-column-and-gate)). Read the lexical column of the parity set.
  Unreviewed records get no vector, so review before you judge the hybrid column.
- **Embedding long records.** `brain index --vectors` sends up to 2,000 runes per record; a server
  that answers HTTP 500 to an input above the model's window (llama.cpp with a 512-token model)
  stops the run ([embeddings.md](embeddings.md#limits)).
- **Server mode.** `brain unify report`, `verify` and `relations`, `brain digest --source`,
  `brain promote --source` and `brain record review --source` refuse server mode (exit 2); a
  server stores no `source` field and has no vector sidecar. A server brain cannot be the target of
  a migration in 0.32.
- **Machine-local state.** Raw items, proposals and checkpoints are git-ignored; another machine
  sees the connection and the run records, not the items. Finish a store on one machine.
- **One connection per provider in a data directory** unless each has its own `--account`.
- **`brain sync` without `--push` only commits.** Use `brain sync --push` and check `ahead: 0`.
- **Engram changes.** A store without `updated_at` is read in full on every run; a row that
  arrives through Engram's own sync with an older `updated_at` than the checkpoint is not seen
  until it changes again ([import-memory.md](import-memory.md#engram)).
- **Engram prompts and sessions** are not imported.

## Checklist (one per store)

```text
Store: ____________  Class: __  Decision: migrate / replace / stay  Data owner: personal / employer
[ ] M0  Row in the private inventory, approved by the owner
[ ] M1  Tool closed; snapshot made with .backup + journal_mode=DELETE; distinct counts read with immutable=1;
        no side files; SHA-256 and size recorded
[ ] M2  Engine 0.33+ (brain version; unify report --help lists -max-new)
[ ] M2  Rehearsal copy made in a new folder; git remote removed; data_dir: . ;
        brain status --config <copy>/brain.yaml shows the copy; every command uses that --config
[ ] M2  index --rebuild on the copy before the first report or digest
[ ] M2  Connection added; fingerprint recorded; store read twice
[ ] M2  unify report + unify verify: result pass; counts match M1; <live> noted;
        overlap line as expected (--max-new gate passes; live in other projects 0 unless planned)
[ ] M2  Digest --all without --limit: truncated: false, scanned = <live>;
        verify --expect-stage proposed: result pass
[ ] M2  Promote dry run = real run; second promote = 0; failed = 0;
        skipped_duplicate dismissed with --dismiss-duplicates (dry run = real run);
        report WOULD 0, PENDING 0, stage promoted; verify --expect-stage promoted: result pass
[ ] M2  verify --sample 20 --expect-fingerprint --expect-stage promoted: 6 of 6 pass;
        3-4 records checked by origins
[ ] M2  Relations (Engram): dry run = real run; second run writes 0; pending supersedes judged
[ ] M2  Bulk review: failed = 0; second run reviews 0
[ ] M2  index --rebuild; search finds an imported record; doctor has no fail
[ ] M3  20-50 questions with reference_hit; parity pass or signed off; baseline written
[ ]     Rehearsal outputs saved in the private inventory
[ ] M4  brain status --config <data-dir>/brain.yaml; same counts as the rehearsal
        (sum of promoted over the batch files; failed 0; WOULD and PENDING 0); every promote JSON kept
[ ] M4  verify passes; brain sync --push shows ahead: 0
[ ] M4  Parity set re-labelled; eval on the real directory against the baseline ok
[ ]     Rollback (only if needed): trash the saved record_ids; undo with record restore, or redo with
        promote --source --reopen --trashed-since <rollback time> (dry run first, read the ids), then
        --yes and promote again (new ids: keep the new JSON, re-label parity)
[ ] M5  Parallel run of __ days; every miss fixed or explained
[ ] M6  Configs backed up; old MCP server removed; instructions changed; agents sync; doctor clean;
        new session starts in every harness; no reference to the old tool
[ ] M7  Snapshot read-only; hash and fingerprint unchanged; deletion only on the owner's word
[ ]     Rehearsal copy deleted; snapshot deleted unless kept as the archive
```
