# Ideas audit fixes and Notes Widget — design

- Date: 2026-11-28
- Status: **approved by the owner 2026-11-28** ("да, по рекомендациям"): memos personal by default
  (excluded from retrieval/search unless `--kind memo`), unscoped memos go to a `personal` project
  created on first use only after confirmation, killer features K1–K6 (section 11) in 0.29/1.9.
- Scope: engine 0.29.0 + Desktop 1.9.0
- Inputs: `docs/audit-2026-11-28.md`, recon reports in `C:\0project\lv24-brain\tmp\audit-2026-11-28\`

## 1. Intent

Desktop 1.8 shipped Ideas, reminders and a calendar. The owner says the release "looks not great".
The audit (`docs/audit-2026-11-28.md`) turned that into concrete defects: the list is buried under
chrome, rows are chip-heavy boxes in a box, priority is invisible, the drawer mixes two save models,
the calendar is a foreign grid, and the dashboard shows idea titles in a monospace link font.

The second goal is a **Notes Widget**: a small sticky-notes window, separate from the main window,
where the owner and an agent can read, write, edit and delete notes attached to an idea, a project or
a record. Today the only place for free text on an idea is the idea body, edited inside a form drawer
and invisible as a separate thing to an agent.

## 2. Goals, non-goals, anti-goals

Goals
- G1. Fix the P1 audit items in the Ideas UI, reminders and release notes (section 4).
- G2. Notes Widget: separate `notes` window, opened from an idea row, the command palette or the tray;
  CRUD with autosave, trash and undo; filters by context; pin; always-on-top; remembered geometry.
- G3. Agents read and write the same notes through CLI `brain memo`, MCP `brain_memo` and the local API,
  with the same project read/write scopes as ideas.
- G4. Notes sync between machines through the existing git data repo.

Non-goals
- Rich text, images or attachments in notes (Markdown text only).
- Real-time collaborative editing; notes are single-writer files (existing multi-writer model).
- A mobile or web notes client.
- Implementing killer features from the shortlist that the owner has not picked.

Anti-goals (a failure even if it "works")
- An agent deletes or rewrites a human note without being asked (no auto-delete, no silent overwrite).
- Personal notes leak into `brain_context` / knowledge retrieval for other agents and projects.
- The notes window becomes a second main window (navigation, settings, project switcher).
- A new heavyweight editor dependency (CodeMirror/Monaco/TipTap) for a sticky-note use case.

## 3. Constraints

- Zero cost; no cloud sync; git data repo stays canonical.
- `localapi-v1` strictly additive; OpenAPI copy + `schema.d.ts` regenerated; `npm run api:check` green.
- MCP read/write allowlists, no wildcard; read-only server refuses every write action.
- Atomic writes, redaction on write, schema additive, `schema_version: 1`.
- Desktop: existing tokens/primitives, no inline styles, FSD direction, i18n en/ru/zh, dark theme,
  keyboard, reduced motion, forced colors, 760×540 and 200 % zoom.
- Webview never sees the API token (all calls through `api_request`).

## 4. Audit fixes in scope (P0/P1 only; P2/P3 wait for selection)

| ID | Fix | Workstream |
|---|---|---|
| A1 | Ideas page density: undo/error notices → global toast area; hint → placeholder; compact scope select inline with tabs; single page title (drop topbar duplicate on Ideas) | desktop UI |
| A2 | Row: one quiet meta line instead of 3–4 bordered pills; project **name** not id; priority marker for `high`; reminder chip only when it differs from the default; no list container border around rows | desktop UI |
| A3 | `someday` ideas never get an overdue chip (`IdeaRow.tsx:36`) | desktop UI |
| A4 | Clicking a done idea opens it (read the completion note); reopen only via the explicit control (`IdeaRow.tsx:63`) | desktop UI |
| A5 | Accessible name of the row open-button is the title, not the due date | desktop UI |
| A6 | Dashboard "Ideas today": titles use the body font, not `.table-link` mono + underline (`IdeasTodayCard.tsx`, `global.css:814,1278`) | desktop UI |
| A7 | Calendar drag in WebView2: `dragDropEnabled: false` on the main window, verified natively | desktop shell |
| A8 | Missed-reminder digest persists until dismissed (`reminders.rs:647-658, 989-1022`); deliver before saving the watermark | desktop Rust |
| A9 | Reminder loop: additive `problems=false` (or idea-only problem scan) so the 30 s tick stops scanning all record kinds | engine + desktop |
| A10 | Release notes: real notes body for desktop 1.8.0 / engine 0.28.0 releases and `latest.json`; status lines in desktop README/docs say "published" | release ops |
| A11 | Engine E1: atomic CAS for idea PATCH — re-read/compare/apply/write under an interprocess file lock (`app/ideas.go:525-531`, `fsstore/ideas.go:581-618`); the memo store reuses the same primitive | engine |
| A12 | Shared "overdue" contract (audit #19): golden fixture used by Go, TS and Rust tests, someday never overdue (desktop #2 + engine E6) | engine + desktop |

Each fix lands with a test (listed in the audit) and before/after screenshots for UI items.

## 5. Notes Widget — data model

### 5.1 Options

| | (a) git-backed `kind: memo` | (b) local-only SQLite/JSON | (c) reuse project `note` |
|---|---|---|---|
| Agent access | CLI/MCP/API, scoped | none without a new bridge | yes |
| Sync | git, like ideas | none | git |
| Per-note edit/delete | yes (one file per memo, CAS on `updated_at`) | yes | poor: notes are append-only knowledge, ownership rules, no trash UX |
| Retrieval leakage | controlled by an `ExcludeKinds` entry | n/a | notes **are** knowledge: leaks by design |
| Cost | M/L (new kind across engine surfaces) | S | S but wrong semantics |

**Recommendation: (a)**, with a desktop-only *unsaved draft* buffer in memory (not on disk) for
autosave between debounces. A local-only SQLite store (b) fails G3/G4; (c) mixes personal scratch
text into curated knowledge and breaks per-note delete.

### 5.2 File layout and schema

`projects/<project_id>/memos/memo-<yyyy-mm-dd>-<slug>-<ulid>.md` — one file per memo, single writer,
create-only ULID, same rules as ideas. Global notes live in a reserved project (`personal`, created on
first use only after the owner confirms — never implicitly).

```yaml
---
kind: memo
schema_version: 1
id: memo-2026-11-28-pricing-thoughts-01m8...
project_id: lv24-brain
title: Pricing thoughts          # optional; derived from first line when empty
author: human | agent             # who created it
harness: opencode                 # optional, agent only
source: desktop | cli | mcp | api
links:                            # zero or more anchors
  idea: idea-2026-11-28-...       # optional
  record: decision-...            # optional
