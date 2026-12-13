# CLI

`brain` is the single command-line entry point. It works in `local` and `git` modes directly against
a data directory, and in `server` mode through the HTTP API. This page is a map; the generated
command reference lives at <https://brain.lv24.by/reference/cli/>.

## Configuration

Commands resolve `brain.yaml` in this order: `--config <path>`, `$BRAIN_CONFIG`, `./brain.yaml`,
then the pointer written by `brain config use <path>`. Local and git modes need `data_dir`; server
mode needs `server_url`.

```sh
brain init --mode local --data-dir ~/brain
brain config use ~/brain/brain.yaml
brain status
```

## Command groups

| Group | Commands |
|---|---|
| Start and onboard | `init`, `onboard`, `doctor`, `config`, `discover`, `project`, `agents` |
| Session context | `open`, `bootstrap`, `context`, `catchup`, `session`, `mcp` |
| Write records | `note`, `decision`, `attempt`, `handoff`, `state` |
| Ideas | `idea` (`add`, `list`, `show`, `edit`, `done`, `reopen`, `snooze`, `drop`, `rm`, `restore`, `brief`, `review`, `mute`, `ical`, `match`, `start`, `release`, `defer`, `confirm`, `accept`), `plan` |
| Memos | `memo` (`add`, `list`, `show`, `edit`, `rm`, `restore`, `pin`, `unpin`) |
| Reflection | `reflect` (`prepare`, `submit`, `feedback`, `worker`), `takeaway` (`list`, `show`, `accept`, `reject`, `retire`, `promote`) |
| Curate and review | `review`, `duplicates`, `consolidate`, `promote`, `digest`, `unify` (`report`, `verify`, `relations`), `record`, `prompt` |
| Read and navigate | `search`, `get`, `timeline`, `links`, `relation`, `graph` (`export`), `journal`, `status` |
| Sync and index | `sync`, `index`, `hooks`, `event`, `graphs`, `code` |
| Connectors | `connection`, `connector`, `agent`, `secret` |
| Server mode | `login`, `logout`, `password`, `token`, `serve` |
| Portability | `migrate`, `export`, `import`, `dataset` (`recipes`, `build`, `inspect`; server: `jobs`, `status`, `wait`, `download`, `cancel`, `delete`, `consent`) |
| Maintenance | `update`, `eval`, `completion`, `version`, `help` |

`brain help` is authoritative for flags. Common task-shaped entry points:

```sh
brain open                                  # session-start brief for the current project
brain context "add retry to sync push"      # task-shaped context pack
brain search "checkpoint" --since 7d         # full-text search
brain search "checkpoint" --hybrid --explain # one hybrid search (embeddings needed), see search.md
brain eval --hybrid [--config brain.yaml]   # lexical and hybrid columns and the hybrid gate, see eval.md
brain eval --corpus <copy> --tasks q.json   # a question set against a real data directory, read-only; parity verdict, see eval.md
brain review                                # stale knowledge and pending proposals
brain idea brief                            # today's ideas for the session block
brain idea review [--stale-days 14]         # weekly review: overdue, stale, undated, old someday (read-only)
brain plan [project] [--json]               # backlog: in work, next, from agents, unconfirmed, stuck claims
brain memo add "call the bank" --pin       # personal scratch note
brain sync --status --json                  # read-only sync state
brain sync --push                           # commit, rebase, push
brain sync --outbox [--json]                # server mode: replay queued hook writes
brain record list --as-of 2026-11-01         # historical view
brain record show <id> [--json]             # one record; prints its external origins when it has any
brain graph export --format json --project P # knowledge graph (json|graphml|dot|mermaid), see graph-export.md
brain export --out <dir> --scrub [--strict]  # bundle with credentials and personal data replaced, report printed; see exchange.md
brain export --out me.zip [--scope org|user:<id>] [--reason "..."]  # server mode: archive of what you may read; see deploy.md
brain import --from me.zip --dry-run [--create-projects] [--visibility project]  # server mode: superadmin import; see deploy.md
brain dataset build --recipe decision-rationale --out <dir>  # training dataset from consented projects; see datasets.md
```

