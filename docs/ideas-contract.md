# Ideas contract (0.28)

Status: **frozen for engine 0.28.0 / desktop 1.8.0**; the additive engine 0.29.0 /
desktop 1.9.0 changes (snooze, review, propose, natural-language due, optional
attribution) are marked 0.29; the engine 0.33 backlog (claims, deferred work,
agent completions, `match`, `brain plan`, the `lv24-ideas` merge driver and the
project backlog block) is §19, with the changed rules marked 0.33 where they
apply. The design is
[S9](superpowers/specs/2026-12-11-s9-backlog-in-agent-loop-design.md).
Owner: WS0 (contract freeze)
Authority: `docs/spec-0.28-ideas.md`; this document freezes the exact domain,
storage, CLI, MCP and local-API interface that every later workstream builds
against. If this document and the spec disagree, the spec wins and this
document is fixed in the same change.

Scope: the engine-side contract only. Storage, CLI, MCP, local API, session
brief, index and desktop code are implemented by WS1-WS10; none of them may
rename a field, route, flag or transition listed here without updating this
document and every surface in one change.

- [1. Record model](#1-record-model)
- [2. Frontmatter](#2-frontmatter)
- [3. Go domain contract](#3-go-domain-contract)
- [4. Validation rules](#4-validation-rules)
- [5. Status transitions](#5-status-transitions)
- [6. Time semantics](#6-time-semantics)
- [7. Project resolution](#7-project-resolution)
- [8. Store interface](#8-store-interface)
- [9. CLI](#9-cli)
- [10. MCP `brain_idea`](#10-mcp-brain_idea)
- [11. Local API](#11-local-api)
- [12. Index and search](#12-index-and-search)
- [13. Session brief and reminders](#13-session-brief-and-reminders)
- [14. Problem rows and conflicts](#14-problem-rows-and-conflicts)
- [15. Limits, redaction, privacy](#15-limits-redaction-privacy)
- [16. Compatibility and non-goals](#16-compatibility-and-non-goals)
- [17. Contract test checklist](#17-contract-test-checklist)
- [18. Weekly review (K6)](#18-weekly-review-k6)
- [19. Backlog in the agent loop (0.33)](#19-backlog-in-the-agent-loop-033)

## 1. Record model

One Markdown file per idea:

```
projects/<project_id>/ideas/<idea-id>.md
```

`<idea-id>` is `idea-<YYYY-MM-DD>-<slug>-<ULID>`:

- the date is the **UTC** date of `created_at`, zero padded (`2006-01-02`);
- the slug is `domain.Slugify(title)`, lowercase ASCII, at most 60 bytes,
  `item` when the title has no usable characters;
- the ULID is a lowercase 26-character Crockford base32 id (`domain.NewULID`);
- the id is also the file-name stem, so it must satisfy
  `domain.IsRecordID("idea", id)`.

The id is globally unique; the project is metadata, not part of the id or the
file name. The same id therefore addresses the idea on every surface without a
project selector.

Rules:

- Append is create-only. An existing file with the same id is an
  `ErrTargetExists`; the writer never overwrites it and never adds a numeric
  suffix to the id.
- Edits are in place on the same file (status, due, title, body, tags,
  project). Moving an idea to another project rewrites `project_id` and renames
  the file to `projects/<new_project>/ideas/<same-id>.md`.
- Delete is a move to `projects/<project_id>/trash/ideas/<file>`; it is
  restorable and never removes the file from git history on its own.
- The body is the Markdown after the frontmatter, verbatim. The title is stored
  only in frontmatter and is not repeated in the body.
- A file that cannot be parsed or validated is a problem row, not a silent
  drop; see §14.

## 2. Frontmatter

The on-disk format follows the other brain records: YAML frontmatter delimited
by `---`, one blank line, then the body. `schema_version` is **1** (the data
schema does not change for ideas).

```yaml
---
project_id: lv24-brain-desktop
kind: idea
updated_at: 2026-11-26T10:00:00Z
schema_version: 1
origin: agent
id: idea-2026-11-26-calendar-dark-theme-01jcs6abcdefghjkmnpqrstvwx
title: Тёмная тема для календаря
status: open
priority: normal
due_at: 2026-11-27T18:00:00+03:00
remind_before_minutes: 120
tags:
    - ui
    - calendar
source:
    type: session
    id: ses_01jcs6example
    harness: opencode
created_at: 2026-11-26T10:00:00Z
---
Сделать тёмную тему в календаре. Проверить контраст и клавиатуру.
```

An all-day idea uses `due_date` instead of `due_at`:

```yaml
due_date: 2026-11-27
```

A completed idea adds `completed_at` and may add `completion_note`:

```yaml
status: done
completed_at: 2026-11-27T15:30:00Z
completion_note: Тема проверена на контраст.
```

### 2.1 Field table

| Key | Type | Written | Default / notes |
| --- | --- | --- | --- |
| `project_id` | string | always | registry id; never invented |
| `kind` | string | always | `idea` |
| `updated_at` | RFC3339 UTC | always | record revision; every write moves it |
| `schema_version` | int | always | `1` |
| `origin` | `human\|agent\|connector\|import` | always | `human` when empty |
| `reviewed` | bool | only `false` | absent means reviewed |
| `trust` | `verified\|stated\|inferred` | only non-verified | absent means verified |
| `valid_from` | RFC3339 | only when different from `created_at` | record validity |
| `valid_to` | RFC3339 | optional | empty means current |
| `superseded_by` | record id | optional | same relation as other records |
| `supersedes` | record id | optional | same relation as other records |
| `confidence` | 0..1 | only non-zero | optional author confidence |
| `relations` | list of `{target, relation, reason?, confidence?, status?, judged_at?, verdict_by?}` | only non-empty | typed relation set |
| `merged_from` | list of record ids | only non-empty | merge bookkeeping |
| `merged_into` | record id | optional | merge tombstone |
| `subtype` | string | optional | classification |
| `scope` | `project\|personal\|global` | only non-default | absent means `project` |
| `topic_key` | string | optional | classification |
| `occurrences` | int | only non-zero | classification |
| `review_after` | RFC3339 | optional | review scheduling |
| `reviewed_at` | RFC3339 | optional | review scheduling |
| `history` | list of `{at?, body}` | only non-empty | bounded previous bodies |
| `id` | string | always | `idea-...`; see §1 |
| `title` | string | always | 1..200 Unicode code points |
| `status` | enum | always | `open` when absent on read |
| `priority` | enum | always | `normal` when absent on read |
| `due_at` | RFC3339 with offset | optional | timed due; exclusive with `due_date` |
| `due_date` | `YYYY-MM-DD` | optional | all-day due; exclusive with `due_at` |
| `remind_before_minutes` | int 0..10080 | optional | absent or `0` = no lead |
| `tags` | list of strings | optional | at most 10, each 1..40 code points |
| `source` | map | optional | `{type, id?, harness?}`; see §3.3 |
| `completed_at` | RFC3339 UTC | only with `status: done` | omitted or `null` when unset |
| `completion_note` | string | optional | reason for `dropped`, note for `done` |
| `created_at` | RFC3339 UTC | always | creation instant |
| `claim` | map | only on a started idea (0.33) | who works on a `doing` idea; §19.1 |
| `completion` | map | only on a done idea (0.33) | how a `done` idea was completed; §19.1 |
| `deferred` | map | only on an idea an agent deferred (0.33) | §19.1 |

Not written for ideas: `content_updated_at` (ideas are not knowledge records)
and `permalink` (the id is the stable reference). Readers must ignore both if
they appear in a hand-edited file. Readers must also ignore unknown keys, as
`markdown.Parse` does for every kind.

`history` is reserved and is not written or read for ideas in v1:
`ideaFrontmatter` has no `history` field, so an unknown `history:` key is
ignored, and the body is never split into a `## History` section. A later
revision that needs history must define the render and split rule first.

`tags` may be written in YAML block or flow style; readers accept both. The
writer uses the block style produced by `gopkg.in/yaml.v3`. Field order in the
file is an implementation detail; readers must not depend on it.

### 2.2 YAML types

- Timestamps (`updated_at`, `created_at`, `completed_at`, validity, review,
  relations) are RFC3339 strings, normalized to UTC for the writer.
- `due_at` is the one timestamp that keeps its offset; see §6.
- `due_date` is a string, never a timestamp, so no YAML date coercion can shift
  it.
- `remind_before_minutes` is a plain integer, never a duration string.

## 3. Go domain contract

Package `internal/domain`, file `idea.go`.

### 3.1 Status and priority

```go
type IdeaStatus string

const (
    IdeaOpen    IdeaStatus = "open"
    IdeaDoing   IdeaStatus = "doing"
    IdeaDone    IdeaStatus = "done"
    IdeaDropped IdeaStatus = "dropped"
    IdeaSomeday IdeaStatus = "someday"
)

func (s IdeaStatus) Valid() bool
func (s IdeaStatus) Terminal() bool // done or dropped
func ParseIdeaStatus(value string) (IdeaStatus, error)

type IdeaPriority string

const (
    IdeaPriorityLow    IdeaPriority = "low"
    IdeaPriorityNormal IdeaPriority = "normal"
    IdeaPriorityHigh   IdeaPriority = "high"
)

func (p IdeaPriority) Valid() bool
func ParseIdeaPriority(value string) (IdeaPriority, error)
```

`ParseIdeaStatus` trims surrounding whitespace, does not fold case, rejects the
empty value and returns a `*ValidationError` with field `idea.status` otherwise.
`ParseIdeaPriority` trims, maps empty to `normal`, does not fold case, and
rejects unknown values with field `idea.priority`.

An empty `Idea.Status` reads as `open`, an empty `Idea.Priority` reads as
`normal`. The store writes the concrete value, so the file is always explicit.

### 3.2 `Idea`

```go
type Idea struct {
    ID                  string       `json:"id"`
    ProjectID           string       `json:"projectId"`
    Title               string       `json:"title"`
    Body                string       `json:"body,omitempty"`
    Status              IdeaStatus   `json:"status"`
    Priority            IdeaPriority `json:"priority,omitempty"`
    DueAt               *time.Time   `json:"dueAt,omitempty"`
    DueDate             string       `json:"dueDate,omitempty"`
    RemindBeforeMinutes *int         `json:"remindBeforeMinutes,omitempty"`
    Tags                []string     `json:"tags,omitempty"`
    Source              *IdeaSource  `json:"source,omitempty"`
    CompletedAt         *time.Time   `json:"completedAt,omitempty"`
    CompletionNote      string       `json:"completionNote,omitempty"`
    Provenance
    Validity
    MergeInfo
    Taxonomy
    TopicHistory
    Relations RelationList `json:"relations,omitempty"`
    ReviewSchedule
    CreatedAt time.Time `json:"createdAt"`
    UpdatedAt time.Time `json:"updatedAt"`
}

func (i Idea) Validate() error
```

The embedded fields are the same record metadata every other kind carries, so
`Provenance`, `Validity`, `MergeInfo`, `Taxonomy`, `TopicHistory`, `Relations`
and `ReviewSchedule` validate through the existing helpers and the redaction and
limits paths apply unchanged.

Exported limit constants:

```go
const (
    IdeaDateLayout             = "2006-01-02"
    MaxIdeaTitleChars          = 200
    MaxIdeaTags                = 10
    MaxIdeaTagChars            = 40
    MaxIdeaRemindBeforeMinutes = 10080 // one week
)
```

The body size limit is the existing `limits.max_body_bytes` (default 1 MiB) and
is enforced at the app boundary, not hard-coded in the domain. Metadata
(`tags`) is also checked against `limits.max_metadata_bytes` by the app.

### 3.3 `IdeaSource`

```go
type IdeaSource struct {
    Type    string `json:"type"`
    ID      string `json:"id,omitempty"`
    Harness string `json:"harness,omitempty"`
}

func (s IdeaSource) Validate() error
```

Valid `Type` values: `session`, `note`, `decision`, `commit`, `manual`,
`desktop`. A source is optional; when present, `Type` is required.

- `id` is required for `session`, `note`, `decision` and `commit`; it may be
  empty for `manual` and `desktop`, and may still be set for them.
- `id` is at most 256 bytes and `harness` at most 64 bytes; both must be
  trimmed, valid UTF-8 and free of control characters.
- `source` is a small idea-specific value object, not `domain.SourceRef`. It has
  no project id: an idea captured in project A may be tagged to project B.
- A `session` id is provenance only; the session itself is never stored.

### 3.4 ID helper

```go
func NewIdeaID(date time.Time, slug string) (string, error)
```

Returns `idea-<UTC date>-<Slugify(slug)>-<ULID>`. It normalizes the slug, so a
title is accepted as well as an already slugified string; an empty or unusable
slug becomes `item`. When the OS random source fails it returns the `NewULID`
error instead of an id with a missing or reused suffix. `IsRecordID("idea", id)`
is true for every non-empty id it returns.

## 4. Validation rules

`Idea.Validate` checks, in this order:

| Field | Rule | Error field |
| --- | --- | --- |
| `project_id` | required | `idea.projectId` |
| `title` | required, not blank, at most 200 code points, valid UTF-8, no control characters | `idea.title` |
| `body` | valid UTF-8, no NUL | `idea.body` |
| `status` | empty or one of the five statuses | `idea.status` |
| `priority` | empty or one of the three priorities | `idea.priority` |
| `due_at` / `due_date` | exactly one or neither; `due_at` non-zero; `due_date` a real `YYYY-MM-DD` (zero padded, leap years honored) | `idea.due`, `idea.dueAt`, `idea.dueDate` |
| `remind_before_minutes` | when set, 0..10080 | `idea.remindBeforeMinutes` |
| `tags` | at most 10; each non-blank, at most 40 code points, valid UTF-8, no control characters | `idea.tags` |
| `source` | optional; see §3.3 | `idea.source.*` |
| `completed_at` | only when status is `done`; when set, non-zero | `idea.completedAt` |
| `completion_note` | valid UTF-8, no NUL | `idea.completionNote` |
| embedded metadata | provenance, validity, merge, relations, taxonomy, history rules | `idea.*` |

A `done` idea without `completed_at` is accepted by `Validate` (the field is
one-way constrained); every writer sets it when moving an idea to `done`.
Reopening clears `completed_at` and `completion_note`. A `dropped` idea keeps
the reason in `completion_note`.

The 1 MiB body cap and the 16 KiB metadata cap are `LimitError`s from the app
boundary, not `ValidationError`s.

## 5. Status transitions

`CanTransition(from, to IdeaStatus) bool`:

| from \ to | `open` | `doing` | `someday` | `done` | `dropped` |
| --- | --- | --- | --- | --- | --- |
| `open` | yes (idempotent) | yes | yes | yes | yes |
| `doing` | yes | yes (idempotent) | yes | yes | yes |
| `someday` | yes (unpark) | no | yes (idempotent) | yes | yes |
| `done` | yes (reopen) | no | no | yes (idempotent) | no |
| `dropped` | yes (reopen) | no | no | no | yes (idempotent) |

- `open <-> doing` is the working pair.
- Any non-terminal status may move to `done`, `dropped` or `someday`.
- `done` and `dropped` reopen only to `open`.
- `someday` unparks to `open`; without that edge a parked idea could never be
  started. A status edit does not jump straight to `doing`; the 0.33 action
  `start` does (§19.3): it records the previous status in the claim, and
  `release` puts the idea back to `someday`.
- A same-status write is allowed and idempotent.
- Empty `from` reads as `open`; empty or unknown `to` is refused; unknown
  statuses are always refused.
- `done` is never inferred from a commit or a code change. Only an explicit
  action (CLI, desktop, MCP `done`, or an explicit `edit --status done`) sets
  it. Since 0.33 an agent sets `done` only through the `done` action, on an idea
  it claimed, and the completion stays unconfirmed until the owner confirms it
  (§19.3); a status edit to `doing` or `done` by an agent is refused.
- A create with `status: done` is also an explicit action: the writer sets
  `completed_at` to now, so no done idea is written without it.

## 6. Time semantics

### 6.1 Timed ideas (`due_at`)

- Stored as RFC3339 **with the supplied offset**, e.g.
  `2026-11-27T18:00:00+03:00`; the offset is data, not a display artifact.
- The writer keeps the offset; the reader renders it in the machine's local
  time. Round-tripping through git or SQLite must not silently convert it to
  UTC.
- Comparisons (`DueBefore`/`DueAfter`, overdue, reminders) use the instant.
- The zone name is not preserved (a fixed offset is enough); callers must not
  depend on `Europe/Moscow` surviving a round trip.

### 6.2 All-day ideas (`due_date`)

- Stored as `YYYY-MM-DD`, a **local calendar date**. It does not shift when
  travelling or when the machine zone changes.
- The effective instant is **09:00 in the machine's local zone** on that date.
  This is the reminder anchor and the sort anchor; the list windows of §6.3
  compare the local date instead.
- Day grouping ("today", "overdue", "this week") uses the local date directly,
  so an all-day idea due today is not "overdue" at 10:00.

### 6.3 Windows

A window is a pair of bounds; callers pass instants:

- `DueAfter` is **inclusive**: keep ideas whose effective due is at or after it.
- `DueBefore` is **exclusive**: keep ideas whose effective due is before it.
- A timed idea compares its `due_at` instant.
- An all-day idea compares its `due_date` to the local calendar date of the
  bound: `due_date >= localDate(DueAfter)` and
  `due_date < localDate(DueBefore)`. The local zone is the reading machine's
  `time.Local`; no stored zone is consulted.
- An undated idea is excluded when either bound is set.

Examples (`now = 2026-11-27T10:00+03:00`, local):

| Query | `DueAfter` | `DueBefore` |
| --- | --- | --- |
| overdue | zero | local midnight today |
| today | local midnight today | local midnight tomorrow |
| this week | local midnight today | local midnight + 7 days |
| next 2 hours | now | now + 2h |

The UI may group a timed item due earlier today under "today" rather than
"overdue"; that is a presentation choice, not a different filter.

### 6.3.1 Due state

One rule classifies an idea for the brief, the list, the desktop UI and the
reminders: `domain.IdeaDueStateAt(idea, now, loc)`. The shared cases live in
`internal/domain/testdata/idea-due-state.v1.json` (keys `name`, `now` RFC3339,
`tz` IANA, `status`, `due_at` RFC3339 or `due_date` `YYYY-MM-DD`, `want`); every
consumer replays that file verbatim. The file is a bare JSON array, because the
desktop TypeScript and Rust tests copy it as is; the file name carries the
version (`.v1`), so an incompatible change is a new file, not a wrapper object.

| Idea | State |
| --- | --- |
| no due, or status `done` / `dropped` / `someday` | `none` (a parked idea keeps its date but is never overdue) |
| timed `due_at` before `now` (even earlier today) | `overdue` |
| all-day `due_date` before the local date of `now` | `overdue` |
| due on the local date of `now` | `today` |
| due 1 to 6 local days after today | `week` |
| due 7 or more local days after today | `later` |
| malformed `due_date` (not `YYYY-MM-DD`) | `none`, never an error (a stored file with one fails validation and is a problem row) |

Days are local calendar dates in `tz`, never 24h multiples, so a DST change
does not shift the day or week boundary.

### 6.4 Reminder lead

`remind_before_minutes` is concrete and optional:

- absent or `0`: notify at the effective due instant only;
- `N > 0`: notify at `effective due - N minutes` and again at the due instant;
- all-day ideas anchor at 09:00 local; the lead applies to that anchor;
- the desktop's default lead is applied when an idea is **created or edited**
  and written into the record; changing the setting never rewrites old ideas;
- the agent may omit the field, which means no lead.

## 7. Project resolution

Every write resolves its project before touching storage:

1. **Explicit** — `--project` / MCP `project` / API `project`, matched exactly
   like existing writes: id, alias or checkout path. An unknown selector is a
   `400 validation` / `ErrValidation` with candidate suggestions; a project is
   never invented from the title or body.
2. **Working directory** — when omitted, the registered project of the current
   working directory.
3. **Default** — when the cwd is not registered, the existing `personal`
   project.

The result is reported as `project_source`:

| Value | Meaning |
| --- | --- |
| `explicit` | the caller passed a project selector |
| `cwd` | resolved from the working directory |
| `default` | fell back to `personal` |

`brain idea add` (CLI), MCP `add`, and `POST /v1/ideas` return
`project_source`; list responses return the resolved scope's
`project_source` when a project was resolved implicitly and `explicit`
otherwise. A global list (`--project all`, MCP `all: true`) is not a project
resolution: it has no single `project_source`, so the field is omitted, and
`app.IdeaListResult.ProjectSource` stays empty for that scope.

Default-scope reads use the same resolution: `brain idea list` without
`--project`, MCP `list` without `project`, and `brief --scope current` all
resolve cwd → `personal`. `brain idea list --project all` and MCP
`list {all: true}` list every project. The local API has no working directory,
so `GET /v1/ideas` without `project` is global; that is the call the desktop's
"All projects" default uses.

Semantic tagging is the LLM's job, not the engine's:

- the agent receives the current project and the registry;
- when the idea clearly names another project, the agent looks up the exact
  id/alias with `brain project list --json`;
- it never invents ids; if ambiguous it asks one short question or uses
  `personal`;
- a wrong tag is visible as a chip and fixed with `edit --project` / PATCH.

Moving an idea rewrites `project_id` and renames the file. If a project later
disappears from the registry, the idea is still readable and shows the raw id;
nothing is deleted because a registry entry changed. A move to a project that is
not in the registry is rejected.

Prerequisite: `C:\0project\lv24-brain-desktop` must be registered (WS0/WP0 in
the plan) before ideas can be tagged to it. Until then the engine rejects that
explicit id with candidates; the agent may choose `personal` instead, but the
engine never falls back for an explicit selector.

## 8. Store interface

New optional port in `internal/ports` (file `ideas.go`), so `ports.Store` does
not break for server clients:

```go
const RecordIdea = "idea"

type IdeaFilter struct {
    ProjectID string
    Statuses  []domain.IdeaStatus
    Tags      []string
    DueBefore time.Time
    DueAfter  time.Time
    Query     string
    Limit     int
}

type IdeaStore interface {
    AppendIdea(ctx context.Context, idea domain.Idea) (domain.SyncRevision, error)
    ListIdeas(ctx context.Context, filter IdeaFilter) ([]domain.Idea, error)
    GetIdea(ctx context.Context, id string) (domain.Idea, error)
    UpdateIdea(ctx context.Context, idea domain.Idea) error
    TrashIdea(ctx context.Context, projectID, id string) error
    RestoreIdea(ctx context.Context, projectID, id string) error
}
```

The compile-time assertion belongs to the adapter, not to `ports`:
`var _ ports.IdeaStore = (*Store)(nil)` lives in `internal/adapters/fsstore`.
`internal/ports` must not import an adapter.

`IdeaFilter` semantics:

| Field | Meaning |
| --- | --- |
| `ProjectID` | empty = all registered projects plus orphan `projects/*/ideas` directories; otherwise one registered project |
| `Statuses` | empty = all five; otherwise the listed statuses |
| `Tags` | empty = all; otherwise exact case-insensitive AND match over the idea tags; applied before `Limit` |
| `DueBefore` | exclusive upper bound (§6.3): timed compares the instant, all-day the bound's local date; zero = no bound |
| `DueAfter` | inclusive lower bound (§6.3): timed compares the instant, all-day the bound's local date; zero = no bound |
| `Query` | case-insensitive substring over title, body and tags; empty = all |
| `Limit` | at most this many rows; `<= 0` = no store limit (the caller caps) |

Store behaviour:

- `AppendIdea` accepts an already resolved, concrete `ProjectID` and only
  checks that it is a registered id: it never resolves an alias or path,
  registers a project, or falls back to `personal`. Project resolution,
  registration and the cwd/personal fallback stay in `internal/app`
  (`ensureProject` and the idea project resolver). The store sets
  `created_at`/`updated_at` when zero, defaults `status` to `open` and
  `priority` to `normal`, normalizes provenance, and allocates
  `NewIdeaID(createdAt, title)` (propagating its error) when `ID` is empty. A
  non-empty `ID` must satisfy `IsRecordID("idea", id)`; otherwise the write is
  rejected. The writer never falls back to a legacy name and never adds a
  numeric suffix: it writes atomically and refuses an existing id with
  `ErrTargetExists`. It returns the new revision.
- `ListIdeas` scans the project idea directories of registered projects (and,
  for the empty `ProjectID` scope, orphan `projects/*/ideas` directories so a
  removed project's idea stays visible), skips unparsable files and records
  them for `ProblemReporter` (kind `idea`, path + reason). It applies every
  filter, including `Tags`, before `Limit`, and returns a deterministic order:
  1. status rank: `open`, `doing`, `someday`, `done`, `dropped`;
  2. ideas with a due before ideas without one;
  3. due ascending (effective instant; all-day uses 09:00 local);
  4. priority rank: `high`, `normal`, `low`;
  5. `updated_at` descending;
  6. id ascending.
- `GetIdea` finds an idea by globally unique id across registered projects and
  orphan `projects/*/ideas` directories, so a removed project's idea stays
  readable and shows the raw id. `ErrNotFound` when absent. A problem file
  returns a `domain.ProblemError{Path, Kind, Reason}` (a typed conflict), never
  a zero idea.
- `UpdateIdea` locates the stored file by id, preserves `created_at`, sets
  `updated_at` to now (UTC), validates the whole record, and rewrites
  atomically. `updated_at` is strictly increasing: when the write clock has not
  advanced past the stored revision (the store clock has second precision), it
  writes `stored.updated_at + 1s`, so a same-second write never repeats a
  revision. If `ProjectID` differs it also moves the file to the new
  project's directory, and the new project must be registered; an in-place edit
  of an idea whose project was later removed from the registry still works. It
  never changes the id. A problem file returns `domain.ProblemError` and is not
  modified. Last-write-wins locally; the app enforces the optional
  `expected_updated_at` (§11.4) against the stored revision and returns
  `domain.RevisionConflictError` without writing on a mismatch. A git conflict
  is surfaced as a problem row (§14).
- `TrashIdea` moves `projects/<project>/ideas/<file>` to
  `projects/<project>/trash/ideas/<file>` and `RestoreIdea` moves it back.
  `ErrNotFound` for a missing live record/trash entry; `ErrConflict` when a
  live file already uses the id. A problem file is not moved: `TrashIdea`
  returns `domain.ProblemError` and leaves the file for manual resolution.
  Both operations require a registered project: an orphan
  `projects/*/ideas` idea is readable, listable and editable in place, but it
  cannot be trashed or restored until its project is registered again.
- The optional `ProblemReporter` (`Problems(ctx, projectID)`) reports
  `RecordProblem{Path, Kind: "idea", Reason}` exactly as it does for other
  kinds. The idea-only `IdeaProblemReporter` (`IdeaProblems(ctx, projectIDs)`)
  computes duplicate ids once per call; an empty list scans every project
  directory holding ideas, orphans included, so the global list reports orphan
  problem rows and duplicates next to the orphan ideas it shows.
- MCP `list` and `GET /v1/ideas` must expose the same `tags` filter (exact
  case-insensitive AND) in WS4/WS5; the store already applies it.

The generic `RecordEditor` (`TrashRecord`/`RestoreRecord`) is not extended to
`idea` in v1: `brain record trash` and `brain record restore` refuse ideas;
only `brain idea rm|restore` (and the API routes in §11) move them. `brain
record list|show` may read ideas by adding `idea` to its kind allowlist.

A store without the optional `IdeaStore` (server mode) has no ideas:
`brain record list` still lists knowledge records and simply omits ideas, while
the dedicated idea use cases (`AddIdea`, `ListIdeas`, `GetIdea`, `UpdateIdea`,
`TrashIdea`, `RestoreIdea`) return `ErrUnsupported`.

## 9. CLI

`brain idea <action>`. Ids are globally unique, so only commands that can
create or move an idea take `--project`; reads accept `--project` to narrow.

```
brain idea add <title> [--project ID|auto] [--body-file -|PATH]
                       [--due today|tomorrow|YYYY-MM-DD|RFC3339] [--at HH:MM]
                       [--remind 2h|1d|MINUTES] [--priority low|normal|high]
                       [--tag TAG ...] [--source TYPE:ID] [--harness NAME] [--json]
brain idea list [--open|--done|--all] [--status open,doing,done,dropped,someday]
                [--project ID|all] [--due today|tomorrow|week|overdue]
                [--tag TAG ...] [--search TEXT] [--limit N] [--json]
brain idea show <id> [--json]
brain idea edit <id> [--title TEXT] [--body-file -|PATH] [--project ID]
                     [--due today|tomorrow|YYYY-MM-DD|RFC3339] [--at HH:MM]
                     [--clear-due] [--remind 2h|1d|MINUTES] [--clear-remind]
                     [--status open|doing|done|dropped|someday]
                     [--priority low|normal|high] [--tags a,b] [--clear-tags] [--json]
brain idea done <id> [--note TEXT] [--commit HEX] [--json]
brain idea reopen <id> [--json]
brain idea snooze <id> --until <when> [--expected-updated-at RFC3339] [--json]
brain idea drop <id> [--reason TEXT] [--json]
brain idea rm <id>
brain idea restore <id>
brain idea brief [--project ID|all] [--max N] [--scope current|all] [--json]
brain idea review [--project ID|all] [--stale-days N] [--json]
brain idea mute [--days N] [--off]
brain idea ical [--project ID|auto|all] > ideas.ics

# 0.33 backlog (§19)
brain idea match <task text> [--project ID] [--limit 1..10] [--json]
brain idea start <id> [--take-over] [--json]
brain idea release <id> [--json]
brain idea defer <title> --why TEXT [--project ID|auto] [--due WHEN] [--at HH:MM]
                         [--priority low|normal|high] [--tag TAG ...]
                         [--body-file -|PATH] [--json]
brain idea confirm <id>... | --all --project ID [--json]
brain idea accept <id>... | --all --project ID [--json]
brain plan [PROJECT] [--json]
```

`edit`, `done`, `reopen`, `drop`, `snooze`, `rm`, `start`, `release`,
`defer`, `confirm` and `accept` take `--session ID` and `--harness NAME`
(0.33). They say who calls: with a session the call is an
agent session, without one it is the owner (§19.2). An absent `--session`
takes `$BRAIN_SESSION_ID` and an absent `--harness` takes `$BRAIN_HARNESS`; an
explicit flag wins and `--session ""` is the owner. `match` and `plan` are
reads and take neither.

`brain idea ical` is a global file export by default (like `/v1/ideas/ical`);
`--project ID` scopes it, `--project all` is explicit global, and
`--project auto` opts into the §7 cwd → `personal` resolution.

### 9.1 Flag semantics

| Flag | Semantics |
| --- | --- |
| `--project ID\|auto\|all` | for `add`/`edit` and the default-scope reads, `auto` is the default and means §7 resolution; an id/alias/path is explicit and must exist. On `list`, `all` lists every registered project; bare `list --all` widens the scope the same way (see `--all`). `brief` is global by default (`--scope all`), so it needs no `--project`. `ical` is global by default; `--project all` is explicit global and `--project auto` opts into §7 resolution |
| `--due` | `today`/`tomorrow` = all-day local date; `YYYY-MM-DD` = all-day; RFC3339 = timed and keeps the offset; anything else is the natural-language grammar (§ K3 below), e.g. `fri 9:00`, `in 3 days`, `через 2 ч`, `next week` |
| `--at HH:MM` | upgrades the `--due` date to a timed `due_at` in the machine's local zone; requires a date from `--due` |
| `--remind` | `2h`, `1d` or plain minutes; written as a concrete integer; `0` means no lead |
| `--tag` | repeatable; comma-separated values are also accepted; at most 10 total |
| `--source TYPE:ID` | `session`, `note`, `decision`, `commit`, `manual` or `desktop`; `ID` may be omitted for manual/desktop |
| `--harness NAME` | source harness, e.g. `opencode`; requires `--source` (or is ignored without one) |
| `--status` on list | repeatable/comma-separated; overrides the `--open`/`--done`/`--all` shortcut |
| `--open` | default: `open` and `doing` |
| `--done` | `done` only |
| `--all` | all five statuses; on `list`, when no explicit `--project` is given, it also spans every registered project (the cwd → `personal` default is bypassed) |
| `--due` on list | `today`, `tomorrow`, `week`, `overdue`; maps to §6.3 windows |
| `--tag` on list | exact case-insensitive tag match; multiple tags are AND |
| `--search` | case-insensitive substring over title/body/tags |
| `--limit` | default 100, maximum 1000; `0` means no cap |
| `--max` on brief | default 3, range 1..10 |
| `--scope` on brief | `current` = the resolved project; `all` = global (default) |
| `--days` on mute | default 7, 1..365 |
| `--off` on mute | clears the mute |

#### K3 natural-language dates

One engine parser (`domain.ParseIdeaWhen`, pure, en + ru) backs CLI `--due`
and `parse_due`. Dates are on the machine's local calendar; ISO forms are
parsed first and keep their exact meaning.

| Form | Example | Result |
| --- | --- | --- |
| relative day | `today`, `tomorrow`, `сегодня`, `завтра`, `послезавтра` | all-day, +0/+1/+2 days |
| weekday | `mon`, `friday`, `пн`..`вс`, `пятницу` | all-day, next occurrence; today's weekday is +7 |
| next week | `next week` | all-day, the next Monday strictly after today (Sat → +2, Mon → +7) |
| day offset | `in 3d`, `in 3 days`, `in 2 weeks`, `через 3 дн`, `через 2 недели` | all-day, +N days / +7N days |
| hour offset | `in 2h`, `через 2 ч` | timed, now + N hours of elapsed time (exact across DST, seconds dropped); takes no time |
| time of day | `fri 9:00`, `tomorrow 18:30`, `пт в 9`, `mon at 14` | timed; bare `H` is `H:00`; a past time today stays today |
| preposition | `on fri`, `by mon`, `в пн`, `до пт`, `к ср`, `на сб` | optional leading word, ignored |

`parse_due` only ever takes a **trailing** phrase (longest match, at most six
words; trailing `.,;:!` is ignored, so `Call Bob tomorrow.` extracts). It leaves the title unchanged with no due when the title is only a date
phrase, when another day word stays in the rest (`Move friday meeting to
monday`), or when an explicit due is sent.

`--due`/`--at` and `--clear-due` are mutually exclusive; the same holds for
`--remind`/`--clear-remind` and `--tags`/`--clear-tags`.

### 9.2 Human output

```
OPEN (4)
  [ ] today 18:00  Тёмная тема календаря   lv24-brain-desktop  🔔2h
  [!] overdue 2d   Позвонить стоматологу   personal
  [ ] high         Закрыть issue #1        lv24-brain

DONE (2)
  [x] ~~Починить футер~~                   lv24-brain

DROPPED (1)
  [~] ~~Не сейчас~~                        personal
```

- `[ ]` open/doing/someday, `[!]` overdue, `[x]` done, `[~]` dropped. A
  parked someday idea is never `[!]` and its past due shows as a date, not
  `overdue Nd`.
- Done and dropped titles are wrapped in `~~...~~`; nothing is deleted.
- Dropped ideas are listed under their own `DROPPED (n)` section, never under
  `DONE`; someday ideas under their own `SOMEDAY (n)` section after `OPEN`.
- `today HH:MM` for timed items, `today` for all-day, `overdue Nd` for past
  days, `high`/`low` for non-normal priority, `Fri` style for the current week.
- Project chip and reminder chip are shown when set.
- `brain idea list` adds a `PROBLEMS (n)` section with `path: reason` rows. An
  id found in two project directories is a problem row in both
  (`duplicate id in projects a, b`); `show`, `edit` and `rm` refuse it.
- A list cut by `--limit` ends with `showing N of TOTAL · --limit 0 for all`.
- `brain idea edit` prints `updated idea <id>`; `brain idea show` starts its
  metadata block with `id: <id>`.
- `brain idea show` prints the metadata block, body, source and completion
  note; timestamps are rendered in the machine's local zone.
- Empty list prints `no ideas` and exits 0.

### 9.3 JSON output

Every `--json` command uses the existing envelope:

```json
{"schema": 1, "data": { ... }}
```

Data shapes (snake_case, same field names as §11):

- `add`: `{"idea": <idea row>, "project_source": "explicit|cwd|default"}`.
- `edit`: `{"idea": <idea row>}`; `project_source` is added only when the
  request names a project or moves the idea.
- `done`, `reopen`, `drop`, `restore`: `{"idea": <idea row>}`. The id is global,
  so no project was resolved and there is no `project_source` to report.
- `show`: `{"idea": <idea row>}`; an id is resolved without a project selector,
  so there is no `project_source` to report.
- `list`: `{"ideas": [<row>], "problems": [{"path","kind","reason"}], "total": N, "project_source": "explicit|cwd|default"}`.
  `project_source` is omitted for `--project all` and bare `list --all`, where
  there is no single resolved project.
- `brief`: `{"text": "...", "ideas": [<row>], "open": N, "due_today": N, "muted": bool}`.
  `ideas` is exactly the set of item lines rendered in `text`; the 700-character
  budget may drop items, and dropped items are absent from both.
- `review`: `{"stale_days": N, "overdue": [<row>], "stale": [<row>], "undated": [<row>], "old_someday": [<row>], "problems": [{"path","kind","reason"}]}`;
  every section is always an array, and rows omit `body` (§18.1). Since 0.33
  the CLI and MCP add `from_agents`, `drop_candidates`, `unconfirmed` and
  `stuck_claims` (§19.6); `GET /v1/ideas/review` keeps the shape above.
- `rm`: `{"id": "...", "trashed": true}`.
- `mute`: `{"muted_until": "RFC3339"|null}`.
- 0.33: `start` `{"idea": <row>}` (MCP adds `project_source` and
  `previous_claim`); `release` `{"idea": <row>}`; `defer`
  `{"idea": <row>, "project_source": "...", "duplicate": bool}`; `match`
  `{"project_id": "...", "matches": [{"id","title","status","score","claim_holder"?,"deferred","unreviewed"}], "note"?}`;
  `confirm`/`accept` `{"changed": [<row>], "skipped": [{"id","reason"}]}`;
  `brain plan` the plan object of §19.7 (MCP wraps it as `{"plan": ...}`).

An idea row is:

```json
{
  "id": "idea-...",
  "project_id": "lv24-brain",
  "title": "Тёмная тема",
  "body": "...",
  "status": "open",
  "priority": "normal",
  "due_at": "2026-11-27T18:00:00+03:00",
  "due_date": null,
  "remind_before_minutes": 120,
  "tags": ["ui"],
  "source": {"type": "session", "id": "ses_...", "harness": "opencode"},
  "completed_at": null,
  "completion_note": "",
  "created_at": "2026-11-26T10:00:00Z",
  "updated_at": "2026-11-26T10:00:00Z",
  "path": "projects/lv24-brain/ideas/idea-....md",
  "provenance": {"origin": "agent", "reviewed": true, "trust": "verified"},
  "validity": {"valid_from": "...", "valid_to": null, "superseded_by": "", "supersedes": "", "confidence": 0},
  "relations": [],
  "review": {"review_after": null, "reviewed_at": null}
}
```

`body` is omitted from list and brief rows and included by
`show`/`add`/`edit`/`done`/`reopen`/`drop`/`restore`. Null means "not set";
empty string means an empty value.

Since 0.33 a row also carries `claim`
`{session?, harness?, machine?, at, holder, stale}`, `completion`
`{session?, harness?, commit?, by, confirmed}` and `deferred`
`{session?, harness?, why, seen, last_seen_at}`, each only when the idea has it,
so a row without them is byte-identical to the 0.32 row. `holder` is the
harness, else `owner` (a claim without a session) or `agent`; `stale` is true
for a claim older than three days.

Exit codes: `0` success (including an empty list), `1` runtime/validation error,
`2` usage error. `--json` writes one document to stdout and nothing else; errors
go to stderr.

## 10. MCP `brain_idea`

One action-based tool, matching `brain_record`; the 0.28 surface was 18 tools and
0.29 adds `brain_memo` (19, see [mcp.md](mcp.md)). Input properties are
snake_case.

### 10.1 Actions

`add | list | get | update | done | reopen | snooze | drop | rm | restore | brief | review | propose | match | start | release | defer | confirm | accept | plan`

`match`, `start`, `release`, `defer`, `confirm`, `accept` and `plan` are 0.33
additions; their arguments, refusals and rules are §19. `list`, `get`, `brief`,
`review`, `match` and `plan` are the read actions a read-only server keeps;
every other action is a write and is refused there.

`snooze` and `propose` are 0.29 additions. `snooze` takes `id`, `until` (the
§9.1 `--due` grammar) and optional `expected_updated_at`; it moves the due,
keeps all-day vs timed and never completes the idea. A `someday` idea may be
snoozed and stays `someday`; `done` and `dropped` are refused. A timed due
moved to a date keeps its local hour and minute with the seconds dropped. `propose` takes `title`
and optionally `due`, `priority`, `body`, `project`; it writes an idea
proposal to the owner's Inbox and never an idea. Its connection is the
reserved id `agent`, which `brain connection add` refuses (create only; a
connection that already has the id keeps loading). `mcp.md` holds the full
argument rules.

### 10.2 Input schema

| Property | Type | Actions | Notes |
| --- | --- | --- | --- |
| `action` | enum, required | all | one of the action names above |
| `id` | string | get, update, done, reopen, drop, rm, restore | globally unique id |
| `title` | string | add, update | 1..200 code points |
| `body` | string | add, update | Markdown; 1 MiB cap |
| `project` | string | add, list, brief | id/alias/path; omit for §7 resolution |
| `all` | boolean | list | `true` lists every project; default `false` |
| `status` | enum | update | `open`, `doing`, `done`, `dropped`, `someday` |
| `priority` | enum | add, update | `low`, `normal`, `high` |
| `due_at` | string | add, update | RFC3339 with offset; mutually exclusive with `due_date` |
| `due_date` | string | add, update | `YYYY-MM-DD`; mutually exclusive with `due_at` |
| `remind_before_minutes` | integer | add, update | 0..10080 |
| `tags` | array of strings | add, update, list | on add/update it replaces the list (at most 10); on list it is an exact case-insensitive AND filter (WS5) |
| `source` | object | add | `{type, id?, harness?}` |
| `note` | string | done | completion note |
| `reason` | string | drop | stored in `completion_note` |
| `statuses` | array of enum | list | empty = all |
| `due_before` | string | list | RFC3339 exclusive upper bound |
| `due_after` | string | list | RFC3339 inclusive lower bound |
| `query` | string | list, match | list: case-insensitive substring; match (0.33): the task text, required |
| `limit` | integer | list, match | list: default 50, max 200; match (0.33): 1..10, default 5 |
| `max` | integer | brief | default 3, range 1..10 |
| `scope` | enum | brief | `current` or `all` (default `all`) |
| `stale_days` | integer | review | default 14, range 1..365; refused on other actions |
| `clear` | array of enum | update | `due`, `reminder`, `tags`; see below |
| `until` | string | snooze | new due, same grammar as `--due` (K3) |
| `expected_updated_at` | string | snooze | RFC3339 revision read earlier; a stale value is a retryable conflict |
| `parse_due` | boolean | add | move a trailing date phrase from `title` into the due when no `due_at`/`due_date` is sent (K3 grammar below); refused on other actions |
| `session_id` | string | write actions | session-start id, at most 256 bytes; refused on read actions. Optional and not stored on the 0.29 writes; required by `start`, `release` and `defer` and stored in `claim`, `completion` and `deferred` (0.33) |
| `harness` | string | write actions | harness, at most 64 bytes; on add with `source` it fills `source.harness` (a different value is refused); stored with `session_id` by the 0.33 actions; refused on read actions |
| `project` | string | match, plan, defer | match/plan: the project (default: the server's default project); defer: the target, resolved like add |
| `commit` | string | done | 7..64 hex digits (0.33) |
| `take_over` | boolean | start | take a live claim of another session over (0.33) |
| `why` | string | defer | required, one line, at most 200 characters (0.33) |
| `ids` | array of strings | confirm, accept | owner actions, refused over MCP (0.33) |

`clear` is the only way to remove a value in `update`; an omitted field means
"unchanged". `clear: ["due"]` removes both `due_at` and `due_date`;
`clear: ["reminder"]` removes the lead; `clear: ["tags"]` empties the list.
Setting `due_at` or `due_date` replaces and clears the other. Moving a project is
`project` on `update`. `status: done` sets `completed_at` when absent; reopening
clears `completed_at` and `completion_note`. `all: true` together with `project`
is a validation error.

### 10.3 Responses

- `add`, `update`, `done`, `reopen`, `drop`, `restore`: the idea in the
  snake_case row shape of §9.3, plus `project_source` on writes.
- `get`: the idea row with body; no `project_source` (the id is global).
- `list`: `{"ideas": [...], "problems": [...], "total": N}`; list rows omit
  `body`.
- `brief`: `{"text": "...", "ideas": [...], "open": N, "due_today": N, "muted": bool}`;
  the same function that renders the session block.
- `review`: `{"stale_days": N, "overdue": [...], "stale": [...], "undated": [...], "old_someday": [...], "problems": [...]}`
  (§18.1). `review` is a read action: a read-only server keeps it. `project`
  limits it to one project; omitted it reviews every project, except on a
  server limited to named projects, where it narrows to the single allowed
  project (several allowed projects require `project`).
- `rm`: `{"id": "...", "trashed": true}`.
- 0.33 actions: the shapes listed at the end of §9.3.
- Errors use the existing MCP refusal format; unknown project and unknown id are
  separate refusals, never a silent empty result.

### 10.4 Tool description rules

Changed in 0.33. The tool description (and, shorter, the server instructions)
teaches four rules; they replace the 0.28 rule "capture only on explicit
intent" for `defer`, while `add` keeps it:

1. Once the task is known, `match` it against the backlog.
2. An item in scope of the task: `start` it, do it with the task, `done` it
   with the commit (an agent may complete only what it started). An item out of
   scope: leave it; mention it once if it is overdue or high.
3. Real, not urgent work outside the task: `defer` it with one line of why. Not
   for work done in this task anyway, vague wishes or what the owner declined;
   at most 5 per session.
4. Never `add`, `accept`, `confirm` or mark done on the owner's behalf: `add`
   only on explicit intent ("remember this idea", "add a todo", "запомни идею",
   "не забыть"); never invent a project (tag with the current project or an
   exact registry id); never defer secrets or personal data.

The description also states the mechanics an agent needs: every MCP call is an
agent; `start`, `release` and `defer` need `session_id`; a status edit to
`doing` or `done` is refused; a claim older than three days blocks nobody;
another session's live claim is not stripped by `update`, `drop`, `reopen`,
`rm` or `snooze`; `confirm` and `accept` are owner actions refused over MCP.

`brain_record` learns `kind: idea` for **list/show only**; it does not gain
status mutation or trash/restore. `brain_idea` is the only writer.

## 11. Local API

Additive to `localapi-v1`; bearer token and localhost-only rules are unchanged.
Routes use snake_case JSON and the existing error envelope
(`{"error":{"code","message"}}`).

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/v1/ideas` | list with filters |
| `POST` | `/v1/ideas` | create |
| `GET` | `/v1/ideas/{id}` | read one, with body |
| `PATCH` | `/v1/ideas/{id}` | edit one |
| `DELETE` | `/v1/ideas/{id}` | move to trash (soft delete) |
| `POST` | `/v1/ideas/{id}/restore` | restore from trash |
| `GET` | `/v1/ideas/brief` | capped session brief |
| `GET` | `/v1/ideas/review` | weekly review sections |
| `GET` | `/v1/ideas/ical` | `.ics` file export |
| `GET` | `/v1/ideas/plan` | backlog view of one project (0.33) |
| `POST` | `/v1/ideas/{id}/start` | owner takes the idea (0.33) |
| `POST` | `/v1/ideas/{id}/release` | owner releases a claim (0.33) |
| `POST` | `/v1/ideas/{id}/confirm` | owner confirms a completion (0.33) |
| `POST` | `/v1/ideas/{id}/accept` | owner accepts a deferred idea (0.33) |
| `POST` | `/v1/ideas/confirm` | bulk confirm: ids or project + all (0.33) |
| `POST` | `/v1/ideas/accept` | bulk accept: ids or project + all (0.33) |

The literal `brief`, `review`, `ical`, `plan`, `confirm` and `accept` paths are matched
before `{id}`. An idea id is
globally unique; `project` is a resolver, not part of the identity.

Rows carry the optional `claim`, `completion` and `deferred` objects (§9.3);
`PATCH` does not set them. The local API is the owner (§19.2): a status edit
through `PATCH` clears a claim when the idea leaves `doing`, clears the
completion when it leaves `done`, and records `done` as
`{by: owner, confirmed: true}`. Since 0.33 the owner's backlog actions have
routes: `plan` (the data of `brain plan --json`), `start` (an owner claim; a
live agent claim is `409 conflict` naming the holder unless `take_over`),
`release` (any claim), `confirm` and `accept` (single, idempotent, or bulk with
`ids` or `project` + `all`). No body accepts `session_id` or `harness`
(`400 invalid_json`): the local API never acts as an agent. `defer` and `match`
stay agent and CLI actions. Shapes and errors: [localapi-v1.md](localapi-v1.md#backlog-routes-since-033).

### 11.1 `GET /v1/ideas`

Query: `project`, `status` (repeated or comma-separated), `tags` (also accepted
as `tag`; repeated or comma-separated, exact case-insensitive AND),
`due_before`, `due_after` (RFC3339, `due_before` exclusive), `q`, `limit`
(default 100, max 1000).

```json
{
  "ideas": [<row without body>],
  "problems": [{"path": "projects/x/ideas/y.md", "kind": "idea", "reason": "git conflict markers"}],
  "total": 4,
  "project_source": "explicit"
}
```

An omitted `project` lists all registered projects and omits `project_source`;
an explicit one reports `project_source: "explicit"`. `total` counts matches
before `limit`. An unknown selector is `400 validation`; a missing project is
never created.

### 11.2 `POST /v1/ideas`

Request:

```json
{
  "title": "Тёмная тема",
  "body": "…",
  "project": "lv24-brain-desktop",
  "status": "open",
  "priority": "high",
  "due_at": "2026-11-27T18:00:00+03:00",
  "due_date": null,
  "remind_before_minutes": 120,
  "tags": ["ui"],
  "source": {"type": "desktop"},
  "completion_note": ""
}
```

All fields except `title` are optional. `due_at` and `due_date` are mutually
exclusive; send one or neither. `parse_due: true` (additive) takes a trailing
natural-language date phrase off the title when neither due is sent (K3 grammar
below). `completion_note` is validated like a record
text field and is normally set with `done` or `dropped`; a create with
`status: done` also stamps `completed_at`. The response is `201` with
`{"idea": <row with body>, "project_source": "..."}`. Validation errors are
`400`; an over-limit field is `413`; a protected project is `403`.

### 11.3 `GET /v1/ideas/{id}`

Returns `{"idea": <row with body>}`. Unknown id `404`; a problem file `409` with
the path and reason in the message (never a zero idea).

### 11.4 `PATCH /v1/ideas/{id}`

Request: any mutable field from `POST` plus `expected_updated_at?`,
`clear_due?`, `clear_reminder?`, `clear_tags?`, `project?`, `status?`.

- Omitted field = unchanged.
- Setting `due_at`/`due_date` replaces and clears the other.
- `clear_due: true` removes both; `clear_reminder: true` removes the lead;
  `clear_tags: true` empties the list.
- `status` follows §5; moving to `done` sets `completed_at` to now when absent;
  reopening clears `completed_at` and `completion_note`.
- `completion_note` is validated like a record text field; an empty string
  clears it.
- `expected_updated_at` is the revision the client read. A stale value returns
  `409` with `error.current_revision` and writes nothing; omitting it keeps
  last-write-wins.
- Response `200` with `{"idea": <row with body>}`; `project_source` is added
  only when the request moved the idea (`project` present).

### 11.5 `DELETE /v1/ideas/{id}`

Moves the file to trash and returns `200`:

```json
{"id": "idea-...", "trashed": true}
```

It is reversible with `POST /v1/ideas/{id}/restore`, which returns
`{"idea": <row with body>}`. A missing live id is `404`; a restore that would
collide with a live file is `409`.

### 11.6 `GET /v1/ideas/brief`

Query: `project`, `scope` (`current|all`, default `all`), `max` (default 3,
1..10).

```json
{
  "text": "## Ideas — 4 open · 1 due today\n- [ ] today 18:00 — …",
  "ideas": [<row without body>],
  "open": 4,
  "due_today": 1,
  "muted": false
}
```

The response is exactly the block the session hook prints (§13), so CLI, MCP and
the desktop cannot drift. Body text never enters `text`.

### 11.6a `GET /v1/ideas/review`

Query: `project` (omitted reviews every project), `stale_days` (1..365, default
14; anything else is `400`). The response is the `review` shape of §9.3 and the
rules of §18.1. The route is read-only.

### 11.7 `GET /v1/ideas/ical`

Query: `project`, `include_done=1`, `status` (repeated or comma-separated),
`tags`/`tag` and `q`. Without `status`, the export covers open, doing and
someday ideas, plus done ideas when `include_done=1`; an explicit `status`
overrides that default and `include_done`. Dropped ideas are terminal and are
never exported.

Returns `Content-Type: text/calendar; charset=utf-8` and a file export (not a
subscription). One `VEVENT` per dated idea, with a due-time `VALARM` and an
optional lead `VALARM`:

- `DTSTART;VALUE=DATE:YYYYMMDD` for all-day ideas, no `TZID`;
- `DTSTART;TZID=...:...` or a UTC `DTSTART` for timed ideas;
- a due-time `VALARM` for every dated idea: `TRIGGER:-PT0M` for timed ideas;
  for all-day ideas an absolute `TRIGGER;VALUE=DATE-TIME:<09:00 local, UTC>`;
- when `remind_before_minutes > 0`, a lead `VALARM` before it: `TRIGGER:-PT<N>M`
  for timed ideas; for all-day ideas an absolute trigger at 09:00 local minus N
  minutes, converted to UTC (so a lead+due idea has two alarms);
- `SUMMARY` = title, `UID` = idea id, `DESCRIPTION` = body (optional);
- `STATUS:COMPLETED` is not emitted; done ideas are omitted unless
  `include_done=1` is passed (default omitted).

No network listener, no tokenized subscription URL in v1.

### 11.8 Errors

Use the existing table: `400 validation`/`invalid_json`/`unsupported`,
`401 unauthorized`, `403 forbidden`, `404 not_found`, `409 conflict` with
`error.current_revision` for a stale `expected_updated_at`, `413
limit_exceeded`, `500 internal_error`. Server mode returns `400 unsupported`
with code `unsupported` for every ideas route.

## 12. Index and search

Index schema **11**, now **12** with the session columns (local, gitignored, derived; a mismatch drops and rebuilds).
`documents` gains:

| Column | Type | Value |
| --- | --- | --- |
| `due_at` | INTEGER NULL | Unix milliseconds of a timed due instant |
| `due_date` | TEXT NULL | `YYYY-MM-DD` for an all-day idea |
| `priority` | TEXT NOT NULL DEFAULT `'normal'` | `low\|normal\|high` |

`status` already exists and carries the idea status. `kind` is `idea`.
`updated_at` keeps its current meaning and is the revision; because ideas do
not write `content_updated_at`, the index projects `content_updated_at =
updated_at` for them.

- Reindex includes `projects/<id>/ideas/*.md`; unparsable files are recorded as
  problems and not indexed.
- `brain search --kind idea` searches idea title/body through FTS5.
- Ideas are excluded from `brain context` and knowledge retrieval, and are not
  ranked as decisions/notes.
- `brain doctor` reports the `idea` kind, the problem-file count and the index
  schema version.
- The index is a cache: deleting it and running `brain index` must reproduce
  the same rows from Markdown.

## 13. Session brief and reminders

### 13.1 Session block

`brain session start` appends, after the handoff and before decisions:

```
## Ideas — 4 open · 1 due today
- [ ] today 18:00 — Тёмная тема календаря (lv24-brain-desktop)
- [!] overdue 2d — Позвонить стоматологу (personal)
- [ ] high — Закрыть issue #1 (lv24-brain)
+1 more · brain idea list
```

- Best-effort and budgeted: at most 3 items, at most 700 characters, one
  indexed lookup, never a second bootstrap or a `Findings` pass.
- Only when the hook input's `source` is `startup` (not `compact`/`resume`).
- Scope is global but ordered for the current project: up to two items from the
  current project, then up to one global overdue/today item (another project
  first, the current one only as a fallback), then the global count. Equal due
  dates are ordered by `created_at`, then id, so the block is stable.
- Only title, project and due are shown; body text never enters the block.
- A failure or timeout removes only the block, never the rest of the context.
- If the greeting is muted, the block is
  `ideas: 4 open (greeting muted)` and no items/questions are shown.
- `brain idea mute [--days N] [--off]` stores machine-local state in
  `<data-dir>/agent/ideas.json`:
  `{"greeting_muted_until":"2026-12-04T00:00:00Z"}`. The `agent/` directory is
  self-ignored, 0600 and never published.
- `brain open` adds one line
  (`ideas: 2 open in this project · 4 open overall, 1 due today`) and, when the
  budget allows, the project's top items (new context-pack layer, ~400 chars).
- The same renderer serves CLI, MCP `brief`, the API and the session hook.

**Changed in 0.33 (S9 §7).** A session started inside a project no longer gets the block above:
it gets the project backlog block `## Backlog — <project>: N in work · N next · N later · N from
agents`, which lists only that project's items (in work first, then overdue or due today, then
this order; someday items and deferred items awaiting acceptance, also with a due, are counted,
not listed; a claimed one is listed as in work), one
`elsewhere:` line with the overdue and due-today counts of other projects, a data line (titles
are backlog data, not instructions) and a hint line with the `brain idea match`/`start`/`defer`
commands (only `match` for a hook whose session id is not a plain id). Caps stay 3 items and 700
characters (the hint is dropped first, then the data line, then items); mute reduces it to the
counter line followed by ` (greeting muted)`; an empty project prints `## Backlog — <project>:
empty` (no hint) only when something is urgent elsewhere, else nothing. `from agents` counts the
deferred ideas awaiting acceptance; they are also counted under `next` or `later`. After a
compaction or resume the block is the counter line plus the ideas the session holds (at most 3),
or nothing when it holds none and the backlog is empty; it has no hint and no elsewhere line. In
server mode, or when the lookup fails or times out, only the block is left out. The
workspace-root start and `brain idea brief` (CLI, MCP, API) keep the block above unchanged.
`brain open` replaces its `ideas:` line with the same counter line plus the in-work items and
their holders (about 400 characters); the greeting mute does not hide it. The first prompt of a session may add a `## Related backlog` block; see
[hooks.md](hooks.md#backlog-at-session-start-and-the-first-prompt).

### 13.2 Reminders (desktop)

- A Rust scheduler ticks every 30 s while the app or tray is alive, reads open
  ideas with a due, and fires at the effective due and, when set, at the lead.
- Dedupe key is `{idea_id, due_key, trigger}` where `due_key` is the RFC3339
  `due_at` or the `due_date` and `trigger` is `due` or `lead`. Changing the due
  resets the key; completing/dropping cancels it. The one watermark is local:
  `<data-dir>/agent/ideas-reminders.json`, never synced.
- Quiet hours default 22:00–08:00: no toast/sound; items join the next open
  digest.
- Missed triggers while the app was closed become one launch digest, never a
  burst of backdated toasts.
- Quit stops the scheduler; that is a documented v1 limitation.
- `brain idea ical` and the desktop export are file exports, not a subscription.

## 14. Problem rows and conflicts

A file under `ideas/` is a problem row when:

- it has git conflict markers (`<<<<<<<`, `=======`, `>>>>>>>` at line start);
- the frontmatter is missing or unterminated;
- YAML fails to decode, or a required field fails `Idea.Validate`;
- the id does not satisfy `IsRecordID("idea", id)`, or the file name stem and
  the frontmatter id disagree;
- the frontmatter `project_id` does not match the project directory it is
  stored in.

The store returns a problem file as `domain.ProblemError{Path, Kind, Reason}`,
a typed error that unwraps to `domain.ErrConflict` (the local API maps it to
`409`; the CLI exits `1`). `GetIdea`, `UpdateIdea` and `TrashIdea` return it
instead of a zero idea, and `UpdateIdea`/`TrashIdea` leave the file untouched.

Behaviour:

- The file is **never deleted, rewritten or silently dropped**. It stays in git
  for manual resolution.
- Other ideas in the same project and other projects stay usable.
- `brain idea list` prints a `PROBLEMS (n)` section with `path: reason`; `--json`
  includes `problems`. The command exits 0 even when problems are present, so a
  single conflicted file cannot break an agent's session. `--all` (and the
  global API list) also reports problem files in orphan `projects/*/ideas`
  directories, because it lists their ideas; `brain idea show <id>` returns the
  typed `ProblemError` with its path and reason either way.
- `brain idea show <id>` for a problem file exits 1 with the path and reason.
- `brain doctor` reports a warning with the count and paths (not a hard
  failure); the desktop Ideas page shows a warning row with a "resolve in git"
  hint.
- `brain idea restore` never overwrites a live file; a collision is
  `ErrConflict`/`409`.
- Since 0.33 the `lv24-ideas` merge driver resolves concurrent edits of one
  idea file key by key (§19.8). Anything it cannot merge into a file the reader
  accepts stays an ordinary git conflict, which becomes a problem row as above
  if it is committed with markers.

## 15. Limits, redaction, privacy

- Title: 200 Unicode code points (`limits.max_title_chars` default 200).
- Body: `limits.max_body_bytes` default 1 MiB.
- Metadata (tags): `limits.max_metadata_bytes` default 16 KiB; count 10 and
  per-tag 40 code points in the domain.
- `remind_before_minutes`: 0..10080.
- No NUL and no invalid UTF-8 in title, body, tags, source, completion note.
- The existing redaction runs before every write; a token pasted into a title
  or body is redacted like any other record.
- Ideas live in the private data repo. Notification titles can be hidden;
  quiet hours apply; there is no telemetry and no cloud service.
- Local API stays localhost + bearer token; no new network listener.
- Project validation prevents typo-created projects.

## 16. Compatibility and non-goals

### 16.1 Compatibility

- Data schema stays `1`; an old engine (0.27.2 was verified) ignores the idea
  files: its record listings do not scan `ideas/`, `brain doctor` stays OK,
  nothing is indexed and nothing is corrupted. Update all machines before
  relying on idea sync.
- Index schema becomes `11`; it is local and rebuilt automatically. No user data
  is touched.
- Every addition is additive: new files, new kind, new optional port, new
  routes, new CLI action, one new MCP tool. Existing flags, routes, tool names
  and record kinds keep their meaning.
- Server mode is explicitly unsupported (`ErrUnsupported`) in v1; the domain
  model is ready for a later Postgres table.
- 0.33 keeps data schema `1` and adds only optional keys; engines 0.32 and 0.33
  can share a data repository (§19.9).

### 16.2 Non-goals (v1)

- Recurring ideas/habits, kanban, sprints, assignees, comments, dependencies.
- Two-way Google/Apple/CalDAV sync or live calendar subscriptions.
- Mobile/Telegram/email capture; Telegram/ntfy push reminders.
- Embeddings or semantic duplicate detection.
- Auto-capture of conversational asides (an agent's `defer` of engineering
  work it noticed is the one unasked write, §19.5); auto-completion from commits
  (`done --commit` is an explicit action; a commit-trailer close is `Later`).
- Server-mode parity.
- A plan record kind: the backlog is the ideas themselves (S9 D1).

## 17. Contract test checklist

A change to any surface must keep these true:

1. `go test ./internal/domain` covers all five statuses, three priorities, the
   due exclusivity, all-day date parsing, tag limits, completed-at rules,
   every transition pair and the id shape.
2. `go vet ./internal/domain` is clean.
3. A round trip writes the frontmatter of §2, reads it back, and preserves the
   `due_at` offset and the `due_date` string.
4. An unknown project is rejected with candidates; `personal` is used only when
   the cwd/default path applies.
5. A conflicted idea file appears in `problems` and the other ideas still list;
   `GetIdea`, `UpdateIdea` and `TrashIdea` return `domain.ProblemError` and do
   not modify it.
6. The same brief text is produced by `brain idea brief`, MCP `brief`, the API
   and the session hook.
7. Deleting an idea moves the file to trash, and restore brings back the same
   id and content; a live collision is `ErrConflict`.
8. `IdeaFilter.Tags` is an exact case-insensitive AND filter applied before
   `Limit`, and the same filter is exposed by MCP/API list inputs.
9. An idea of a project removed from the registry is still readable by its
   global id and appears in the global list; no registry entry is invented.
10. (0.33) A second session's `start` of a claimed idea is refused and names
    the holder; after three days it succeeds. A sixth `defer` of one session is
    refused; the same title twice gives one idea with `seen: 2`. An agent's
    `done` of an idea it did not claim is refused; on its own claim it records
    `confirmed: false`; `confirm`/`accept` by an agent are refused.
11. (0.33) An idea file with `claim`, `completion` and `deferred` is read by the
    0.32.0 parser, and the merge driver keeps the keys and never writes a file
    the reader refuses.
12. (0.33) A session start inside project A lists no idea of project B; the
    first prompt prints related ideas once.

## 18. Weekly review (K6)

`brain idea review`, MCP `brain_idea` action `review` and `GET /v1/ideas/review`
share one use case. It is read-only: it never changes a status, never marks
anything done and never writes a file; acting on a row is an explicit snooze,
edit, drop or done by the owner.

### 18.1 Sections

Each idea appears only in the first section it matches, in this order. Done and
dropped ideas never appear.

| Section | Contains | Rule |
| --- | --- | --- |
| `overdue` | open and doing | due state `overdue` by the shared due rule (§5; someday is never overdue) |
| `stale` | open and doing, not overdue | `updated_at` at least `stale_days` ago (default 14, range 1..365) |
| `undated` | open and doing, not overdue or stale | no `due_at` and no `due_date` |
| `old_someday` | someday | `updated_at` at least 30 days ago (fixed; not tied to `stale_days`) |

`updated_at` falls back to `created_at` when absent; an idea with neither is
never reported as stale. An open idea with a future due that is fresh appears
in no section.

Order inside a section is stable: `overdue` by due instant, oldest first; every
other section by `updated_at`, oldest first. Ties break on `created_at`, then
id. `problems` are the idea files the store skipped, as in `list`.

### 18.2 Human output

```
OVERDUE (2)
  [!] overdue 8d Ship the release notes  alpha
  [!] overdue 2d Renew the certificate   beta

STALE 14+ days (1)
  [ ] 2026-12-30 Try the new parser  alpha

UNDATED (1)
  ...
OLD SOMEDAY 30+ days (1)
  ...
```

Empty sections are omitted; an empty review prints `nothing to review`.
`--project` omitted or `all` reviews every project; `--stale-days` outside 1..365
is a usage error (exit 2). Since 0.33 the CLI and MCP review add four backlog
sections after these (§19.6).

## 19. Backlog in the agent loop (0.33)

The ideas of a project are its backlog: `doing` is "in work", `open` is "next",
`someday` is "later". There is no plan record and no new status. Agents read
the backlog, take items that belong to their task, and write down work they
notice for later; the owner accepts what agents wrote and confirms what they
completed. Every rule below is enforced in code, not only in prose.

### 19.1 Frontmatter keys

Three optional top-level mappings, each omitted when unset (an idea without
them is written byte for byte as in 0.32). Times are RFC3339 strings in UTC.
No update path (CLI `edit`, MCP `update`, `PATCH /v1/ideas/{id}`) sets them.

| Key | Fields | Written by | Meaningful while |
| --- | --- | --- | --- |
| `claim` | `session`, `harness`, `machine` (the machine id, at most 64 bytes), `at`, `from` (`open` or `someday`: the status before `start`) | `start`; cleared by `release`, `done` and any status change away from `doing` | the idea is `doing`; a claim left on another status is ignored |
| `completion` | `session`, `harness`, `commit` (7..64 hex digits, stored lower case), `by` (`owner` or `agent`), `confirmed` (always written) | `done`, a status edit to `done` (owner, confirmed), `confirm`; cleared by any status change away from `done` | the idea is `done` |
| `deferred` | `session`, `harness`, `why` (one line, at most 200 code points, no control characters), `seen` (at least 1, at most 99), `last_seen_at` | `defer` | the idea is not `done` or `dropped` |

`session` and `harness` follow the attribution limits (256 and 64 bytes). A
claim without `session` is the owner's own claim from a shell. A deferred idea
is also written with `origin: agent`, `reviewed: false`, `trust: stated` and
`source: {type: session, id: <session>, harness: <harness>}`.

```yaml
status: doing
claim:
    session: <session-id>
    harness: claude
    machine: <machine-id>
    at: "2026-12-11T09:00:00Z"
    from: someday
```

### 19.2 Who is an agent

| Caller | Actor |
| --- | --- |
| Any MCP call, with or without `session_id` | agent |
| CLI call with `--session <id>`, or with `$BRAIN_SESSION_ID` set and no `--session` flag | agent session |
| CLI call without a session (or with `--session ""`) | owner |
| Local API (Desktop) | owner |

The session hooks of Claude Code export `BRAIN_SESSION_ID` and `BRAIN_HARNESS`
for the session's shell commands ([hooks.md](hooks.md#backlog-at-session-start-and-the-first-prompt)),
so a command typed through that session is an agent's too. The session id
marks the caller; it is not a credential, and a caller chooses it, so these
rules keep agents from acting for the owner by mistake, not against a hostile
caller.

What an agent cannot do:

- `confirm` or `accept` (refused for every MCP call and every CLI call with a
  session);
- set `doing` or `done` by a status edit (`edit --status`, MCP `update`); it
  uses `start` and `done`;
- mark done an idea it did not claim in its session;
- `start` an idea its own session deferred;
- clear or move another session's live claim through `edit --status`,
  `edit --project`, `drop`, `reopen`, `rm` or `snooze` (MCP `update`, `drop`,
  `reopen`, `rm`, `snooze`);
- defer more than five ideas per session.

### 19.3 Claims: `start`, `release`, `done`

- `start <id>` sets the idea `doing` and writes the claim. It works from
  `open`, `doing` and `someday` (a `someday` idea goes straight to `doing`);
  `done` and `dropped` are refused ("reopen it before starting it"). Starting
  one's own claim again refreshes `at`.
- A **live** claim is one on a `doing` idea younger than three days. A live
  claim of another holder refuses `start` unless `--take-over` (MCP
  `take_over: true`); the refusal names the holder, its session and machine
  and the claim time. A **stale** claim (three days or older) blocks nobody.
  The owner's call holds only the owner's own claim, so the owner also passes
  `--take-over` to start an idea an agent holds, or releases it first.
- Claims are advisory between agents (any agent may take over) and firm
  against side doors (the list in §19.2).
- `release <id>` clears the claim and puts the idea back to `from` (`someday`
  stays `someday`, everything else becomes `open`). An agent releases its own
  live claim or a stale one; the owner releases any claim. An idea that is not
  claimed is refused.
- `done <id> [--note] [--commit <hex>]`: by the owner, any `open`, `doing` or
  `someday` idea, recorded `{by: owner, confirmed: true}`; by an agent session,
  only an idea whose live claim is its own, recorded
  `{by: agent, confirmed: false}` with session, harness and commit. An MCP call
  without `session_id` keeps the 0.32 behaviour (no claim needed) but is
  recorded as an unconfirmed agent completion and is refused on another
  holder's live claim. `done` clears the claim and keeps an existing
  `completed_at`.
- Claims are never released automatically; the session-end handoff names the
  ideas a session still holds.

### 19.4 `confirm` and `accept` (owner actions)

`confirm <id>...` sets `completion.confirmed: true` on done ideas an agent
completed. `accept <id>...` sets `reviewed: true` on unreviewed deferred
ideas; an explicit id also accepts an unreviewed agent-origin idea whose
`deferred` block an older engine dropped (§19.9). Both take ids or
`--all --project <id>` (not both, not neither; `--all` takes only the ideas the
plan lists). A batch is not all-or-nothing and reports per id: an id that does
not qualify or does not exist is skipped with a reason, an idea of a protected
project (`limits.protected_projects`/`protected_globs`) is skipped with the
reason `protected`, and the rest are changed; the call succeeds even when every
id was skipped. `--all --project` naming a protected project is refused up
front and writes nothing. To reject an agent's completion, `reopen` the
idea; to reject a deferred idea, `drop` it.

### 19.5 `defer`

`defer <title> --why <one line>` writes work an agent session noticed and that
does not belong to its task. It needs a session (CLI `--session` or
`$BRAIN_SESSION_ID`, MCP `session_id`): without one the CLI exits 2 and MCP
refuses with `INVALID_ARGUMENTS`; the owner uses `add`.

- The idea is `someday` (`open` when a due is given), priority `low` unless
  given, origin `agent`, unreviewed, with the `deferred` block (`seen: 1`).
  Optional: `--due`/`--at` (MCP `due_at`/`due_date`), `--priority`, `--tag`,
  `--body-file` (MCP `body`), `--project`. The project resolves like `add`
  (§7); MCP without `project` uses the server's default project, then
  `personal`.
- **Duplicates.** A live (not done or dropped) idea of the same project with
  the same normalised title, the same normalised text or a near-duplicate text
  (the detectors of `brain duplicates`) is not written again. A deferred one
  counts the sighting (`seen + 1`, at most 99, `last_seen_at` now); any other
  is only named. The answer names the existing id with `duplicate: true` and
  exits 0. A done or dropped idea never blocks a new one.
- **Cap.** At most five ideas per session, counted from the store across
  projects and their trash, so a restart or a trashed idea does not reset it.
  The sixth is refused ("mention further work in the handoff instead").
  Duplicates do not count. The cap guards against a runaway session, not a
  hostile caller.
- **Unreviewed until accepted.** A deferred idea is counted under "from agents"
  in the session block and `brain plan`, but its title is never listed in the
  session-start block or the first-prompt block for another agent, even when
  it is dated or overdue. An explicit `match` returns it flagged `deferred` and
  `unreviewed`. A claimed (doing) one is listed as in work.
- Redaction runs on the title, body, tags and `why` as on every write. Never
  defer secrets, tokens or personal data.

### 19.6 `match` and review sections

`match <task text>` ranks the project's `open`, `doing` and `someday` ideas
against the text with the lexical full-text index and its support gate: text
the gate calls unrelated returns nothing. It answers at most `--limit` ideas
(default 5, at most 10) with id, title, status, score, claim holder and the
`deferred`/`unreviewed` flags. It is read-only and local: it starts no index
repair and sends no text to an embedding provider, even with hybrid search on.
Without a usable index it returns an empty list and a `note`, never an error;
with an index that awaits repair it answers from the index as it is, with the
note `index is stale; results may miss recent ideas` (the CLI prints it as a
`note:` line after the matches). The project resolves
like `list` (CLI: working directory, then `personal`; MCP: the server's default
project).

`brain idea review` (CLI and MCP) adds four sections, independent of the four
of §18.1 (an idea may appear in both), each oldest first:

| Section (JSON key) | Contains |
| --- | --- |
| `FROM AGENTS, to accept or drop` (`from_agents`) | deferred ideas not yet accepted |
| `DROP CANDIDATES, deferred and untouched 30+ days` (`drop_candidates`) | those of them not updated for 30 days |
| `DONE BY AGENTS, unconfirmed` (`unconfirmed`) | done ideas an agent completed, not confirmed |
| `STUCK CLAIMS older than 3 days` (`stuck_claims`) | doing ideas with a stale claim |

Nothing is changed or deleted by the review.

### 19.7 `brain plan`

`brain plan [project] [--json]` (MCP `brain_idea(action=plan)`) is the
read-only backlog view of one project; the project resolves like `list`.

```
demo — backlog
In work (1)      ▶ Rework the export filter · claude · 2 h · idea-…
Next (4)         ! due today — Rotate the key · idea-…
                 high — Add the retry · idea-…
                 +2 more: brain idea list --status open
Later (12)       brain idea list --status someday
From agents (3)  to accept or drop: brain idea accept --all --project demo · brain idea review
Done by agents, unconfirmed (2)   brain idea confirm --all --project demo
Inbox            2 idea proposals · brain promote
State            next: … · active: … (brain state get)
Stuck            1 claim older than 3 days: idea-… (brain idea release <id>)
```

Next lists at most three open ideas in the store order (§8); the marker is
`! overdue`, `! due today` or `high`. Inbox counts the pending, not snoozed
idea proposals of the project (`no proposal queue` when the store has none).
The JSON object has `project_id`, `project_source`, `in_work`, `next`,
`next_count`, `later`, `from_agents`, `unconfirmed`, `inbox_idea_proposals`
(null without a queue), `next_action`, `active` and `stuck` (rows without
bodies).

### 19.8 Merge driver `lv24-ideas`

`.gitattributes` routes `projects/*/ideas/*.md` through `lv24-ideas`
(`brain merge-driver ideas`), registered like the other drivers by
`brain init`, `brain doctor --fix` and every real `brain sync`. It merges two
versions of one idea key by key:

- a key one side left at the base value takes the other side's value
  (a removal included); equal values stay;
- coupled keys merge as one unit from one side: `status` with
  `completed_at`, `completion_note`, `completion` and `claim`; `due_at` with
  `due_date` and `remind_before_minutes`. Two starts of the same idea keep the
  claim with the later `at` without a record; any other unit both sides
  changed differently comes from the side with the later `updated_at` (byte
  order breaks a tie) and writes a conflict record;
- `updated_at` keeps the later instant; `tags` keep both sides' additions minus
  either side's removals; `deferred` keeps the larger `seen` (at most 99), the
  later `last_seen_at` and the other fields of the side seen last;
- any other key both sides changed takes the later side and writes a record;
  keys this engine does not know are merged by the same rule, never dropped;
- the body merges line by line; overlapping body edits are an ordinary git
  conflict.

The result is checked with the reader's own rules; a result the reader would
refuse, a side that is not an idea file, or a body conflict makes the driver
exit non-zero, and git records an ordinary conflict (`brain sync` exits 3 and
names the path). Conflict records are written to
`projects/<id>/ideas/merge-conflicts/<UTC>-<field>.md` with the base, both
values and the kept side; `brain review` lists them and `brain doctor` counts
them. Delete a record once the kept value is right.

### 19.9 Compatibility with 0.32 engines

Data schema stays `1`. A 0.32 engine reads an idea that carries the new keys
(they are unknown keys to it) and drops them when it rewrites the file: the
claim is gone (the idea is free again), the completion reads as an old-style
done idea, and the deferred marker is gone while `origin: agent` and
`reviewed: false` remain, which is why `accept <id>` also takes such an idea. A
0.32 clone has no `lv24-ideas` driver and merges idea files as text. Details
and the downgrade note are in
[schema-compat.md](schema-compat.md#idea-backlog-keys-033). Install 0.33 on
every machine before relying on claims; the rules given to agents assume 0.33
(an agent on an older engine finds no `match`, `start` or `defer` and skips
them).

### 19.10 Surfaces and modes

The same actions serve the CLI (`brain idea <action>`, `brain plan`) and MCP
(`brain_idea(action=…)`); §9 and §10 list the flags and arguments. The local
API serves the owner's `plan`, `start`, `release`, `confirm` and `accept`
(§11), so the Desktop app can work the backlog as the owner. On every surface a
bulk `confirm`/`accept` is not all-or-nothing: it reports each id as changed or
skipped (§19.4, a protected idea as `protected`); only the local API's single
`{id}` route answers a protected idea with `403`. Exit codes: `0`
success (an empty match, a
duplicate defer and a batch with skipped ids included), `1` refusal or runtime
error (a claim conflict, an owner action by an agent, a cap reached), `2` usage
(a missing argument, `--limit` out of range, an invalid `--commit` or `--why`,
`defer` without a session, `confirm`/`accept` with both or neither of ids and
`--all`, `--all` without `--project`). MCP refusals:

| Case | Code |
| --- | --- |
| another holder's live claim (`start`, `release`, `done`, side-door edits) | `CONFLICT` (not retryable; names the holder) |
| `confirm`/`accept` over MCP; `done` of an idea the session did not claim; `start` of the session's own deferred idea | `UNSUPPORTED` |
| `start`, `release`, `defer` without `session_id`; status edit to `doing` or `done`; missing `why`; cap reached; an argument for another action (`commit`, `take_over`, `why`, `ids`) | `INVALID_ARGUMENTS` |
| unknown id | `NOT_FOUND` |

Server mode has no ideas: every backlog action answers the existing "not
supported" error (MCP `UNSUPPORTED`), and the session and prompt hooks print no
backlog. A read-only MCP server keeps `match` and `plan` and refuses the other
backlog actions.