pinned: false
created_at: ...
updated_at: ...                   # CAS token
updated_by: human | agent
---
<markdown body, redacted on write, max 64 KiB>
```

- Trash = move to `projects/<id>/trash/memos/` (same mechanism as ideas `rm/restore`).
- Problem rows: unreadable/conflicted memo files surface like idea problems.
- History: git history of the file; the UI shows `updated_at/updated_by` only (no in-app history view in v1).
- Limits: body 64 KiB, title 200 chars, 2 000 memos per project listed (paged API).
- Retrieval: `memo` is added to `ExcludeKinds` in `brain_context` and excluded from `brain search`
  unless `--kind memo` is passed explicitly. **Decision for the owner:** notes are personal by default.
- Export (`exchange`): memos are excluded by default, included with an explicit flag (fixes the same
  gap ideas have today — recon-5 P2-5).

### 5.3 Engine surfaces

- CLI `brain memo add|list|show|edit|rm|restore|pin|unpin [--idea <id>] [--record <id>] [--project <id>]`.
- MCP `brain_memo` actions: read `list, get`; write `add, update, rm, restore, pin`.
  `rm` only moves to trash; there is **no** purge action over MCP. An agent `update` of a memo with
  `author: human` requires the caller to pass the current `updated_at` (CAS) — no blind overwrite.
- Local API (additive): `GET/POST /v1/memos`, `GET/PATCH/DELETE /v1/memos/{id}`,
  `POST /v1/memos/{id}/restore`; filters `project, idea, record, pinned, q, status=active|trashed`.
  PATCH requires `updated_at`; stale → `409 conflict` with the current memo.
- One place for the record-kind list (recon-5 P2-6) before adding `memo`, so the new kind is
  registered once.

## 6. Notes Widget — desktop

- Window: Tauri `WebviewWindow` label `notes`, route `#/notes?ctx=idea:<id>` in the same bundle,
  created lazily on first open; single instance (`get_webview_window("notes")` → `show + set_focus`).
  Close hides; Quit from tray quits both. Size default 420×520, min 320×360; geometry persisted in
  desktop settings. `alwaysOnTop` toggle in the window header.
- Capability: `capabilities/notes.json` with `"windows": ["notes"]`, only the permissions it needs.
  Before shipping, add per-window command scoping so `notes` can call only `api_request` on
  `/v1/memos*`, `/v1/ideas/{id}` (read) and `/v1/projects` (read) — recon-5 P2-4.
