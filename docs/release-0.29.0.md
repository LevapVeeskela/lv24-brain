# Release 0.29.0 - Memos, idea follow-ups and session attribution

Status: released 2026-11-29.

## Summary

Engine 0.29.0 adds **memos**, a personal scratch-note kind behind the desktop
Notes widget. It also ships the 0.28 Ideas audit fixes and four idea features:
natural-language due dates, snooze, agent proposals through the Inbox and a
weekly review. Agent-written records now carry **session attribution**: the
harness and session that produced them. Desktop 1.9.0 consumes the same
contract (the notes window, the Review tab and Inbox idea proposals).

Data schema stays **1** and the local index stays at **11**, so nothing
reindexes. Server mode moves Postgres to schema **11**. MCP record writes now
**require** `session_id` and `harness`. That is the one breaking change for
agents; see [Compatibility](#compatibility-and-breaking-changes).

## What changed

### Notes widget: memos

- New record kind `memo`, one file per memo at
  `projects/<project>/memos/memo-<YYYY-MM-DD>-<slug>-<ULID>.md`, with the ideas
  file model: create-only atomic writes, a global id and problem rows for
  unreadable or duplicated files. A memo has an optional title, a Markdown body,
  a pin flag and optional idea and record anchors.
- **Personal by default.** Without a project or an anchor a memo goes to the
  `personal` project, which is created only after confirmation:
  `--create-personal` on the CLI, `create_personal: true` on the API and MCP. An
  anchored memo follows its idea's project. An explicit project must already be
  registered.
- **Reversible trash, no purge.** `rm` moves the file to
  `projects/<project>/trash/memos/`, `restore` never overwrites a live file, and
  a repeated trash keeps both copies.
- **Compare-and-swap edits.** Every edit checks `updated_at`. An agent can never
  edit a human memo blindly: without `expected_updated_at` the edit is refused.
  The guard runs under the store lock.
- **Out of agent context.** Memos never enter `brain context`/`brain_context`
  and are excluded from default search; `--kind memo` finds them.
  `brain export --include-memos` (and `--include-ideas`) adds them to an
  export, and import reads them back create-only.
- Limits: body 64 KiB, title 200 characters. Text is redacted on create and on
  every edit, and bodies are never logged.
- Surfaces:
  - CLI: `brain memo` (`add`, `list`, `show`, `edit`, `rm`, `restore`, `pin`,
    `unpin`).
  - MCP: `brain_memo`, the 19th tool.
  - Local API: `GET`/`POST /v1/memos`, `GET`/`PATCH`/`DELETE /v1/memos/{id}`
    and `POST /v1/memos/{id}/restore`. A stale `PATCH` is `409` carrying the
    stored memo.

The guide is [memos.md](memos.md).

### Ideas

- **Audit fixes.** `MutateIdea` is atomic under a file lock, so CAS and field
  merges are race-free. Duplicated ids become problem rows and are rechecked
  under the lock, so a cross-project move is not a problem. MCP problem
  refusals are non-retryable and redact the reason. The `409` problem field,
  `problems=false`, list and brief ordering, readback-failure index refresh and
  orphan project problem rows are fixed. Restore refuses an idea that is live
  elsewhere or invalid in trash.
- **K3 natural-language due dates** (en + ru): `fri 9:00`, `in 3 days`,
  `in 2h`, `через 2 ч`, `next week` (the next Monday strictly after today). The
  CLI `--due` and `snooze --until` share one grammar. MCP and the local API
  reach it through `parse_due` on `add`.
- **K4 snooze.** `brain idea snooze`, `brain_idea(action=snooze)` and
  `POST /v1/ideas/{id}/snooze` move the due only. All-day stays all-day, timed
  stays timed, the status never changes and write protection applies.
- **K5 propose to the Inbox.** `brain_idea(action=propose)` writes an idea
  proposal to the owner's Inbox instead of an idea. Accepting it creates the
  idea. The proposal connection id `agent` is reserved on create, and
  protected targets and the size limits are checked at propose time.
- **K6 weekly review.** `brain idea review`, `brain_idea(action=review)` and
  `GET /v1/ideas/review` list overdue, stale, undated and old someday ideas.
  Each idea appears in its first section only, and the review never changes a
  status.

### Session attribution

- Notes, decisions, attempts and handoffs written by an agent record `session`
  and `harness`. After a content-changing `topic_key` upsert they also record
  `last_session`/`last_harness`. The creator pair never changes, and a human
  upsert clears the last-writer pair.
- The session-start hook prints the pair to pass, and the session-end hooks
  attribute automatic handoffs and decisions. A Codex checkpoint replay is
  attributed to the session that produced it.
- CLI writes accept `--session`/`--harness`; without them a CLI write stays
  human.
- `brain record show`, `brain_record(action=get)`, the `memory://record/{id}`
  resource and the local API return the fields when present (`omitempty`).
- Server mode persists the pair (Postgres migration 0011) and accepts full
  client provenance on record creation.
- `brain_idea` and `brain_memo` writes accept the pair optionally. On idea
  `add` with a `source`, `harness` fills `source.harness`; a memo stores its
  `harness`. `session_id` is validated and not stored on these kinds.

See [mcp.md §6.4](mcp.md#64-session-attribution) and the quickstart's "Session
attribution (0.29)" section.

## Compatibility and breaking changes

- **MCP record writes require `session_id` + `harness`.**
  `brain_note(action=record)`, `brain_decision`, `brain_attempt` and
  `brain_handoff` refuse a write without both values (`INVALID_ARGUMENTS`). So
  do the writing Engram aliases `mem_save`, `mem_update`,
  `mem_capture_passive`, `mem_session_summary`, `mem_session_finalize` and
  `mem_session_end`. The aliases map `session_id` to the record and set
  `harness: engram`. Calls that write nothing stay exempt:
  `brain_note(action=suggest_topic)`, `mem_session_end` with an empty summary
  and a `mem_session_finalize` replay. Pass the values the session-start
  context prints, or the parent session's values in a subagent.
- **Idea and memo reads refuse the pair.** `session_id`/`harness` on
  `brain_idea` or `brain_memo` `list`/`get`/`brief`/`review` is
  `INVALID_ARGUMENTS`. `brain_note(action=suggest_topic)` tolerates it.
- **Postgres schema 11.** Migration `0011_record_attribution.sql` adds empty
  defaulted columns to notes, decisions, attempts and handoffs. Pending
  migrations on an existing schema need a backup and
  `BRAIN_DATABASE_BACKUP_CONFIRMED=1`. Migrations are forward-only.
- **`POST /v1/memos` with an unknown `idea_id`** now returns `400 validation`
  (`memo.links.idea`) instead of `404`.
- **Protected globs match the real file name.** `protected_globs` is checked
  against `<kind>-<date>-<slug>-<ulid>.md`. A glob anchored at the slug start,
  such as `projects/*/ideas/call-*`, no longer matches creates. Use the
  `idea-*` / `memo-*` shapes.
- **One CAS conflict is possible after upgrade.** Idea and memo `updated_at` is
  read as whole seconds. A CLI or MCP client holding a fractional token from a
  hand-edited file may see one conflict; re-read and retry.
- **Pair engine 0.29 with desktop 1.9.** Desktop 1.8 against engine 0.29 shows
  Inbox proposals of the new kind `idea`, which it predates.
- Everything else is additive: a new kind, new optional frontmatter fields, new
  routes, new CLI commands and one new MCP tool. Records written before 0.29 have
  no attribution, stay valid and read as unknown. Data schema stays 1. The
  local index stays 11.

## Limitations

- **Memos and ideas are local/git only.** Server mode reports `unsupported` on
  the CLI, `400 unsupported` on the local API and refuses MCP calls.
- **No memo purge.** Removing a trashed memo for good is a manual file
  operation.
- **Proposals and idea/memo sessions are not stored.** `propose` validates the
  pair and drops it, because a proposal has no provenance field. `session_id`
  is not stored on ideas or memos.
- **Session ids are machine-local.** Reopening a session works only on the
  machine that hosted it (`opencode --session <id>`, `claude --resume <id>`,
  `codex resume <id>`).
- **`brain_state` stays unattributed.** It keeps its own provenance.
- The 0.28 limits still apply: desktop-only reminders, one-way `.ics` export
  and no idea merge driver.

## Validation

Local verification on Windows (Go 1.27), from the release tree:

| Check | Result |
|---|---|
| `go build ./...` | pass |
| `go vet ./...` | pass |
| `go test ./... -count=1` | pass, 57 packages; no `-p` override and no flake |
| `gofmt` on changed Go files (CR-stripped copies) | no formatting diff |
| Python launcher tests (`python -m unittest` in `python/`) | pass, 7 tests (`compileall` clean) |
| `brain mcp --list-tools --json` | 19 tools, 9 annotated read-only |
| `brain mcp --list-tools --json --read-only` | 12 listed tools |

The merge of the attribution and notes branches was gated on its own as well.
The race run of `internal/mcpserver`, `internal/adapters/fsstore` and
`internal/adapters/localapi` passed. A one-off `internal/app` git-push flake
under race load did not reproduce. The OpenCode plugin tests passed 22/22.

## Upgrade

```sh
brain update --yes                          # on every machine
brain doctor
brain mcp --list-tools --json                # 19 tools, 12 with --read-only
brain idea review --json
```

Restart every MCP host so it reads the new tool list. Make sure agents pass the
session pair from the session-start context. Upgrade the desktop to 1.9.0. In
server mode, back up and confirm the migration. The detailed steps are in the
[runbook](runbook.md#upgrade-to-029). Local and git modes need no data
migration and no new environment variable.