`brain record show` prints an `origins:` block (one `system  id  first_seen` line per origin, the
primary origin marked `(primary)`, `-` for an unknown first sighting) and `--json` adds an `origins`
array of `{system, id, first_seen, primary}`; both are omitted for a record without external ids.
`brain record merge` shows the survivor's resulting origins the same way (`origins` in `--json`).
See [schema-compat.md](schema-compat.md#identity-map).

`brain digest --source <memory-connection> [--rule memory] [--all] [--propose-removed]` turns
imported memory items into proposals: an item under 40 runes is counted as `too_short`; an exact
duplicate of a curated record of the project, or an item a live record of the project already
carries as its external id (identity map), is not proposed (`duplicates`); an item whose external
id only live records of other projects carry is not proposed (`imported elsewhere`,
`imported_elsewhere` in `--json`), nor one only trashed records of any project carry (`removed
earlier`, `removed_earlier`) unless `--propose-removed` (with `--source` only) is given; only
counts leave the digest, never the other project or its records. The lookup needs a built,
current search index: without one (never built, or built before the data directory's git HEAD
moved) the digest exits 1 with `the identity map cannot recognise memories imported earlier: …;
run brain index --rebuild`; a near duplicate by text (simhash) or, with embeddings enabled, by the stored
foreign vector (cosine at least 0.92) is proposed with "near duplicate of <id>"
(`near_duplicates`, of them `vector_near_duplicates`; `near_duplicate_of` in `--json`). The
output says whether the vector signal was on (`vector signal: on|off (reason)`, `vector_signal`
in `--json`); it is bounded per run (2,000 lookups, 20 s, then `off (budget exceeded)`), and
Ctrl-C stops the digest. Scanned = duplicates + imported elsewhere + removed earlier + too short +
skipped + created + updated + unchanged; near duplicates are part of the last three. A promoted memory is `origin: import`, `reviewed: false`, and stays out of agent
context until `brain record review <id>`. The digest window uses the memory's own dates, so an
old store needs `--all`. `--all` without `--limit` scans every stored item; without `--all` a run
scans at most 500, and `--limit N` caps it at N. A capped run starts again from the first item
when rerun, so a truncated `--write` run prints on stderr that only a larger `--limit`, or `--all`
without `--limit`, reaches the rest (exit 0). An uncapped `--all` run prints one line per proposal,
and the vector lookup budget (2,000 lookups or 20 s) covers the whole run, so near-duplicate marking
by vector can stop partway on a large store (`vector signal: off (budget exceeded)`). See
[import-memory.md](import-memory.md).

`brain promote --source <connection> [--project <id>] [--kind note|decision|attempt]
[--min-confidence 0..1] [--limit N] [--include-near-duplicates] [--dismiss-duplicates] [--dry-run]
[--allow-protected] --yes [--json]` promotes the pending proposals of one memory connection in proposal id order, each
through the same steps as `brain promote <id>`; the records stay quarantined. It is for memory
connections only. Each proposal is checked as read again under its lock, first match wins: gone
(`skipped_gone`), finished by another writer (`skipped_locked`), another digest rule
(`skipped_rule`), other kind, low confidence, snoozed, stale, near duplicate, then a memory a live
record of another project already carries (`skipped_imported_elsewhere`; `brain promote <id>` refuses
the same proposal unless `--allow-duplicate`), then at write time an exact duplicate
(`skipped_duplicate`). `--dismiss-duplicates` dismisses, under the same lock, the
`skipped_duplicate` proposals with the reason `duplicate of <kind> <record id>`
(`dismissed_duplicates`) and the `skipped_imported_elsewhere` ones with the reason `imported
elsewhere` (`dismissed_imported_elsewhere`); a dry run prints them as `would_dismiss_…`, a rerun
dismisses nothing more, and the flag exits 2 with a proposal id or `--reopen`. The run needs a
built, current search index, like the digest (exit 1 otherwise). Another failure is counted as `failed` with a reason class
and the run goes on. `--json` adds `interrupted`, `record_ids`, `record_ids_truncated`, `failures`
and `failures_truncated`. `--yes` is required unless `--dry-run`, which writes no record, proposal or lock file (a
pending index repair is completed first and writes under `index/`) and predicts
the skips, the write-time refusals and the duplicates. A proposal id, `--dismiss`, `--force`,
`--allow-duplicate`, `--title`, `--as`, `--status`, `--snooze` or `--unsnooze` with `--source`, a
blank `--source`, an unknown or non-memory connection, an unknown or protected project, or server
mode exits 2; any failed proposal exits 1; Ctrl-C prints the summary and exits 130, and a rerun
continues. Time per record grows with the number of records in the project (2,000 proposals took
5 min 50 s on the test machine).
`brain promote <proposal-id> --reopen [--project <id>] [--dry-run] [--json]` puts a promoted
proposal back to pending when its record is not live (trashed or deleted); it writes no record and
deletes nothing, and the next `brain promote <id>` creates a new record id. A live record is
refused (exit 1, trash it first), a pending or stale proposal is an idempotent `already pending`
(exit 0), and a dismissed proposal or an idea proposal is a conflict (exit 1). When the record was
absorbed by a merge or archived by consolidation, the reopen still runs and adds a `note:` line
naming the survivor or the consolidation manifest (`merged_into` and `archived_by` in `--json`).
`--yes` is accepted and ignored here. `--reopen` with `--dismiss`, `--as`, `--status`, `--title`,
`--force`, `--snooze`, `--unsnooze`, `--allow-duplicate` or `--allow-protected` exits 2.
`brain promote --source <connection> --reopen [--project <id>] [--kind note|decision|attempt]
[--trashed-since <duration|date|time>] [--limit N] [--dry-run] --yes [--json]` does the same for
every promoted proposal of one memory connection in proposal id order. Without `--trashed-since`
it brings back every proposal whose record is no longer live, including records trashed on
purpose: run `--dry-run` first, read the `would reopen: <proposal-id> (old record <record-id>)`
lines, and pass the time of the rollback. `--trashed-since` takes a duration (`2h`, `7d`), a date
(local midnight) or an RFC3339 time; a time in the future exits 2. It keeps only records with a
trash copy whose `trash` event in the journal is at or after that time: the trash times come from
the journal, written with the clock of the machine that trashed the record, so a record trashed
without a journal entry is not selected.
Bulk reopen skips (`skipped_consolidated`) records a merge absorbed (marked on the trash copy) and
records that an applied consolidation manifest on this machine lists. `backups/` is not synced, so a
consolidation run on another machine, or one whose manifest was lost, is not recognised: one more
reason to pass `--trashed-since`. A consolidation manifest that cannot be read stops the bulk run
before any write (fix or remove the file, or reopen single proposals by id); a single `--reopen`
still runs and prints one `brain promote: warning:` line on stderr (`history_warning` in `--json`)
when that history cannot be read. Known limit: a record a consolidation archived, that you restored
by hand and later trashed again, still counts as `skipped_consolidated`; reopen it by id.
Counters: `selected`, `reopened`, `skipped_live` (the record is live, also when restored or
promoted again after the listing), `skipped_consolidated`, `skipped_not_trashed_since`,
`skipped_locked` (another writer reopened it, or promoted it to a record that is not live,
meanwhile), `skipped_gone` (the proposal was deleted),
`failed` and `remaining`; `--json` adds `project`, `connection`, `dry_run`, `interrupted`,
`proposal_ids` and `record_ids` (index by index, at most 1,000 each, with `proposal_ids_truncated`
and `record_ids_truncated`), and `failures` with `failures_truncated`. Exit codes as for bulk
promotion; `--trashed-since` without `--reopen` exits 2. A connection promoted into two projects
needs `--project`. Without `--reopen`, `brain promote <id>` on a promoted proposal whose record is
gone still exits 0 with `already promoted`, says the record is not among the live records and names
`brain record restore <record-id>` and `brain promote <id> --reopen`; `--json` adds
`record_missing`. `brain record restore <id>` refuses (exit 1) a record whose `source.proposal_id`
another live record already holds, naming that record, and `brain record merge --rollback` refuses
the whole rollback before any write when it would restore such a record; both hold the lock of each
affected proposal while they check and write. In local and git mode proposals
are machine-local, so reopen on the machine that promoted. In server mode they
live on the server: `brain promote <id>` promotes, dismisses or snoozes one
proposal there, while `--reopen` and bulk `--source` exit 2, because the server
does not store a record's source and cannot tell whether a promoted record is
still live. From 0.34 a promotion (without `--title`, `--dry-run` or `--dismiss`,
and not of an idea) runs the local checks and then calls
`POST /v1/proposals/{id}/promotion`, which writes the record and the promoted
mark in one server transaction; against an older server, which answers that
route with 404 or 405, it falls back to the claim, record create and mark
calls of earlier releases.
`brain record review --source <connection> [--project <id>] [--limit N] [--dry-run] --yes [--json]`
marks reviewed every unreviewed record whose primary origin is that connection, like
`brain record review <id>`; other origins are never touched, a malformed origin is counted as
`skipped_malformed`. An unknown connection or server mode exits 2, Ctrl-C exits 130. Neither is an
MCP tool. See [import-memory.md](import-memory.md#bulk-promotion-and-review).

`brain unify report [--source <connection>] [--project <id>] [--max-new N] [--json]` is a
read-only report per memory connection: raw items (live, tombstoned) and the last run; a dry run of
the memory digest (columns `DUP`, `ELSEWHERE` (imported elsewhere), `REMOVED` (removed earlier),
`SHORT`, `SKIP`, `WOULD`, and the near duplicates among the would-be proposals with those found by
vector; read = duplicates + imported elsewhere + removed earlier + too short + skipped + would
propose); stored proposals by status (pending, promoted, dismissed, stale); per connection the
details `stage incomplete|proposed|promoted` (the definition `unify verify --expect-stage` uses) and
`overlap: N live in the project, N live in other projects, N only in the trash, N new, N too
short, N skipped` (the same dry run, so `new` always equals `WOULD`; `overlap` and `stage` in
`--json`, summed in `totals.overlap`); `--max-new N` exits 1 after printing the report when `new`
over the listed connections is above N, or when a listed connection has a problem (its digest did
not run); a negative N exits 2; and, with embeddings enabled, the vectors of the
connection's records (reused from the store, re-embedded, not embedded yet) with the source's space
compared with the active one. Embeddings off: the vector columns say `off` and no sidecar is
created. An unknown or non-memory `--source` or an unknown `--project` exits 2; server mode exits 2 (the raw zone lives in a
local or git data directory). Without a built, current search index the report exits 1, like the
digest. `--json` uses snake_case keys. See
[import-memory.md](import-memory.md#the-unify-report).

`brain unify verify --source <connection> [--project <id>] [--sample N] [--seed N] [--fingerprint |
--expect-fingerprint <hex>] [--expect-stage proposed|promoted] [--json]` checks one memory
connection, read-only: the digest dry run accounts for every item (`digest_reconciles`, which also
reports `not_proposed`, memories without a proposal, and `pending`, every stored pending and stale
proposal of the connection in the project, the `PENDING` + `STALE` of `unify report`); the store's own count minus the raw zone equals
exactly what the source and the host skipped (`source_count`: host skips of every run for an
incremental source, of the newest run for one that rereads the whole store; not applicable when
the source cannot count; a store file a run skips whole fails); the newest run finished ok and
changed nothing (`last_run_clean`); with `--sample N`, N promoted records chosen by `--seed`
(default 1) hold the text promote derives from their memory for their kind (`sample_matches`); with `--expect-fingerprint`, the store's SHA-256 file fingerprint is unchanged
(`fingerprint`); with `--expect-stage proposed`, every memory to propose has a proposal, and with
`--expect-stage promoted`, also none is pending (`stage`). Without `--expect-stage` the text output
adds a `not finished: not_proposed=N pending=M` line when either is above 0, and the result is
unchanged. `--fingerprint` only prints the fingerprint. Exit 0 when every check passes or
does not apply, 1 when one fails, 2 on a usage error (unknown connection or project, not a memory
source, a fingerprint of a network store, server mode); `--fingerprint` on a store in use exits 1,
and so does a run without a built, current search index (the identity map is unavailable; a
pending index repair is completed first and writes under `index/`). See
[import-memory.md](import-memory.md#verifying-an-import).

`brain unify relations --source <connection> [--project <id>] [--dry-run] [--allow-protected] --yes
[--json]` copies the relations a memory store keeps between its memories (Engram's
`memory_relations`) onto the records already promoted from them: both ends are resolved through
the records' identity map and the relation is written on the source record through the same path
as `brain relation judge`. A judged relation becomes accepted with `verdict_by` `human` or `agent`
from Engram's `marked_by_kind`, except `supersedes`, which stays pending for a person to judge;
unjudged, orphaned, superseded and unknown verbs are counted, not written. A relation judged in the
brain is never overwritten (`kept_existing`, `already`); an accepted import replaces only an
unjudged `relates_to` candidate on the pair, and for symmetric verbs the reverse candidate too
(`replaced_pending`). Imported relations carry no import marker. A second run writes 0. `--yes`
is required unless `--dry-run`. Exit 0, 1 when a record write failed, 2 on a usage error (unknown
connection or project, a source type that cannot read relations, a protected project without
`--allow-protected`, missing `--yes`, server mode), 130 on Ctrl-C. Not an MCP tool. See
[import-memory.md](import-memory.md#relations-between-memories).

`brain index --vectors [--limit N] [--dry-run] [--retry-failed] [--json]` embeds records without
a current vector into the sidecar `index/vectors.db` (needs `embeddings.enabled: true`;
`--rebuild --vectors` first rebuilds the lexical index; `--retry-failed` ignores the back-off of
records the provider refused before). Progress goes to stderr; Ctrl-C stops between batches; exit
1 when the provider stops the run, 2 on a usage error. See [embeddings.md](embeddings.md).

## Ideas

`brain idea` is the agent-first TODO layer and, since 0.34, the project backlog that agents read,
take from and add to; `brain plan` is the owner's view of it. The full contract, including every
refusal, is [ideas-contract.md](ideas-contract.md) (§19 for the backlog). Ideas are local and git
mode only: in server mode every idea command and `brain plan` answer "not supported".

```sh
# capture and manage (the owner, or an agent on the owner's explicit request)
brain idea add "Call the dentist" --due "fri 9:00" [--project p] [--priority high] [--tag t]
brain idea list [--open|--done|--all] [--status s,...] [--project p|all] [--due today|week|overdue] [--json]
brain idea show <id> [--json]
brain idea edit <id> [--title t] [--status s] [--project p] [--due <when>] [--clear-due] [--json]
brain idea done <id> [--note "..."] [--commit <hex>]
brain idea reopen <id>  /  brain idea drop <id> [--reason "..."]
brain idea snooze <id> --until "next week" [--expected-updated-at <rfc3339>]
brain idea rm <id>  /  brain idea restore <id>
brain idea brief [--scope current|all] [--max 3] [--json]   # the workspace-root session block
brain idea mute [--days 7] [--off]                          # silence the session greeting here
brain idea ical [--project p|auto|all] > ideas.ics

# the backlog (0.34)
brain plan [project] [--json]                               # in work, next, from agents, unconfirmed, stuck
brain idea review [--project p|all] [--stale-days 14] [--json]
brain idea match "<task>" [--project p] [--limit 5]          # rank open, doing and someday ideas (max 10)
brain idea start <id> [--take-over]
brain idea release <id>
brain idea defer "<title>" --why "<one line>" [--due <when>] [--at HH:MM] [--priority p] [--tag t]
                 [--body-file f|-] [--project p]
brain idea confirm <id>... | --all --project <p>            # owner only
brain idea accept <id>... | --all --project <p>             # owner only
```

Dates:

- `--due` (on `add`, `edit` and `defer`; on `list` it is the `today|tomorrow|week|overdue` window)
  and `snooze --until` accept `today`, `tomorrow`, `YYYY-MM-DD`, RFC3339 or a phrase (en + ru):
  `fri 9:00`, `in 3 days`, `in 2h`, `через 2 ч`, `next week`. `today`, `tomorrow`, a date and a
  day phrase are all-day; a clock time or an hour offset is timed. `next week` is the next Monday
  strictly after today (Saturday gives +2 days, a Monday gives +7). `--at HH:MM` turns a date into
  a timed due. MCP and the local API reach the same parser through `parse_due` on `add`.
- `snooze` moves the due only: an all-day idea stays all-day, a timed one stays timed, and the
  status never changes. A stale `--expected-updated-at` refuses the write. A `someday` idea can be
  snoozed and stays `someday` (only `done` and `dropped` are refused). A timed idea moved to a
  date keeps its local hour and minute and drops the seconds.

Who calls (0.34). `edit`, `done`, `reopen`, `drop`, `snooze`, `rm`, `start`, `release`, `defer`,
`confirm` and `accept` take `--session <id>` and `--harness <name>`. A call with a session is an
agent session; a call without one is the owner. An absent `--session` takes `$BRAIN_SESSION_ID`
and an absent `--harness` takes `$BRAIN_HARNESS` (the Claude Code session hook exports both); an
explicit flag wins and `--session ""` is the owner. Every MCP call is an agent, with or without
`session_id`; the local API is the owner.

The backlog actions:

- `match` ranks the project's ideas against the task text with the lexical index only: it never
  starts an index repair and never sends the text to an embedding provider. No match prints
  `no matching backlog item`; an unusable index adds a `note:` line, never an error. Rows show the
  status, id, title and `claimed by <holder>`, `deferred`, `unreviewed` flags.
- `start` sets the idea `doing` (also straight from `someday`) and records the claim (session,
  harness, machine, time). Another holder's claim younger than 3 days refuses the start (exit 1,
  the holder is named) unless `--take-over`; an older claim blocks nobody. The owner, too, passes
  `--take-over` to start an idea an agent holds. An agent session may not start an idea it
  deferred itself.
- `release` restores the status before `start` (`someday` or `open`). An agent releases its own
  claim or a stale one; the owner releases any claim.
- With a session, `edit --status`/`--project`, `drop`, `reopen`, `rm` and `snooze` of an idea
  another holder has a live claim on are refused (exit 1, the holder is named), and `edit --status
  doing|done` is refused (use `start`/`done`). The owner may do all of them.
- `done --session` completes only an idea the same session started and records it as
  `completion.by: agent, confirmed: false` (with `--commit`); without a session the completion is
  the owner's and confirmed. An unconfirmed completion prints `(by an agent; the owner confirms it
  with brain idea confirm)`.
- `defer` writes an agent-origin, unreviewed idea (`someday`, or `open` with a due; priority low
  unless given). It requires a session and `--why` (one line, at most 200 characters; exit 2
  otherwise), and allows at most 5 per session, trashed ones included. The same normalised title
  or a near-duplicate text of a live idea of the project writes nothing and prints
  `already in the backlog: idea <id> (no new idea written)`; a deferred one counts the sighting.
- `confirm` and `accept` are owner actions: refused (exit 1) for a call with a session. Each prints
  one `confirmed|accepted idea <id>` or `skipped <id>: <reason>` line and a total.
- `review` adds the sections from agents, drop candidates (deferred and untouched for 30 days),
  done by agents (unconfirmed) and stuck claims; nothing changes by itself.
- `edit --status` (and the local API) clears a claim when the idea leaves `doing` and a completion
  when it leaves `done`.

`brain idea propose` does not exist: MCP `brain_idea(action=propose)` queues an idea for the
owner's Inbox (`brain promote`). Engineering follow-ups an agent notices go through `defer`.

Exit codes: `0` success (an empty list or match, a duplicate `defer`, a batch with skipped ids),
`1` refusal or runtime error, `2` usage error.

## Memos

`brain memo` keeps personal scratch notes, one file per memo under `projects/<id>/memos/`. Memos
are excluded from default search, context and export; only an explicit `memo` kind filter finds
them, and `brain export --include-memos` writes them. The full guide is [memos.md](memos.md).
The CLI always writes as the `human` author with source `cli`. Bodies are printed only by
`memo show` (and by `--json` writes), never logged.

```sh
brain memo add "call the bank"               # text; project: personal
brain memo add --project lv24 --title "Retry idea" --pin "backoff on sync push"
brain memo add --idea <idea-id> --body-file notes.md   # project follows the idea
echo "from a pipe" | brain memo add -        # - reads stdin
brain memo add --create-personal "first memo" # confirm creating the personal project
brain memo list [--project p|all] [--idea id] [--record id] [--pinned] [--trashed] [--query q] [--limit 100] [--json]
brain memo show <id> [--json]
brain memo edit <id> [--title t] [--body-file path|-] [--expected-updated-at <rfc3339>] [--json]
brain memo pin <id>   /   brain memo unpin <id>
brain memo rm <id>    /   brain memo restore <id>
```

- `list` covers every project unless `--project` narrows it.
- Without `--project` or `--idea`, a memo goes to the `personal` project. If it does not exist the
  command exits 1 and asks for `--create-personal`; the engine never creates it implicitly.
- `list` shows `showing N of M · --limit 0 for all` when truncated and a `PROBLEMS` section for
  memo files that cannot be read. `--limit` is `0..2000`.
- `edit --expected-updated-at` is a compare-and-swap on the `updated_at` that `show --json`
  prints; a stale value exits 1 and prints the current revision to retry with.
- Human output verbs: `added memo`, `updated memo`, `trashed memo`, `restored memo`. `--json`
  prints `{schema, data}` with `data.memo` (writes, `show`), `data.memos` (`list`) or
  `data.id` and `data.trashed` (`rm`). `data.memo` includes the full `body`, so `--json`
  output of `show` and of every write carries the memo text; list rows omit it.
- `show` of a trashed id exits 1 and names the restore command (`brain memo restore <id>`);
  `brain idea show` does the same for a trashed idea.
- `add` and `edit` read a `--body-file` or stdin up to just above 64 KiB and stop there; a
  memo body is at most 65536 bytes.

## Reflection and takeaways

`brain reflect` is the shell equivalent of the MCP tool `brain_reflect` for agents without MCP;
`brain takeaway` is the review surface for a person. The full guide is
[reflection.md](reflection.md).

```sh
brain reflect prepare --session <id> --harness claude [--project p] [--json]
brain reflect submit --file takeaways.json [--session <id> --harness claude] [--outcome success]
                     [--note "one line"] [--model m] [--project p] [--json]
cat takeaways.json | brain reflect submit --file - --session <id> --harness claude
brain reflect feedback <tk-id> --helpful|--unhelpful --session <id> --harness claude [--project p] [--json]
brain reflect worker [--limit N] [--dry-run] [--retry-failed] [--json] [--config PATH]

brain takeaway list [--project p] [--global] [--polarity positive|negative]
                    [--status proposed|accepted|rejected|retired] [--scope project|harness|global]
                    [--limit 50] [--json]
brain takeaway show <tk-id> [--project p] [--json]
brain takeaway accept|reject|retire <tk-id> [--reason "one line"] [--project p] [--json]
brain takeaway promote <tk-id> --global [--json]
```

- The submit file is one JSON object: `session_id`, `harness`, `outcome`, `note`, `model` and
  `takeaways` (the drafts of the `prepare` schema). Flags override the file values. Unknown fields
  are refused with exit 2 before anything is written, so `origin`, `reviewer`, `status`, `seen` or
  `trust` cannot be set; `reflect submit` always writes `origin: agent`. The file (or stdin with
  `--file -`) is capped at 1 MiB.
- `reflect submit` prints one line per takeaway: `created <id>`, `reinforced <id>`,
  `refused <code>: <message>` or `created <id> contradicts <other>`, then the outcome line.
- `reflect feedback` requires `--session` and `--harness` (exit 2 otherwise): an agent votes as its
  session.
- `reflect worker` runs one pass of the background reflection worker (see
  [reflection.md](reflection.md#background-worker)): `--limit` caps the sessions (default 5,
  at least 1), `--dry-run` lists the candidates, today's budget and a running refusal backoff
  without a call or a write, `--retry-failed` also picks sessions marked `reflection_failed` or
  settled or put off in the worker's state and ignores the run-level refusal backoff (sessions
  that ended more than 14 days ago are never picked). The report counts reflected, failed,
  skipped, error, refused (put off) and settled-without-a-call sessions; per-session errors carry
  a code only and never stop the pass. Exit `2` when reflection is not
  in `worker` or `both` mode, has no provider, or runs in server mode; `1` when the pass stopped on
  a provider error (`provider_unavailable`, `provider_unauthorized`, `provider_blocked`,
  `provider_misconfigured` — also for a `max_input_tokens` below 4000 that is too small for a
  session — `provider_refusing`, also while its backoff runs, with `next call after: <time>`), a
  store-wide error (the state file, the lock, listing sessions) or another running pass; `0`
  otherwise, also when the daily budget ran out (`stopped: budget_exhausted`).
- `takeaway list` trims and lower-cases `--polarity`, `--status` and `--scope`.
- `takeaway accept|reject|retire|promote` act as a person (reviewer `human`): an accept marks the
  takeaway reviewed with trust verified. Transitions: proposed to accepted or rejected, accepted
  to retired. `promote --global` copies an accepted project takeaway to `global/takeaways/`.
- `takeaway list` without `--project` covers every project and the global takeaways; `--global`
  alone lists only the global ones, and with `--project` adds them. `--limit` is `1..500`.
- Exit codes: `0` on success, also when some items of a submit were refused or a later step
  (index, outcome write) failed after every item was stored (a `warning:` line on stderr); `1` when
  every submitted item was refused, or on a runtime failure; `2` for usage and validation errors,
  including every stable refusal code (`reflection_off`, `session_mismatch`, `session_closed`,
  `too_many_items`, `invalid_transition`, `invalid_id`, `not_accepted`, …; `already_reflected` is
  given only to the background worker, which `reflect submit` never is), printed as
  `brain <command>: <code>: <message>`.

## Datasets

`brain dataset` builds and verifies deterministic training datasets: locally in `local` and `git`
modes, as server jobs in `server` mode. There is no MCP tool. The full guide is [datasets.md](datasets.md).

```sh
brain project set <id> --dataset allow|deny      # local/git consent in registry.json (default deny)
brain dataset recipes [--json]                   # list built-in recipes, formats, labels, limits
brain dataset build --recipe <name> --out <dir> [--project <id>]... [--since <t>] [--until <t>]
                    [--kinds <k,...>] [--min-trust verified|stated|inferred] [--harness <h>] [--model <m>]
                    [--include-unreviewed] [--include-proposed] [--format chat|alpaca|sharegpt|dpo|triplets]
                    [--seed <n>] [--validation-percent <0..100>] [--strict] [--keep-rejected] [--dry-run]
                    [--queries <file>] [--include-failed] [--max-examples <n>] [--max-bytes <n>] [--json]
brain dataset inspect <dir> [--samples <n>] [--json]

# server mode (S6 §8): build queues a server job, waits, downloads and verifies
brain dataset build --recipe <name> --out <dir> [--scope me|org] [--reason <text>] [--detach] [selection flags]
brain dataset jobs [--all] [--json]
brain dataset status <job> [--json]
brain dataset wait <job> [--out <dir>] [--json]
brain dataset download <job> --out <dir> [--json]
brain dataset cancel <job> [--json]
brain dataset delete <job> [--json]
brain dataset consent [none|own|org] [--json]
```

- Consent is per project in `registry.json` (`dataset: allow | deny`, absent means `deny`).
  `brain project list` and `brain project show` display the effective value (`dataset` in `--json`).
  `build` refuses any named `--project` without `allow` and prints `brain project set <id> --dataset allow`;
  without `--project` it builds from consented projects and lists excluded ones. No flag or env var bypasses consent.
- `--out` must be outside the data directory (and outside the git data repo work tree) and empty or new;
  `--dry-run` omits `--out` (or checks it without creating it), prints counts (`skipped` per reason) and the scrub report, and writes nothing.
- `--queries <file>` loads labelled queries for `retrieval-triplets` (reports line numbers on bad JSON or query entries); `--include-failed` includes failed sessions (`meta.set=failed`) in `session-trajectories`.
- In server mode `build` is a server job: `--scope me` (default) reads your own records, `--scope org`
  (superadmin) adds users whose consent is `org` (`brain dataset consent org`); the archive is fetched
  through a single-use link, verified against the job and like `inspect`, and only then moved into `--out`
  (a mismatch exits non-zero and leaves nothing). `--queries`, `--include-failed`,
  `--max-examples` and `--max-bytes` are local only; `jobs`, `status`, `wait`, `download`, `cancel`, `delete`
  and `consent` are server only. `brain project set --dataset` is refused in server mode. See
  [datasets.md](datasets.md#server-dataset-jobs).
- `brain dataset inspect` exits `1` when any file hash, size, file list, line count, or `chat` split group check fails.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Runtime failure |
| `2` | Usage or validation error |
| `3` | Unmerged git conflict (reported by `sync` and `onboard`) |

## Session attribution

`brain note`, `brain decision`, `brain attempt` and `brain handoff` accept
`--session <id>` and `--harness <name>`. Pass both or neither:

- both absent or blank: the write stays human (`origin: human`, `reviewed: true`,
  `trust: verified`), exactly as before.
- both present: the record is attributed with `origin: agent`, `session`,
  `harness` and the default `trust: verified`; it gets `reviewed: true` unless
  `security.quarantine_agent` is set, which writes `reviewed: false`.
- exactly one present: the command exits with code 2:
  `pass both --session and --harness`.

The session-start context prints the exact pair to pass in a
`## Session attribution` block; use the harness value it prints (`claude`,
`codex` and `opencode` are this release's hook names). The same pair is the
required `session_id`/`harness` arguments of the four MCP record writes
([mcp.md](mcp.md#64-session-attribution)).

## Agent surfaces

- MCP over stdio: `brain mcp` — see [mcp.md](mcp.md).
- Session hooks: `brain agents sync --hooks [--hooks-events <list>] [--host <h>]... [--check]`
  installs the Claude Code, Codex and OpenCode hooks; `brain session start|end|event` is what they
  call. `--hooks-events` (implies `--hooks`) picks a subset of `start,end,compact,stop,prompt,tool,
  subagent_stop` and removes brain's hooks of the other events, never a foreign hook; the default
  is every event, or `start,end` at `capture.level: off`. A later sync without the flag keeps a set
  chosen with it; `--hooks-events default` returns to the capture default, and an empty list exits 2. Each host prints the events it installed,
  found present or removed. `brain hooks status --agents [--json]` reports per host the installed
  events, Codex trust, the last run and whether the install predates the session events (with the
  refresh command); `brain doctor` adds an `agent hooks` line. See [hooks.md](hooks.md).
- `brain session event --hook claude|codex|opencode [--event <name>]` reads one hook JSON on stdin and
  maps it to start, prompt, tool, compact, subagent_stop, stop or end; prompt and tool take a fast path
  that opens no store or index, compact writes one `[checkpoint]` handoff, and it always exits 0.
- `brain session list [--project] [--harness] [--machine <id-or-name>] [--since] [--status open|closed|abandoned]
  [--limit N] [--json]` lists session records, newest first (default limit 50, `--limit 0` for all);
  `brain session show <id> [--project] [--events [--limit N]] [--json]` prints one record with its
  summary and counters, and `--events` adds this machine's event log (only what the capture level
  stored); `brain session prune [--json]` removes event logs older than `capture.retention_days`.
  Records stay. `brain export --include-sessions` adds session records (never event logs) to a bundle.
  In server mode the capture level comes from the server policy (`GET /v1/policy`), fetched at session
  start and cached for 24 hours as `server-policy.json` in the per-user config directory; without it
  (offline, `401`, an older server) events are recorded at the lower of the local level and `metadata`
  (`off` stays off) and no transcript is uploaded. A fetch failure prints nothing, never fails a hook,
  and is remembered for 10 minutes (`server-policy-failure.json`), so an unreachable server delays at
  most one session start per 10 minutes by up to 3 seconds; local and git modes keep the `capture` block.
- Server client: `brain login` stores one OS-secret-store bundle bound to `server_url`; `BRAIN_TOKEN`
  overrides stored credentials for automation. `brain login --server <url>` (password, `--login` and
  `--password-stdin`) or `brain login --device` (approve a code) also enrols this machine and stores a
  token bound to it with the `read` and `write` scopes; `--scope admin` (repeatable, like `brain token
  create --scope`) adds `admin` when your role allows it, `superadmin` is refused. `<url>` must match
  `server_url`. Each login replaces the previous credential of this machine: a plain `brain login`
  revokes the machine token, `brain login --server` logs out the plain login session (a failure is a
  warning with the command to finish it). `brain logout` revokes the machine token; with the server
  unreachable it keeps the local credential, exits 1 and names `brain token revoke <id>` to revoke it
  later from another signed-in machine. A machine idle for longer than the server's limit (90 days by
  default) is told to run `brain login --server` again. See runbook, section Machines.
- `brain login --device` prints a user code and the link `<server>/device`. That page is not in the
  0.34 web console (the link lands on "Page not found"); approve the code from a machine with a
  login session (`brain login`, not `--server`; any role) through
  `POST /v1/auth/device/approve`, reading the code from stdin so it stays out of shell history:

  ```sh
  read -r CODE   # type the code, then Enter
  BODY=$(printf '{"userCode": "%s"}' "$CODE")
  curl -sS -X POST "$SERVER/v1/auth/device/lookup" -H "Authorization: Bearer $ACCESS" \
    -H 'Content-Type: application/json' -d "$BODY"
  curl -sS -X POST "$SERVER/v1/auth/device/approve" -H "Authorization: Bearer $ACCESS" \
    -H 'Content-Type: application/json' -d "$BODY"
  ```

  `$ACCESS` is a login-session access token (a JWT from `POST /v1/auth/login`), never an API token:
  machine tokens are refused. Check the lookup (machine name, OS, requester address) before
  approving; add `"deny": true` to refuse. Unknown, expired and already decided codes answer `404`.

## See also

- [Quickstart](quickstart.md) — the full first-run walkthrough with expected output.
- [Architecture](ARCHITECTURE.md) — how commands map to use cases and adapters.
- [MCP](mcp.md) — the 21-tool agent surface.
- [Reflection](reflection.md) — takeaways: reflect, review, promote, feedback.
- [Datasets](datasets.md) — recipes, formats, consent, scrubbing, and integrity checks.
- [Status](status.md) — what is shipped and what is still a gap.
