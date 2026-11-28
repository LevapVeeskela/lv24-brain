# Ideas audit fixes, Notes Widget and K1–K6 — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship engine 0.29.0 + Desktop 1.9.0 with the P1 audit fixes, the Notes Widget (`kind: memo` + `notes` window) and killer features K2–K6.

**Architecture:** Engine first (atomic idea mutation, kind registry, memo store → app → CLI → local API → MCP, then K3–K6 use cases), desktop second (window ACL, Ideas UI fixes, reminders fixes, contract sync, notes window, K2/K4/K5/K6 UI), docs last. Every engine surface goes through `internal/app`; desktop talks to the engine only through `api_request`.

**Tech Stack:** Go 1.27 (engine), Tauri v2 + Rust (desktop shell), React 19 + MobX + Vite + Vitest (desktop UI), VitePress (docs).

**Spec:** `docs/superpowers/specs/2026-11-28-ideas-audit-and-notes-widget-design.md` (approved 2026-11-28). Audit: `docs/audit-2026-11-28.md` — finding numbers `#N`/`EN` below refer to it.

## Global Constraints

- Worktrees: engine `C:\0project\lv24-brain\wt-029` (branch `feat/0.29-notes`), desktop `C:\0project\lv24-brain\wt-desktop-19` (branch `feat/1.9-notes`), docs `C:\0project\lv24-brain\wt-docs-029` (branch `feat/0.29-docs`). Never a new folder in `C:\0project`.
- Engine gates per task: `go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty; race tests with `go test -race` on touched packages.
- Desktop gates per task: `npm run check`, `npm run api:check`; Rust tasks also `cargo fmt --all --check`, `cargo clippy --all-targets -- -D warnings`, `cargo test --all-targets` in `src-tauri`.
- Docs gates: `npm test`, `npm run lint`, `npm run docs:build`.
- `localapi-v1` additive only: `internal/adapters/localapi/openapi.json`, `testdata/localapi-v1.operations`, `docs/localapi-v1.md`, contract tests change together; desktop copies `openapi.json` to `src/shared/api/openapi/localapi-v1.json` and regenerates `schema.d.ts` (never hand-edited).
- MCP: every action is listed in exactly one of the read/write lists; read-only server refuses every write action. No purge action over MCP or API.
- Memos: body ≤ 64 KiB (65536 bytes), title ≤ 200 code points, ≤ 2000 per project per list page; redaction on write; never logged; excluded from `brain_context` and default search.
- Never auto-done, never auto-delete ideas or memos.
- Desktop: no inline styles, FSD `app → pages → widgets → features → entities → shared` through `index.ts`, tokens only, i18n en/ru/zh for every new string, `data-testid` `<feature>-<element>` on new/touched key elements, layouts verified at 980×720, 760×540, 200 %.
- Only new dependency allowed: `tauri-plugin-global-shortcut` (+ its JS package) for K2.
- Implementers do not commit; the orchestrator commits per task (`feat(...)`/`fix(...)` conventional messages). No push, merge, tag, release or GitHub release edits without the owner's explicit "ok".
- Versions, CHANGELOG and release notes only in the final release-prep task.

## Review Focus

1. Two writers (desktop autosave + agent `update`) editing the same memo within one second → exactly one succeeds, the other gets `409` with the current memo; no field lost. Test in Task 5 (`TestMutateMemoConcurrentWritersOneWins`).
2. Notes window opened while the main window is hidden in tray, then Quit from tray → both windows close, no orphan process; closing notes only hides it. Test in Task 18 (Rust `notes_window_close_hides`) + manual checklist.
3. A memo body with a pasted secret (`ghp_…`, `AKIA…`) → stored redacted on every surface (CLI, API, MCP, desktop). Test in Task 6 (`TestMemoRedactsOnAddAndUpdate`).
4. NL date phrase that is also a title word ("Fix monday bug", "Купить пн") → only a **trailing** phrase is extracted, and only with `parse_due: true`; ambiguous → title untouched. Test in Task 10 (`TestExtractIdeaWhenTrailingOnly`).
5. Snooze of an all-day idea → stays all-day (date shifts), of a timed idea → stays timed; reminder for the new due fires once. Tests in Task 11 and Task 16.

---

## Wave E — engine (`C:\0project\lv24-brain\wt-029`)

### Task 1: Atomic idea mutation (E1)

**Files:**
- Modify: `internal/ports/ideas.go` (IdeaStore), `internal/adapters/fsstore/ideas.go:566-633`, `internal/app/ideas.go:503-664`, any other `ports.IdeaStore` implementation (grep `UpdateIdea(ctx context.Context, idea domain.Idea)`; server/memory stores)
- Test: `internal/adapters/fsstore/ideas_test.go`, `internal/adapters/localapi/ideas_test.go`

**Interfaces:**
- Produces: `IdeaStore.MutateIdea(ctx context.Context, id string, expectedUpdatedAt time.Time, mutate func(*domain.Idea) error) (domain.Idea, error)` — finds the file, takes `withFileLock` on the **current** path, re-reads, compares `expectedUpdatedAt` (zero = skip) returning `domain.NewRevisionConflictError(ports.RecordIdea, id, stored.UpdatedAt)`, calls `mutate` on the fresh copy, validates, bumps `updated_at` (same ≥ +1 s rule as today), writes (in place or move), returns the stored idea. `UpdateIdea` stays and becomes `MutateIdea(ctx, idea.ID, time.Time{}, func(i *domain.Idea) error { *i = idea; return nil })`.
- `App.UpdateIdea` builds a `mutate` closure from `IdeaUpdateInput` (all the field logic now at lines 532-627 moves inside it); limits/write-protection checks run inside the closure.

- [ ] Step 1: Failing tests `TestMutateIdeaConcurrentCASOneWins` (12 goroutines, same expected revision → exactly 1 nil error, 11 `RevisionConflictError`) and `TestMutateIdeaConcurrentFieldsMerge` (goroutine A sets title, B sets priority, both with zero expected → final file has both) in `fsstore/ideas_test.go`; `TestPatchIdeaConcurrentCAS` in `localapi/ideas_test.go` (12 parallel PATCH → one 200, rest 409).
- [ ] Step 2: `go test ./internal/adapters/fsstore -run MutateIdea -race -count=1` → FAIL (undefined).
- [ ] Step 3: Implement `MutateIdea` in fsstore and other stores; refactor `App.UpdateIdea`.
- [ ] Step 4: `go test -race ./internal/adapters/fsstore ./internal/app ./internal/adapters/localapi -count=1` → PASS; full engine gates PASS.

### Task 2: Idea correctness batch (E2–E7, E10, #7)

**Files:**
- Modify: `internal/adapters/fsstore/ideas.go:544-561` (dup id), `internal/mcpserver/refusal.go:152-158`, `internal/adapters/localapi/ideas.go` (+`openapi.json`, `testdata/localapi-v1.operations`, `docs/localapi-v1.md`), `internal/app/ideas_brief.go:250-261,351-361`, `cmd/brain/idea.go` (list footer, `edit/show` wording), `internal/app/ideas.go:455-466`
- Test: matching `_test.go` files

**Interfaces:**
- Produces: local API `GET /v1/ideas?problems=false` (additive bool, default true) → maps to `IdeaListOptions.SkipProblems`; 409 body gains additive `error.problem: {path: string, reason: string}` for problem files; `ideaProblems` scans only idea dirs (no notes/decisions/attempts/handoffs).

- [ ] Step 1: Failing tests:
  - `TestDuplicateIdeaIDIsProblem`: same id in `alpha` and `beta` → list reports a problem row `reason == "duplicate id in projects alpha, beta"`; `GetIdea` returns `*domain.ProblemError`.
  - `TestIdeaProblemRefusalNotRetryable`: MCP `get` on conflicted file → `Retryable == false`, text contains `resolve the file in git`, no `:\` or leading `/` path.
  - `TestIdeasProblemFieldOn409`: GET on conflicted file → 409, `error.problem.path` relative.
  - `TestListIdeasProblemsFalseSkipsNoteScan`: counting fake → zero note scans.
  - `TestListSomedayNotOverdue`: someday + past due renders under `SOMEDAY`, no `[!]`.
  - `TestBriefGlobalSlotPrefersOtherProject` and `TestBriefTieBreakCreatedAtThenID`.
  - CLI golden `TestIdeaListShowsTruncationFooter`: 402 ideas, default limit → last line `showing 100 of 402 · --limit 0 for all`.
- [ ] Step 2: run → FAIL. Step 3: implement. Step 4: engine gates PASS.

### Task 3: Shared due-state contract (#19, A12)

**Files:**
- Create: `internal/domain/idea_due.go`, `internal/domain/testdata/idea-due-state.v1.json`
- Modify: `internal/app/ideas_brief.go:431-442` (use it), `docs/ideas-contract.md` (table)
- Test: `internal/domain/idea_due_test.go`

**Interfaces:**
- Produces: `type IdeaDueState string` = `"none"|"overdue"|"today"|"week"|"later"`; `func IdeaDueStateAt(idea Idea, now time.Time, loc *time.Location) IdeaDueState`. Rules: terminal and someday → `none`; timed due before `now` → `overdue`; all-day date before today → `overdue`; same local date → `today`; within next 6 local days → `week`; else `later`; no due → `none`.
- Fixture JSON: array of `{name, now, tz, status, due_at?, due_date?, want}` with ≥ 14 cases incl. 23:59/00:00, DST (Europe/Minsk none, America/New_York 2026-03-08), timed-past-today, someday-past, done-past. Desktop Task 15 and Rust Task 14 consume the same file verbatim.

- [ ] Steps: failing table test reading the fixture → implement → brief uses it → gates PASS.

### Task 4: Record kind registry (#23)

**Files:**
- Create: `internal/ports/kinds.go`
- Modify: `cmd/brain/completion.go:45,122`, `internal/domain/validity.go:12` (if domain-level, keep list in domain and re-export), `internal/exchange/export.go:282`, `internal/mcpserver/context.go:418`, `internal/app/lifecycle.go:707`

**Interfaces:**
- Produces: `ports.RecordKinds() []string` (curated: state, note, decision, attempt, handoff, idea, memo — memo added in Task 5), plus `ports.RetrievalExcludedKinds() []string` = `idea, memo`, `ports.ExportDefaultKinds() []string` = current export list (no idea/memo). Every former hand-copied list calls these.
- Test: `TestKindListsHaveNoDrift` — grep-free: each consumer's exported/used set equals the registry (unit tests at each call site package).

- [ ] Steps: failing tests → replace lists (behavior identical) → gates PASS.

### Task 5: Memo domain + file store

**Files:**
- Create: `internal/domain/memo.go`, `internal/ports/memos.go`, `internal/adapters/fsstore/memos.go`
- Modify: `internal/adapters/fsstore/list.go` (`Problems()` covers memos), `internal/ports/kinds.go` (add `memo`)
- Test: `internal/domain/memo_test.go`, `internal/adapters/fsstore/memos_test.go`

**Interfaces:**
- `domain.Memo{ID, ProjectID, Title, Body string; Author MemoAuthor ("human"|"agent"); Harness string; Source string ("desktop"|"cli"|"mcp"|"api"); Links MemoLinks{Idea, Record string}; Pinned bool; CreatedAt, UpdatedAt time.Time; UpdatedBy MemoAuthor}`; `func (Memo) Validate() error`; constants `MaxMemoBodyBytes = 65536`, `MaxMemoTitleChars = 200`; `func NewMemoID(createdAt time.Time, title string) string` (`memo-YYYY-MM-DD-<slug>-<ulid>`; slug from first body line when title empty).
- `ports.RecordMemo = "memo"`; `ports.MemoFilter{ProjectID, IdeaID, RecordID, Query string; Pinned *bool; Trashed bool; Limit int; Cursor string}`; `ports.MemoStore` with `AppendMemo(ctx, domain.Memo) (domain.Memo, error)`, `ListMemos(ctx, MemoFilter) (items []domain.Memo, total int, err error)`, `GetMemo(ctx, id) (domain.Memo, error)`, `MutateMemo(ctx, id string, expectedUpdatedAt time.Time, mutate func(*domain.Memo) error) (domain.Memo, error)` (same lock primitive as Task 1), `TrashMemo(ctx, projectID, id string) error`, `RestoreMemo(ctx, projectID, id string) error`.
- Layout `projects/<id>/memos/<id>.md`, trash `projects/<id>/trash/memos/`; frontmatter per spec §5.2 (`links.idea`, `links.record`).

- [ ] Step 1: Failing tests: `TestMemoValidate` (empty body + empty title rejected; 65537-byte body rejected; title 201 runes rejected; author must be human|agent), `TestAppendListGetMemo`, `TestMutateMemoConcurrentWritersOneWins` (Review Focus 1), `TestMutateMemoStaleRevisionConflict`, `TestTrashRestoreMemo` (restore collision refused, file untouched), `TestMemoConflictFileIsProblem` (conflict markers → problem row, bytes unchanged), `TestListMemosFilterByIdeaAndPinned`.
- [ ] Step 2–4: FAIL → implement → engine gates PASS.

### Task 6: Memo use cases

**Files:**
- Create: `internal/app/memos.go`
- Modify: `internal/bootstrap/bootstrap.go` (wire store), `internal/app/*search*` / `mcpserver/context.go` (exclusion via `ports.RetrievalExcludedKinds()`), `internal/adapters/sqliteindex` (index memos for `--kind memo` search only), `internal/exchange/export.go` (`--include-memos`, `--include-ideas` flags, default off)
- Test: `internal/app/memos_test.go`

**Interfaces:**
- `App.AddMemo(ctx, MemoInput) (domain.Memo, error)`; `MemoInput{ProjectID, Title, Body, IdeaID, RecordID, Harness, Source string; Author domain.MemoAuthor; Pinned bool; CreatePersonal bool}` — empty `ProjectID` with `IdeaID` → idea's project; empty both → `personal`; missing `personal` and `!CreatePersonal` → `domain.NewValidationError("memo.project", "personal project does not exist; confirm creation")`.
- `App.ListMemos(ctx, MemoListOptions) (MemoListResult{Memos, Total, Problems, NextCursor}, error)`, `App.GetMemo`, `App.UpdateMemo(ctx, MemoUpdateInput{ID string; ExpectedUpdatedAt time.Time; Title, Body *string; Pinned *bool; Author domain.MemoAuthor})` — when stored `Author == human` and caller `Author == agent` and `ExpectedUpdatedAt.IsZero()` → validation error `memo.expected_updated_at required to edit a human memo`; `App.TrashMemo`, `App.RestoreMemo`.

- [ ] Step 1: Failing tests: `TestMemoRedactsOnAddAndUpdate` (Review Focus 3), `TestAgentCannotBlindEditHumanMemo`, `TestMemoDefaultsToIdeaProject`, `TestPersonalProjectNeedsConfirmation`, `TestMemoExcludedFromContextAndDefaultSearch`, `TestSearchKindMemoFindsMemo`, `TestExportExcludesMemosByDefault`.
- [ ] Step 2–4: FAIL → implement → gates PASS.

### Task 7: CLI `brain memo`

**Files:** Create `cmd/brain/memo.go`, `cmd/brain/memo_test.go`; Modify `cmd/brain/main.go` (dispatch), `cmd/brain/completion.go`, `docs/cli.md`

**Interfaces:** `brain memo add [--project] [--idea] [--record] [--title] [--pin] [--create-personal] [--body-file|-] [text...]`, `list [--project] [--idea] [--pinned] [--trashed] [--query] [--limit] [--json]`, `show <id> [--json]`, `edit <id> [--title] [--body-file] [--expected-updated-at]`, `rm <id>`, `restore <id>`, `pin <id>`, `unpin <id>`. Author `human`, source `cli`. Output verbs: `added memo <id>`, `updated memo <id>`, `trashed memo <id>`, `restored memo <id>`.

- [ ] Steps: golden tests per action (incl. `--json` envelope `{schema, data}`) → FAIL → implement → gates PASS.

### Task 8: Local API `/v1/memos`

**Files:** Create `internal/adapters/localapi/memos.go`, `memos_test.go`; Modify `openapi.json`, `testdata/localapi-v1.operations`, `docs/localapi-v1.md`, route registration

**Interfaces:** `GET /v1/memos?project=&idea=&record=&pinned=&q=&status=active|trashed&limit=1..200&cursor=` → `{items: Memo[], total, next_cursor?, problems: [{path, reason}]}`; `POST /v1/memos` body `{project_id?, idea_id?, record_id?, title?, body, pinned?, create_personal?}` → 201 (author `human`, source `desktop` when header `X-Brain-Client: desktop` else `api`); `GET /v1/memos/{id}`; `PATCH /v1/memos/{id}` `{expected_updated_at (required), title?, body?, pinned?}` → 200 or 409 `{error:{code:"conflict", current_revision, memo}}`; `DELETE /v1/memos/{id}` → 204 (trash); `POST /v1/memos/{id}/restore` → 200. JSON snake_case like ideas.

- [ ] Steps: contract tests (operations file diff, each route happy + 400/404/409) → FAIL → implement → gates PASS.

### Task 9: MCP `brain_memo` + dispatch/allowlist guard

**Files:** Create `internal/mcpserver/memos.go`, `memos_test.go`; Modify `internal/mcpserver/catalog.go:439` surface test, `internal/mcpserver/ideas.go` (guard test), `docs/mcp.md`

**Interfaces:** actions read `list, get`; write `add, update, rm, restore, pin, unpin`. Author `agent`, harness from server config. `rm` = trash only.

- [ ] Step 1: Failing tests `TestMemoReadOnlyRefusesWrites`, `TestMemoRoundTripAddGetUpdate`, `TestEveryDispatchedActionIsListed` (table-driven over `brain_idea` and `brain_memo`: each `case` string in dispatch ∈ read ∪ write, lists disjoint).
- [ ] Steps 2–4: FAIL → implement → gates PASS.

### Task 10: K3 natural-language dates

**Files:** Create `internal/domain/ideawhen.go`, `ideawhen_test.go`; Modify `cmd/brain/idea.go` (`--due`, `--until`), `internal/app/ideas.go` (`IdeaInput.ParseDue bool`), `internal/adapters/localapi/ideas.go` + openapi (additive `parse_due` on POST), `internal/mcpserver/ideas.go` (`parse_due` arg)

**Interfaces:** `domain.ParseIdeaWhen(text string, now time.Time, loc *time.Location) (IdeaWhen, error)`, `type IdeaWhen struct{ DueAt *time.Time; DueDate string }`; `domain.ExtractIdeaWhen(title string, now time.Time, loc *time.Location) (rest string, when IdeaWhen, ok bool)` — only a trailing phrase; `ok=false` leaves title unchanged. Grammar per spec §11 K3 (en+ru, weekday = next occurrence, today's weekday = +7; bare hour `9` = 09:00; `fri 9` timed; past time `today 08:00` stays today).

- [ ] Step 1: Failing table tests `TestParseIdeaWhenEnRu` (≥ 25 cases, fixed `now = 2026-11-28T10:00 Europe/Minsk` Saturday: `tomorrow`→2026-11-29 all-day, `fri 9:00`→2026-12-04T09:00, `пн`→2026-11-30, `через 3 дн`→2026-12-01, `in 2h`→12:00 timed, `next week`→2026-12-07, `сб`→2026-12-05), `TestExtractIdeaWhenTrailingOnly` (Review Focus 4: `"Fix monday bug"` → ok=false; `"Call Bob fri 9:00"` → rest `"Call Bob"`; `"Купить пн"` → ok=true rest `"Купить"`; `"monday"` alone → ok=false, title never empty).
- [ ] Steps 2–4: FAIL → implement → gates PASS.

### Task 11: K4 snooze

**Files:** Modify `internal/app/ideas.go` (+`SnoozeIdea`), `cmd/brain/idea.go` (`snooze`), `internal/adapters/localapi/ideas.go` + openapi (`POST /v1/ideas/{id}/snooze` `{until: string (NL or ISO), expected_updated_at?}`), `internal/mcpserver/ideas.go` (write action `snooze`)

**Interfaces:** `App.SnoozeIdea(ctx, id string, until string, expected time.Time) (domain.Idea, error)` via `MutateIdea`; all-day stays all-day (`DueDate` = parsed date), timed stays timed (if `until` has no time, keep the old time of day); terminal → validation error.

- [ ] Steps: `TestSnoozeKeepsShape` (Review Focus 5), `TestSnoozeTerminalRefused`, CLI golden, API/MCP tests → implement → gates PASS.

### Task 12: K5 idea proposals

**Files:** Modify `internal/domain/proposal.go:70-83` (`ProposalIdea = "idea"`), `internal/app/promote.go:254,401` (accept → `AddIdea` with `Source{Type:"proposal", ID: proposalID}`; add `"proposal"` to `validIdeaSourceType`), `internal/mcpserver/ideas.go` (write action `propose` → proposal with sections Title/Due/Priority/Body), `cmd/brain` inbox rendering if kind-specific, docs `docs/mcp.md`

- [ ] Steps: `TestProposeIdeaCreatesProposalNotIdea`, `TestAcceptIdeaProposalCreatesIdea`, `TestRejectIdeaProposalCreatesNothing` → implement → gates PASS.

### Task 13: K6 weekly review

**Files:** Modify `internal/app/ideas.go` (or new `ideas_review.go`), `cmd/brain/idea.go` (`review`), localapi `GET /v1/ideas/review?project=&stale_days=1..365` + openapi, MCP read action `review`, `docs/ideas-contract.md`

**Interfaces:** `App.ReviewIdeas(ctx, IdeaReviewOptions{ProjectID string; StaleDays int (default 14)}) (IdeaReview{Overdue, Stale, Undated, OldSomeday []domain.Idea}, error)` — each idea appears in the first matching section only, in that order; uses `IdeaDueStateAt`.

- [ ] Steps: `TestReviewSectionsExclusiveAndOrdered`, CLI golden, API/MCP tests → implement → gates PASS.

---

## Wave D — desktop (`C:\0project\lv24-brain\wt-desktop-19`)

Order: Task 14 alone; then 15/16/17 in parallel (disjoint files below); Task 18 after Wave E Task 8–13 merged into the engine branch and 0.29 engine built locally (`LV24_BRAIN_BIN` for runtime smoke); then 19→20→21; 22–24 in parallel.

### Task 14: Window plumbing, per-window ACL, reminders fixes (#21, #6, #24–27, #7 client, P3 titles)

**Files:** `src-tauri/build.rs`, `src-tauri/capabilities/default.json` → `main.json`, create `capabilities/notes.json`, `capabilities/capture.json`, `src-tauri/src/tray.rs:120`, `src-tauri/src/reminders.rs:33,605-606,629,647-658,834,848,954,989-1063`, `src-tauri/src/lib.rs`, `src-tauri/tauri.conf.json` (`dragDropEnabled: false` on `main`, #5)

**Interfaces:** `tauri_build::Attributes::new().app_manifest(AppManifest::new().commands(&[...]))` so each command needs `allow-<command>`; `main` gets all current commands; `notes` and `capture` get `api_request`, `ui_ready`, `notes_window_*`, `capture_window_hide`. Rust-side path guard: requests from a window labelled `notes` are allowed only for `/v1/memos*`, `GET /v1/ideas/{id}`, `GET /v1/projects`; `capture` only `POST /v1/ideas`. Helper `fn main_window(app) -> Option<WebviewWindow>` replaces string literals; targeted events via `emit_to("main", …)`. Reminder poll passes `problems=false`; digest kept in watermark until `reminders_dismiss_digest`; deliver then save; first-seen per key so a lead added inside its window gives a live toast; when `total > rows.len()` skip `notified.retain`; watermark stores only ids when `hide_titles`; Rust consumes `idea-due-state.v1.json` fixture.

- [ ] Rust tests: `api_request_from_notes_rejects_other_routes`, `digest_survives_restart_until_dismissed`, `deliver_before_watermark_save`, `lead_added_inside_window_is_a_live_toast_not_a_digest`, `truncated_page_keeps_existing_keys`, `hide_titles_watermark_has_no_titles`, `due_state_matches_engine_fixture` → FAIL → implement → Rust gates + `npm run check` PASS; manual WebView2: calendar drag works.

### Task 15: Ideas page density + row + dashboard card (#1–4, #10, #15, #20, P3 list items)

**Files (owned):** `src/pages/ideas/ui/IdeasPage.tsx`, `src/pages/ideas/ui/IdeaRow.tsx`, `src/widgets/ideas-today/ui/IdeasTodayCard.tsx`, move `src/pages/ideas/model/format.ts` + `ui/labels.ts` + store interface to `src/entities/ideas/model/` (re-export from `entities/ideas/index.ts`), `src/shared/i18n/*` keys `ideas.*`; `global.css` only the `.ideas-page*`, `.idea-row*`, `.idea-chip*`, `.idea-preview*` blocks (lines ~2380-2530) and rail ≤860 block (2201-2212); copy fixture to `src/entities/ideas/model/__fixtures__/idea-due-state.v1.json`.

**Interfaces:** `dueState(idea, now, tz)` in `entities/ideas/model/dueState.ts` mirrors `IdeaDueStateAt` (fixture-tested). Notices for completed/trashed/undo/error go through the existing global feedback channel; hint text becomes the quick-add placeholder; scope select compact (visually hidden label) in the tabs row; Ideas page has no duplicate topbar title; row = checkbox + title (button with `aria-label` = title, opens drawer for **any** status) + one muted meta line (`project name · due`); pills only for overdue and non-open status; `high` → `.idea-row--high` left marker; no default lead written on edit (`IdeasStore.ts:314-319`); dashboard titles use `.idea-preview-title` (body font, no underline); lint rule `no-restricted-imports` forbidding `@/pages/*` from `widgets/`, `features/`, `entities/`, `shared/`.

- [ ] Tests: `IdeaRow.test`: someday+past → no `.is-overdue`; done title click → `onOpen` called, `onToggle` not; all fields → ≤ 2 `.idea-chip`; high → `.idea-row--high`; open-button name = title. `IdeasPage.test`: completing renders no `.notice` before `#ideas-list`. `dueState.test` reads the fixture. → FAIL → implement → `npm run check` PASS; screenshots before/after 980×720, 760×540 (first `.idea-row` top < 540), 200 %, en/ru/zh.

### Task 16: Calendar + drawer polish (#11–14, #16–18) + K4 drawer snooze

**Files (owned):** `src/pages/ideas/ui/IdeasCalendar.tsx`, `src/pages/ideas/model/calendar.ts`, `src/pages/ideas/ui/IdeaDrawer.tsx`, `global.css` blocks `.ideas-calendar*`, `.idea-drawer*` (~2540-2600, 2670-2860, 2961-3009), z-index tokens `--z-drawer`, `--z-toast` in `:root`.

**Interfaces:** agenda includes all-day items first; calendar chip shows overdue/high markers, single grid border, focus ring distinct from today ring; drawer heading = idea title, one save model (autosave on blur + status, no Save button), sticky footer, reminder presets (same list as Settings), completion note auto-height; snooze menu (1 h, tomorrow, next week, custom NL) calling `POST /v1/ideas/{id}/snooze`; toast layer above drawer.

- [ ] Tests: `calendar.test`: agenda today includes all-day; `IdeasCalendar.test`: overdue chip has `.is-overdue`; `IdeaDrawer.test`: heading is title, no Save button, snooze calls API with `until:"tomorrow"` → FAIL → implement → `npm run check` PASS; screenshots.

### Task 17: Contract sync + entities

**Files (owned):** `src/shared/api/openapi/localapi-v1.json` (copy from engine branch), `src/shared/api/generated/schema.d.ts` (generated), create `src/entities/memo/{api/memoApi.ts, model/types.ts, index.ts}` + tests, extend `src/entities/ideas/api/ideasApi.ts` (`snooze`, `review`, `parse_due`, `problems=false`)

**Interfaces:** `memoApi.list(filter) → MemoListResult`, `get(id)`, `create(input)`, `update(id, patch & {expectedUpdatedAt})` throws `MemoConflictError{current: Memo}` on 409, `trash(id)`, `restore(id)`. Camel-case `Memo` type mapped from snake_case.

- [ ] Tests `memoApi.test.ts` (409 → `MemoConflictError`, 204 trash) → FAIL → implement → `npm run check` + `npm run api:check` PASS.

### Task 18: Notes window shell (K1)

**Files:** create `src-tauri/src/notes_window.rs`, modify `src-tauri/src/lib.rs`, `src-tauri/src/tray.rs` (menu item "Notes"), `src-tauri/src/settings.rs` (`notes_geometry`, `notes_always_on_top`), `src/app/App.tsx` / router (`#/notes` route rendered without rail when window label is `notes`)

**Interfaces:** commands `notes_window_open(context: Option<String>)` (single instance: existing → `show + set_focus` + emit_to("notes","notes-context",ctx)), `notes_window_set_always_on_top(on: bool)`, `notes_window_hide()`; window 420×520, min 320×360, geometry saved on move/resize (debounced) and restored; `CloseRequested` on `notes` → hide; app Quit closes all.

- [ ] Rust tests: `notes_window_single_instance`, `notes_window_close_hides` (Review Focus 2), `notes_geometry_roundtrip` → FAIL → implement → Rust gates PASS; manual: tray Quit with notes open exits cleanly.

### Task 19: Notes UI (K1)

**Files:** create `src/pages/notes/{ui/NotesPage.tsx, ui/NoteList.tsx, ui/NoteEditor.tsx, model/NotesStore.ts, index.ts}` + tests, `src/pages/notes/ui/notes.css` (slice style file), lift `src/pages/memory/ui/RecordBody.tsx` renderer to `src/shared/ui/markdown/` (keep re-export), i18n `notes.*` en/ru/zh

**Interfaces:** `NotesStore` (MobX): `context: {kind:"idea"|"project"|"record"|"global", id?}`, `filter: "all"|"context"|"project"|"pinned"|"trash"`, `query`, `selectedId`, `draft`, `saveState: "idle"|"saving"|"saved"|"conflict"|"error"`; autosave debounce 800 ms; `saveNow()` on Ctrl+Enter; Esc → flush then `notes_window_hide`; conflict shows "Keep mine / Take theirs"; delete → trash + undo toast 8 s; author badge, relative time, source. < 560 px → list collapses to a header select.

- [ ] Tests: `NotesStore.test` (debounce: 3 edits in 500 ms → 1 PATCH; conflict → `saveState==="conflict"`, local text kept; undo restores), `NotesPage.test` (en/ru/zh labels, roles listbox/textbox, data-testid `notes-list`, `notes-editor`, `notes-save-status`) → FAIL → implement → `npm run check` PASS; screenshots 420×520, 320×360, 200 %.

### Task 20: Notes entry points

**Files:** `src/pages/ideas/ui/IdeaRow.tsx` (context action "Notes" — coordinate: after Task 15 merged), `IdeaDrawer.tsx` header button (after Task 16), `src/features/command-palette/ui/CommandPalette.tsx` ("Open notes", "Notes for this idea"), `src/features/open-notes/{model/openNotes.ts,index.ts}`

**Interfaces:** `openNotes(context?: string)` → `invoke("notes_window_open", {context})`; context format `idea:<id>|project:<id>|record:<id>`.

- [ ] Tests: each entry calls `openNotes` with the right context → implement → `npm run check` PASS.

### Task 21: K2 quick-capture hotkey

**Files:** `src-tauri/Cargo.toml` + `package.json` (`tauri-plugin-global-shortcut` / `@tauri-apps/plugin-global-shortcut`, pinned), create `src-tauri/src/capture_window.rs`, `src/pages/capture/*`, Settings section in `src/pages/settings` (toggle + shortcut field, default `Ctrl+Alt+Space`, off)

**Interfaces:** command `capture_settings_set({enabled, shortcut})` (validates, re-registers, reports conflict), capture window 480×64 frameless centered, Enter → `POST /v1/ideas {title, parse_due:true, source:{type:"desktop"}}` → toast "Captured" + hide; Esc hides; never captures without the hotkey press.

- [ ] Tests: Rust `shortcut_validation_rejects_empty_and_conflict`; `CapturePage.test` (Enter posts with `parse_due:true`, Esc hides) → implement → all gates PASS; manual: hotkey from another app.

### Task 22: K4 notification actions

**Files:** `src-tauri/src/reminders.rs` (actions on toasts where the platform supports them; fallback in-app banner buttons), `src/features/reminders/*`

**Interfaces:** action "Snooze 1h" / "Tomorrow" → `POST /v1/ideas/{id}/snooze`; "Done" → focuses main window and opens the idea with a confirm prompt (never completes by itself).

- [ ] Tests: Rust `snooze_action_posts_snooze`, `done_action_opens_confirm_not_done`; UI fallback test → gates PASS; manual Windows toast.

### Task 23: K5 idea proposals in Inbox

**Files:** `src/pages/inbox/*` (render `kind: idea` proposals: title/due/priority; Accept/Reject use existing proposal routes)

- [ ] Tests: idea proposal renders fields; accept calls existing accept route → gates PASS.

### Task 24: K6 Review tab

**Files:** `src/pages/ideas/ui/IdeasReview.tsx` + test, tab registration in `IdeasPage.tsx` (one-line edit after Task 15), i18n

**Interfaces:** sections from `GET /v1/ideas/review`; row actions snooze (Task 16 menu component reused), someday, drop with reason, open; bulk select + apply.

- [ ] Tests: sections render in order; bulk snooze calls API per id → gates PASS; screenshots.

---

## Wave X — docs and release prep

### Task 25: Engine + desktop repo docs

**Files:** engine `docs/cli.md`, `docs/mcp.md`, `docs/localapi-v1.md` (if not done in tasks), `docs/ideas-contract.md`, `docs/memos.md` (new), `docs/ARCHITECTURE.md` (memo kind), `docs/status.md`; desktop `docs/ARCHITECTURE.md` (windows/capabilities), `docs/release.md`, README status lines (#9: 1.8.0 published); global AGENTS `--create` fix → edit `C:\0project\lv24-brain-data\global\AGENTS.md` (owner-shared file; `brain agents sync` after).

### Task 26: Docs site `lv24-brain-docs` (`wt-docs-029`)

Pages en/ru/zh with identical commands: Notes (desktop + CLI + MCP), ideas snooze/review/propose/NL dates, quick capture, unsigned installers block, desktop upgrade 1.7.2→1.8/1.9, redirect `/ideas/` → `/reference/ideas/`. Gates: `npm test`, `npm run lint`, `npm run docs:build`.

### Task 27: Release prep (after owner "ok" only)

Version bumps engine 0.29.0 (incl. `python/pyproject.toml`, `__init__.py`), desktop 1.9.0 + engine pin/checksums after the engine release, CHANGELOG, `docs/release-0.29.0.md`, `docs/release-1.9.0.md`, real notes files for GitHub releases and `latest.json` (#8); prepared bodies for editing the existing v0.28.0 / v1.8.0 releases. Push/tag/publish/deploy each need an explicit "ok".

---

## Self-review notes

- Spec coverage: §4 A1–A12 → Tasks 1–3, 14–16; §5 → 4–9; §6 → 14, 17–20; §7 → 6, 9, 14; §8 → tests in each task; §9 rollout → wave order; §11 K2–K6 → 10–13, 21–24.
- Not in this plan (P2/P3 not selected): #22 export of ideas default (flag added in Task 6, default unchanged), P3 polish items not tied to touched code, recon-4 P3 asset-name table (docs Task 26 covers "which file to download" only if cheap).
