# Memos

A memo is a personal scratch note: a phone-number-sized thought, a link, a half-formed plan. It is
the third thing the brain stores for you next to curated records (notes, decisions, attempts,
handoffs) and ideas (agent-first TODOs). Memos are meant to be written fast and never get in the
way of retrieval.

This is the user-facing guide. The wire contracts live in [cli.md](cli.md#memos),
[mcp.md](mcp.md) (`brain_memo`) and [localapi-v1.md](localapi-v1.md) (`/v1/memos`).

Memos need a local or git data directory. Server mode has no memo store: the CLI reports
`unsupported`, the local API answers `400 unsupported` and MCP refuses the call.

## What a memo is for

| Use | Not for |
|---|---|
| Quick capture, a reminder to yourself, a snippet to paste later | Facts the next session must know: use `brain note` or `brain decision` |
| A scratch pad next to an idea or a record (anchored memo) | Things with a due date: use `brain idea` |

A memo has an optional title, a Markdown body, a pin flag and two optional anchors: an idea id and
a record id. With no title, the first non-empty body line is the title.

## Personal by default

Without `--project` and without an anchor, a memo goes to the `personal` project. The engine never
creates that project on its own:

- CLI: `brain memo add "text"` exits 1 and asks for `--create-personal`; add the flag once to
  confirm.
- Desktop: a confirmation dialog, then the same request with `create_personal: true`.
- Local API: `POST /v1/memos` without `create_personal: true` is `400 validation`.
- MCP: `brain_memo(action=add)` refuses with a hint and needs `create_personal=true`.

An anchored memo follows its idea into that idea's project. An explicit project must already be
registered; it is never created by a memo write. The idea anchor must name a live idea, and with an
explicit project it must belong to that project; otherwise the write is a `memo.links.idea`
validation error.

## Files on disk

One Markdown file per memo, like ideas:

```text
projects/<project>/memos/memo-YYYY-MM-DD-<slug>-<ULID>.md
projects/<project>/trash/memos/<file>          reversible delete
```

```markdown
---
project_id: personal
kind: memo
updated_at: 2026-11-28T10:15:00Z
schema_version: 1
id: memo-2026-11-28-call-the-bank-01J...
title: Call the bank
author: human            # human | agent
source: cli              # desktop | cli | mcp | api
harness: opencode        # optional, agent memos
links:                   # optional anchors
  idea: idea-2026-11-27-...
  record: decision-...
pinned: false
created_at: 2026-11-28T10:15:00Z
updated_by: human
---
Body in Markdown.
```

Files are written atomically and create-only. A file that cannot be parsed or whose id disagrees
with its name is reported as a problem row (`brain memo list` prints a `PROBLEMS` section); it is
never rewritten or returned as an empty memo. A list over every project also reports the problem
rows of orphan project directories (a project removed from the registry), whose memos it shows.

The date in the id is the UTC date of `created_at`. A write that brings its own id (an import)
must keep that rule: a mismatch is a validation error, and the id is never regenerated.

## Limits

| Field | Limit |
|---|---|
| Body | 64 KiB (65 536 bytes) |
| Title | 200 characters |
| Local API page | `limit` 1..200 (default 100), with an opaque cursor |
| MCP page | `limit` 1..200 (default 50), with an offset cursor |
| CLI `list` | `--limit` default 100; `0` means the engine cap of 2000 |

A field over its limit is a validation error and nothing is written.

## Redaction

Memo text is redacted before it is written, with the same redactor ideas use: secrets such as
tokens and keys in the title, body and harness are replaced, on create and on every edit. The
engine does not log memo bodies; errors name the path and the id, not the content. Keep passwords
out of memos anyway.

## Search, context and export

Memos are personal, so they stay out of everything an agent reads by default:

- `brain_context` and `brain context` never include memos.
- A plain `brain search` or `brain_search` excludes the `memo` kind (ideas stay in it); ask for
  memos with a kind filter: `brain search --kind memo "bank"`. The `--kind` help text lists only
  the older kinds, but `memo` is accepted.
- `brain export` leaves memos out; `brain export --include-memos` adds them (and
  `--include-ideas` adds ideas). `brain import` reads those lines back create-only: an id that is
  already stored with the same content is `unchanged`, a different content under the same id is a
  `conflict`, and nothing is overwritten. See [exchange.md](exchange.md).

Memos are in the derived search index (kind `memo`); a failed index update after a write is
reported as "written but not indexed" and the next search repairs it. `brain memo list --query`
reads the files directly and does not need the index.

## Trash and restore

`brain memo rm <id>` moves the file to `projects/<project>/trash/memos/`. `brain memo restore <id>`
brings it back; a restore that would collide with a live file is a conflict. A repeated trash of
the same id keeps both copies (the later file gets a `-N` suffix). There is no purge command, API
route or MCP action: removing a trash file for good is a manual file operation.

## Concurrent edits (CAS) and agents

Every edit is a compare-and-swap on `updated_at`:

- Local API: `PATCH /v1/memos/{id}` requires `expected_updated_at`. A stale value is
  `409 conflict` with `error.current_revision` and `error.memo` (the stored memo), and nothing is
  written. Re-read, merge, retry.
- CLI: `brain memo edit <id> --expected-updated-at <rfc3339>` takes the `updated_at` from
  `brain memo show <id> --json`; a stale value exits 1 and prints the current revision. Without the
  flag the CLI edit is a plain human edit.
- MCP: `brain_memo(action=update|pin|unpin)` takes `expected_updated_at`. A stale value is a
  retryable `CONFLICT` carrying the current revision.

An agent can never edit a human memo blindly. The MCP caller is always `author=agent`; changing
the title, body or pin of a memo with `author: human` or `updated_by: human` (an agent memo the
owner edited since) without `expected_updated_at` is refused with
`memo.expected_updated_at: required to edit a human memo`. The guard runs under the store lock on
the freshly read memo, so a memo that a human touched a moment ago is still protected. Trash and
restore are reversible and are not guarded. Whoever last changed a memo is recorded in
`updated_by`.

A protected project (`limits.protected_projects`, `limits.protected_globs`) refuses memo writes the
same way it refuses ideas.

## Quick reference

```sh
brain memo add --create-personal "call the bank"      # first memo creates personal
brain memo add --idea <idea-id> --body-file notes.md  # anchored; project follows the idea
brain memo list --pinned                              # every project; --project limits it
brain memo show <id> --json                           # prints updated_at for CAS
brain memo edit <id> --body-file new.md --expected-updated-at 2026-11-28T10:15:00Z
brain memo rm <id>   ;   brain memo restore <id>
brain search --kind memo "bank"
brain export --out memos.zip --include-memos
```