- Hard-coded `"main"` labels (`reminders.rs:834,848`, `tray.rs:120`, `show_main_window`) and `emit()`
  broadcasts are reviewed; targeted events use `emit_to`.
- Entry points: idea row context action "Notes", drawer header button, command palette
  "Open notes", tray "Notes". Opening from an idea sets context `idea:<id>`.
- Layout: left list (All / This idea / Project / Pinned + search), right editor. At < 560 px the list
  collapses into a header dropdown (single column).
- Editor: plain `<textarea>` with Markdown source (no new dependency); read mode reuses the record
  body renderer (`pages/memory/ui/RecordBody.tsx`, lifted to `shared/ui` or an entity slice first).
  Command palette action lives in `features/command-palette`.
- Autosave: debounce 800 ms, status "Saving… / Saved / Conflict"; `Ctrl+Enter` saves now; `Esc`
  hides the window (with unsaved text flushed first). Conflict → keep local text, show the remote
  version side by side, "Keep mine / Take theirs".
- Delete → trash with an undo toast (8 s); trash view lists and restores.
- Each memo shows author badge (human/agent), relative time, source.
- i18n en/ru/zh; focus order, keyboard, reduced motion, forced colors.

## 7. Security and privacy

- Redaction on write (existing `redact`), secrets never stored; memo bodies never logged.
- Agent writes are project-scoped like ideas; read-only MCP refuses all write actions (test ties the
  dispatch switch to the action lists).
- No auto-delete, no purge over MCP/API; purge only via CLI `brain memo purge` with confirmation (later).

## 8. Tests

- Engine: store round-trip, CAS conflict, trash/restore, problem rows, redaction, limits, retrieval
  exclusion, export flag, CLI golden output, MCP read-only refusal, local API contract tests.
- Desktop: `NotesStore` (autosave debounce, conflict, undo), window lifecycle IPC (single instance,
  hide on close, geometry restore) in Rust tests, component tests en/ru/zh, a11y roles,
  screenshots 980×720 / 760×540 / 200 %, manual WebView2 checklist.

## 9. Rollout

1. Engine 0.29.0: kind registry refactor → memo store → CLI → local API → MCP → docs.
2. Desktop 1.9.0: audit P1 fixes → notes window shell + capability scoping → notes UI → reminders fixes.
3. Docs site en/ru/zh: Notes guide, CLI/MCP reference, release notes.
4. No push/merge/release without the owner's "ok".

## 10. Owner decisions (2026-11-28)

1. Memos are personal by default: excluded from `brain_context` and default search; `--kind memo` opts in.
2. A memo without a project goes to the `personal` project; when it does not exist, the caller is asked
   to confirm creation (CLI `--create-personal`, desktop confirm dialog, MCP refuses with a hint).
3. Killer features in 0.29/1.9: K1–K6 below. Everything else stays in the backlog.

## 11. Killer features in scope

- **K1 Notes Widget** — sections 5–6.
- **K2 Global quick-capture hotkey** — desktop registers a configurable global shortcut (default
  `Ctrl+Alt+Space`, off until enabled in Settings) that shows a small `capture` window with one input;
  Enter creates the idea (with K3 date parsing), Esc hides. Explicit intent only. Uses the official
  `tauri-plugin-global-shortcut` (justified: no other way to receive a system-wide hotkey).
- **K3 Natural-language dates** — one engine parser (en + ru): `today`, `tomorrow`, weekday names and
  abbreviations, `in N d|h|w`, `next week`, optional `HH:MM`/`H`, `сегодня`, `завтра`, `послезавтра`,
  `пн..вс`, `через N дн|ч|нед`. CLI `--due` accepts it; local API/MCP add accept additive
  `parse_due: true` that extracts a trailing date phrase from the title. Desktop never parses dates.
- **K4 Snooze** — `brain idea snooze <id> --until <when>` and MCP/API action that moves the due
  (keeps all-day vs timed shape) and clears the per-due reminder watermark; desktop notification
  actions "Done" (asks for confirmation in the app — never auto-done) and "Snooze 1h / tomorrow".
- **K5 Propose** — MCP `brain_idea` action `propose` writes an idea proposal to the existing Inbox
  proposal queue instead of an idea; the owner accepts or rejects in Desktop Inbox / `brain inbox`.
  Accept creates the idea with `source: proposal:<id>`.
- **K6 Weekly review** — `brain idea review [--stale-days 14]` / MCP action `review` / `GET
  /v1/ideas/review`: sections overdue, stale (open/doing untouched ≥ N days), undated open, someday
  older than 30 days; Desktop "Review" tab with bulk actions (snooze, someday, drop with reason, open).
