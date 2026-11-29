# Session Attribution Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Store the authoring harness and session id on every agent-written note, decision, attempt and handoff, make them mandatory on the native MCP write tools, and expose them everywhere records are read.

**Architecture:** Extend `domain.Provenance` with `Session`, `Harness`, `LastSession`, `LastHarness`; enforce attribution at the MCP tool surface; auto-fill it from session hooks; accept it through additive CLI flags; persist it in fsstore frontmatter and Postgres; pass it through server create endpoints; expose it in record detail and the local API.

**Tech Stack:** Go (domain/app/adapters), YAML frontmatter (fsstore), Postgres migrations, MCP JSON schemas, Node ESM plugin tests.

**Spec:** `docs/superpowers/specs/2026-11-29-session-attribution-design.md`

## Global Constraints

- Field names: JSON `session`, `harness`, `lastSession`, `lastHarness`; frontmatter `session`,
  `harness`, `last_session`, `last_harness`; MCP arguments `session_id`, `harness`.
- Limits: session/last session ≤ 256 bytes, harness/last harness ≤ 64 bytes, valid UTF-8, no
  control characters, no surrounding whitespace.
- Mandatory only on native MCP writes (`brain_note` with `action=record`, `brain_decision`,
  `brain_attempt`, `brain_handoff`) and on legacy Engram write aliases (`session_id` required,
  harness `engram`). Human CLI writes without flags stay human.
- Old records without the fields read as empty; never reject, never backfill, never invent values.
- `localapi-v1` is additive only; update `openapi.json`, `testdata/localapi-v1.operations`, the
  route table in `docs/localapi-v1.md` and the contract tests together.
- Server migrations are forward-only: add `0011_record_attribution.sql`, bump
  `postgres.SchemaVersion` to 11, never edit 0010.
- MCP stdout is protocol-only; diagnostics go to stderr.
- Implementers do **not** run `go test ./...` (parallel agents share the tree); run only the
  packages they touch. The orchestrator runs the full suite at integration.
- Implementers do **not** commit, push, merge, or edit files outside their task's file list.
- Files shared between tasks: none by design. If a task needs a line outside its list, report it
  instead of editing.

## Review Focus

1. A write that supplies only one of `session_id`/`harness` — must be refused, never stored half.
2. A record/frontmatter file written before 0.29 (no attribution keys) — must read as empty and
   remain valid in lists, context and `record show`.
3. A topic upsert by a different session — creator pair must stay, `lastSession`/`lastHarness`
   must name the new writer; a human write sets them empty.
4. A legacy `mem_save` call without `session_id` — must be refused with an actionable message,
   not silently written without attribution.
5. A server create request without `provenance` — must keep the current human/reviewed/verified
   default, not become zero/unreviewed.

---

### Task 0: Provenance data model and app helpers (foundation gate)

**Files:**
- Modify: `internal/domain/provenance.go`
- Test: `internal/domain/provenance_test.go`
- Modify: `internal/app/provenance.go`
- Test: `internal/app/provenance_test.go`
- Modify: `cmd/brain/session.go:332-443` (call sites only)
- Test: `cmd/brain/session_provenance_test.go`

**Interfaces:**
- Consumes: nothing (first task).
- Produces:
  - `domain.Provenance` fields `Session`, `Harness`, `LastSession`, `LastHarness` (string).
  - Validation inside `Provenance.Validate()`.
  - `(*app.App).AutoCaptureProvenance(session, harness string) domain.Provenance`.

- [ ] **Step 1: Write the failing domain test**

Add to `internal/domain/provenance_test.go`:

```go
func TestProvenanceAttributionValidation(t *testing.T) {
	valid := Provenance{Session: "ses_1", Harness: "opencode",
		LastSession: "ses_2", LastHarness: "claude"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid attribution rejected: %v", err)
	}
	for name, p := range map[string]Provenance{
		"long session":  {Session: strings.Repeat("s", 257)},
		"long harness":  {Harness: strings.Repeat("h", 65)},
		"long last":     {LastSession: strings.Repeat("l", 257)},
		"control char":  {Session: "ses\n1"},
		"outer spaces":  {Harness: " opencode"},
	} {
		if err := p.Validate(); err == nil {
			t.Fatalf("%s: expected validation error", name)
		}
	}
}

func TestProvenanceAttributionSurvivesNormalize(t *testing.T) {
	in := Provenance{Origin: OriginAgent, Session: "ses_1", Harness: "codex",
		LastSession: "ses_2", LastHarness: "claude"}
	out := in.Normalized()
	if out.Session != in.Session || out.Harness != in.Harness ||
		out.LastSession != in.LastSession || out.LastHarness != in.LastHarness {
		t.Fatalf("normalize dropped attribution: %+v", out)
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./internal/domain -run 'TestProvenanceAttribution' -count=1`
Expected: FAIL — unknown fields / validation missing.

- [ ] **Step 3: Implement the fields and validation**

In `internal/domain/provenance.go` add to `Provenance`:

```go
Session     string `json:"session,omitempty"`
Harness     string `json:"harness,omitempty"`
LastSession string `json:"lastSession,omitempty"`
LastHarness string `json:"lastHarness,omitempty"`
```

Add private constants `maxProvenanceSessionBytes = 256` and `maxProvenanceHarnessBytes = 64`, and
a helper that trims, rejects surrounding whitespace, control characters, invalid UTF-8 and
over-limit values. Call it from `Validate()` for each non-empty field. Do not require the fields.

- [ ] **Step 4: Write the failing app test**

Add to `internal/app/provenance_test.go` (uses the existing fixture in that file):

```go
func TestAutoCaptureProvenanceCarriesSession(t *testing.T) {
	fixture := newContextFixture(t, true) // helper already in this package
	p := fixture.app.AutoCaptureProvenance("ses_1", "opencode")
	if p.Origin != domain.OriginAgent || p.Trust != domain.TrustStated ||
		p.Session != "ses_1" || p.Harness != "opencode" {
		t.Fatalf("provenance = %+v", p)
	}
}
```

- [ ] **Step 5: Run the app test to verify it fails**

Run: `go test ./internal/app -run TestAutoCaptureProvenanceCarriesSession -count=1`
Expected: FAIL — signature mismatch.

- [ ] **Step 6: Implement the helper and call sites**

Change `internal/app/provenance.go` to:

```go
func (a *App) AutoCaptureProvenance(session, harness string) domain.Provenance {
	return domain.Provenance{
		Origin:   domain.OriginAgent,
		Reviewed: !a.cfg.Security.QuarantineAgent,
		Trust:    domain.TrustStated,
		Session:  session,
		Harness:  harness,
	}
}
```

In `cmd/brain/session.go`, pass `opts.input.SessionID` and `opts.hook` to the helper in the
handoff call (`sessionEnd`) and change `captureDecisions` to
`captureDecisions(ctx, a, projectID, message, sessionID, harness string)`; the caller passes
`opts.input.SessionID, opts.hook`. Update the existing trusted-hook payload in
`cmd/brain/session_provenance_test.go` to include `"session_id": "ses_trusted"`; the frontmatter
assertions for `session:`/`harness:` land in Task 1, after fsstore renders the fields.

- [ ] **Step 7: Run the touched packages**

Run: `go test ./internal/domain ./internal/app ./cmd/brain -count=1`
Expected: PASS.

- [ ] **Step 8: Orchestrator commits**

```powershell
git add internal/domain/provenance.go internal/domain/provenance_test.go internal/app/provenance.go internal/app/provenance_test.go cmd/brain/session.go cmd/brain/session_provenance_test.go
git commit -m "feat(engine): add session attribution to provenance"
```

---

### Task 1: Storage — fsstore frontmatter, Postgres migration, exchange

**Files:**
- Modify: `internal/adapters/fsstore/records.go`
- Modify: `cmd/brain/session_provenance_test.go` (frontmatter assertions for the attribution)
- Test: `internal/adapters/fsstore/provenance_test.go`
- Create: `internal/adapters/postgres/migrations/0011_record_attribution.sql`
- Modify: `internal/adapters/postgres/postgres.go` (`SchemaVersion`)
- Modify: `internal/adapters/postgres/notes.go`, `decisions.go`, `attempts.go`, `handoffs.go`
- Test: `internal/adapters/postgres/integration_test.go` (DSN-gated case)
- Test: `internal/exchange/exchange_test.go`

**Interfaces:**
- Consumes: `domain.Provenance` fields from Task 0.
- Produces: on-disk keys and Postgres columns for all four fields on all four record kinds.

- [ ] **Step 1: Write the failing fsstore round-trip test**

In `internal/adapters/fsstore/provenance_test.go`, add a case that writes one record of each kind
with `Provenance{Origin: domain.OriginAgent, Reviewed: true, Trust: domain.TrustStated, Session:
"ses_1", Harness: "opencode", LastSession: "ses_2", LastHarness: "claude"}`, reads it back, and
asserts all four fields. Reuse the file's existing store fixture. For notes, assert the marker
JSON contains `"session":"ses_1"`; for the other three, assert the raw file contains `session:
ses_1`, `harness: opencode`, `last_session: ses_2`, `last_harness: claude`.

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/adapters/fsstore -run TestProvenance -count=1`
Expected: FAIL — fields missing.

- [ ] **Step 3: Extend `provenanceFrontmatter` and both mapping functions**

In `internal/adapters/fsstore/records.go` add `Session`, `Harness`, `LastSession`, `LastHarness`
with `yaml:"session,omitempty"`, `yaml:"harness,omitempty"`, `yaml:"last_session,omitempty"`,
`yaml:"last_harness,omitempty"`, populate them in `provenanceToFrontmatter`, and read them in
`provenanceFromFrontmatter`. Review writes copy the struct, so no extra change is expected; add an
assertion to the existing review test.

- [ ] **Step 4: Add the hook-capture frontmatter assertions**

In `cmd/brain/session_provenance_test.go`, after fsstore renders the fields, add
`"session: ses_trusted"` and `"harness: claude"` to the two `assertProvenanceFile` calls for the
trusted hook (lines ~54 and ~56), and add `"harness: opencode"` to the strict/OpenCode assertion
(line ~75). Do not add a session to the strict run: it intentionally supplies no session id.
Run: `go test ./cmd/brain -run TestSessionEndWritesAgentProvenance -count=1`

- [ ] **Step 5: Run the fsstore tests**

Run: `go test ./internal/adapters/fsstore -count=1`
Expected: PASS.

- [ ] **Step 6: Write the migration**

Create `internal/adapters/postgres/migrations/0011_record_attribution.sql`:

```sql
ALTER TABLE notes ADD COLUMN session text NOT NULL DEFAULT '';
ALTER TABLE notes ADD COLUMN harness text NOT NULL DEFAULT '';
ALTER TABLE notes ADD COLUMN last_session text NOT NULL DEFAULT '';
ALTER TABLE notes ADD COLUMN last_harness text NOT NULL DEFAULT '';
-- repeat the same four ADD COLUMN statements for decisions, attempts, handoffs
```

Bump `SchemaVersion = 11` in `internal/adapters/postgres/postgres.go`.

- [ ] **Step 7: Extend the four column lists, scans and inserts**

For each of `notes.go`, `decisions.go`, `attempts.go`, `handoffs.go`: add the four columns to the
`*Columns` constant, pass `record.Provenance.Session`, `.Harness`, `.LastSession`, `.LastHarness`
in the INSERT, and scan them back into `domain.Provenance`. Keep column order identical across
the constant, INSERT and Scan.

- [ ] **Step 8: Add the Postgres integration case**

In `internal/adapters/postgres/integration_test.go` (DSN-gated, follow the existing skip pattern),
create one of each record with the attribution pair and assert it reads back. Also assert a record
created without attribution reads empty strings.

- [ ] **Step 9: Add the exchange round-trip assertion**

In `internal/exchange/exchange_test.go` set the four fields on the exported fixture and assert
they survive export → import. No production change is expected; if the test fails, fix the
mapping in `internal/exchange/export.go` / `import.go` (`Normalized()` must keep the fields).

- [ ] **Step 10: Run the touched packages**

Run: `go test ./internal/adapters/fsstore ./internal/exchange -count=1`
Run (with a DSN, optional): `go test ./internal/adapters/postgres -count=1`
Expected: PASS or skip without DSN.

- [ ] **Step 11: Orchestrator commits**

```powershell
git add internal/adapters/fsstore internal/adapters/postgres internal/exchange cmd/brain/session_provenance_test.go
git commit -m "feat(engine): persist provenance attribution"
```

---

### Task 2: MCP write surface and legacy aliases

**Files:**
- Modify: `internal/mcpserver/tools.go`
- Modify: `internal/mcpserver/profile.go`
- Modify: `cmd/brain/mcp.go:449-645`
- Test: `internal/mcpserver/server_test.go`, `similar_write_test.go`, `surface_test.go`,
  `profile_test.go` (only cases you add)
- Test: `cmd/brain/provenance_test.go`

**Interfaces:**
- Consumes: `domain.Provenance` fields (Task 0).
- Produces:
  - `mcpserver.NoteInput`, `DecisionInput`, `AttemptInput`, `HandoffInput` gain
    `SessionID string` and `Harness string`.
  - `mcpBackend.writeProvenance(session, harness string) (domain.Provenance, error)`.

- [ ] **Step 1: Write the failing MCP tests**

Add one test per native write tool asserting `INVALID_ARGUMENTS` when `session_id` or `harness`
is missing, and a success case with both. For `brain_note`, also assert
`{"action":"suggest_topic","title":"x"}` still succeeds without the pair. Use the existing fake
backend and `toolCall` helper.

Add a profile test: `mem_save` with `content` but no `session_id` is refused; with
`session_id:"s1"` it succeeds and the fake backend sees harness `engram`.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/mcpserver -run 'Attribution|Session' -count=1`
Expected: FAIL — unknown arguments / no refusal.

- [ ] **Step 3: Extend the inputs and schemas**

Add the two fields to the four input structs. Add `"session_id"` and `"harness"` properties
(`stringProp` with the spec descriptions) to the four tool schemas. Add them to the required list
of `brain_decision`, `brain_attempt`, `brain_handoff`. For `brain_note`, keep them optional in the
schema and enforce only in the `record` branch.

Add a shared helper in `tools.go`:

```go
func requireAttribution(sessionID, harness string) error {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(harness) == "" {
		return refusalInvalid("session_id and harness are required: pass the values printed by the session-start context (or the parent session's values)")
	}
	return nil
}
```

Call it in the four handlers before `writeTarget`/`backend.*`; decode the two arguments into each
handler's args struct and pass them into the input.

- [ ] **Step 4: Stamp provenance in the backend**

In `cmd/brain/mcp.go` replace `writeProvenance()` with:

```go
func (b mcpBackend) writeProvenance(session, harness string) (domain.Provenance, error) {
	if strings.TrimSpace(session) == "" || strings.TrimSpace(harness) == "" {
		return domain.Provenance{}, domain.NewValidationError("provenance", "session and harness are required for agent writes")
	}
	return domain.Provenance{
		Origin: domain.OriginAgent, Reviewed: !b.quarantineAgent,
		Session: session, Harness: harness,
	}, nil
}
```

Update the four record methods (`Note`, `Decision`, `Attempt`, `Handoff`) to call it and return the
error. Leave `brain_state`/`brain_idea` call sites using a provenance without the pair (add a
short comment that they are out of scope).

- [ ] **Step 5: Map legacy aliases**

In `internal/mcpserver/profile.go`, `saveAlias` reads `session_id` with `a.text("session_id")`, sets
`native.set("session_id", session)` and `native.set("harness", "engram")`, and stops listing
`session_id` as unsupported. Apply the same mapping to `mem_update`, `mem_session_summary`,
`mem_session_finalize`, `mem_capture_passive` and `mem_session_end`; harness is `engram` for all
profile aliases. `mem_session_end` with an empty summary stays a no-op and does not require the
pair. Remove the "dropped sessions" notes from the schema descriptions and update the
compatibility note.

- [ ] **Step 6: Run the touched packages**

Run: `go test ./internal/mcpserver ./cmd/brain -run 'MCP|Provenance|Session|Attribution|Profile' -count=1`
Expected: PASS.

- [ ] **Step 7: Orchestrator commits**

```powershell
git add internal/mcpserver cmd/brain/mcp.go cmd/brain/provenance_test.go
git commit -m "feat(mcp): require session attribution on agent writes"
```

---

### Task 3: CLI `--session` and `--harness` flags

**Files:**
- Modify: `cmd/brain/main.go` (`runNote`, `runDecision`, `runAttempt`, `runHandoff`)
- Create: `cmd/brain/attribution.go`
- Modify: `cmd/brain/completion.go`
- Test: `cmd/brain/session_attribution_cli_test.go` (new)

**Interfaces:**
- Consumes: `domain.Provenance` (Task 0), `config.Security.QuarantineAgent`.
- Produces:
  - `agentProvenanceFromFlags(session, harness string, quarantine bool) (domain.Provenance, bool, error)`
    in `cmd/brain/attribution.go`.
  - Four commands accept the flags and pass the provenance into `app.*Input.Provenance`.

- [ ] **Step 1: Write the failing CLI test**

Create `cmd/brain/session_attribution_cli_test.go` using `runForTest` and a temp config:

```go
func TestCLIAttributionFlags(t *testing.T) {
	// both flags: note file contains origin: agent, session: ses_cli, harness: opencode
	// one flag: exit 2 and stderr mentions both flags
	// no flags: note file keeps origin: human and no session
}
```

Create the project with `brain init` / `project set` as the neighboring CLI tests do. Read the
note file from `<data>/projects/<id>/notes/*.md`.

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./cmd/brain -run TestCLIAttributionFlags -count=1`
Expected: FAIL — unknown flags.

- [ ] **Step 3: Implement the helper and wire the flags**

`cmd/brain/attribution.go`:

```go
func agentProvenanceFromFlags(session, harness string, quarantine bool) (domain.Provenance, bool, error) {
	session = strings.TrimSpace(session)
	harness = strings.TrimSpace(harness)
	if session == "" && harness == "" {
		return domain.Provenance{}, false, nil
	}
	if session == "" || harness == "" {
		return domain.Provenance{}, false, errors.New("pass both --session and --harness")
	}
	return domain.Provenance{
		Origin: domain.OriginAgent, Reviewed: !quarantine, Session: session, Harness: harness,
	}, true, nil
}
```

Add `session := fs.String("session", "", ...)` and `harness := fs.String("harness", "", ...)` to
the four write commands. After `loadRequiredConfig`, call the helper with
`cfg.Security.QuarantineAgent`; on error print the message and return 2; on ok set
`Provenance: prov` in the app input. Do not change the no-flag path.

- [ ] **Step 4: Update completion**

In `cmd/brain/completion.go` add `valueFlag("session")` and `valueFlag("harness")` to the four
`cmdLeaf` entries.

- [ ] **Step 5: Run the tests**

Run: `go test ./cmd/brain -run 'TestCLIAttributionFlags|TestMain' -count=1`
Expected: PASS.

- [ ] **Step 6: Orchestrator commits**

```powershell
git add cmd/brain/attribution.go cmd/brain/session_attribution_cli_test.go cmd/brain/main.go cmd/brain/completion.go
git commit -m "feat(cli): accept session attribution on agent writes"
```

---

### Task 4: Session hooks, Codex checkpoint, OpenCode plugin

**Files:**
- Modify: `cmd/brain/session.go`
- Modify: `cmd/brain/codexsession.go`
- Test: `cmd/brain/session_test.go`, `cmd/brain/codexsession_test.go`,
  `cmd/brain/session_ideas_test.go` (only assertions you add)
- Modify: `integrations/opencode/brain-handoff.js`
- Test: `integrations/opencode/brain-handoff.test.mjs`

**Interfaces:**
- Consumes: `AutoCaptureProvenance(session, harness)` (Task 0).
- Produces:
  - `sessionAttributionBlock(hook, sessionID string) string`.
  - Start context includes the block for Claude Code, Codex and OpenCode, including the
    workspace-overview and unregistered-directory paths.
  - Codex checkpoint flush uses `checkpoint.SessionID`.

- [ ] **Step 1: Write the failing hook tests**

In `cmd/brain/session_test.go`, add cases:

- `session start --hook claude` with `{"session_id":"s1","cwd":...}` prints the attribution block
  containing `session_id="s1"` and `harness="claude"`.
- The same for `--hook codex`.
- `session start --hook opencode` with the JSON payload prints the same.
- A cwd that is not a registered project prints only the attribution block (no project context)
  when a session id is present.
- `session end --hook codex` for a checkpoint written by session `old` and flushed at a start
  with session `new` stamps the handoff with `old` (`codexsession_test.go`).

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./cmd/brain -run 'SessionAttribution|CodexCheckpoint' -count=1`
Expected: FAIL — no block / wrong session.

- [ ] **Step 3: Implement the block and append it**

In `cmd/brain/session.go`:

```go
func sessionAttributionBlock(hook, sessionID string) string {
	if strings.TrimSpace(hook) == "" || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	return fmt.Sprintf("## Session attribution\nMCP: pass session_id=%q and harness=%q to brain_note, brain_decision, brain_attempt and brain_handoff (required).\nCLI: add --session %q --harness %q to brain note, brain decision, brain attempt and brain handoff.",
		sessionID, hook, sessionID, hook)
}
```

Append it (with a blank line) in `sessionContext`, in the workspace-overview branch of
`sessionStart`, and in the `errNotRegistered` branch when `opts.hook != ""` and the session id is
known. Keep manual runs (no hook) unchanged.

- [ ] **Step 4: Fix the Codex checkpoint attribution**

In `flushCheckpoint`, after `flush := opts`, set
`flush.input.SessionID = checkpoint.SessionID` when it is non-empty. Do not change the cwd/message
logic.

- [ ] **Step 5: Send the session id from the OpenCode plugin**

In `integrations/opencode/brain-handoff.js`, `runBrainStart` gains the session id parameter and a
writable stdin: `stdio: ["pipe","pipe","ignore"]`, then
`child.stdin.end(JSON.stringify({ session_id: sessionID, cwd: directory, hook_event_name: "SessionStart", source: "startup" }))`.
Pass the id from `onSystemContext` (`event.sessionID`) through `getStartContext`. Update the
plugin tests to assert the payload and the `stdio` shape; keep all failures swallowed.

- [ ] **Step 6: Run the tests**

Run: `go test ./cmd/brain -run 'Session|Codex' -count=1`
Run: `npm test` in `integrations/opencode`
Expected: PASS.

- [ ] **Step 7: Orchestrator commits**

```powershell
git add cmd/brain/session.go cmd/brain/codexsession.go cmd/brain/session_test.go cmd/brain/codexsession_test.go integrations/opencode
git commit -m "feat(hooks): inject and record session attribution"
```

---

### Task 5: Read-back — record detail, local API, OpenAPI

**Files:**
- Modify: `internal/mcpserver/records.go`
- Modify: `cmd/brain/record.go` (`toRecordDetail`, `printRecordDetail`)
- Modify: `cmd/brain/links.go` (`toRecordDetailWithLinks`)
- Modify: `internal/adapters/localapi/memory.go`
- Modify: `internal/adapters/localapi/openapi.json`
- Modify: `internal/agentcontrol/memory.go` (`provenanceView`)
- Test: `cmd/brain/record_test.go`, `internal/adapters/localapi/memory_test.go`,
  `internal/mcpserver/records_test.go`

**Interfaces:**
- Consumes: `app.Record.Provenance()`, `domain.Provenance` (Task 0).
- Produces:
  - `mcpserver.RecordDetail.Provenance domain.Provenance` (`json:"provenance"`).
  - `localapi.ProvenanceView` fields `Session`, `Harness`, `LastSession`, `LastHarness`
    (`json:"session"`, `"harness"`, `"lastSession"`, `"lastHarness"`).

- [ ] **Step 1: Write the failing read-back tests**

- `cmd/brain/record_test.go`: create a note with attribution, run `record show <id>`, assert the
  output contains `session:`, `harness:`, `last_session:` when set; `record show --json` contains
  `"provenance"` with all four fields.
- `internal/adapters/localapi/memory_test.go`: detail view carries the fields; the OpenAPI schema
  test finds them.
- `internal/mcpserver/records_test.go`: detail JSON contains the provenance block.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./cmd/brain ./internal/mcpserver ./internal/adapters/localapi -run 'Provenance|RecordDetail' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the detail and view fields**

- `RecordDetail` gains `Provenance domain.Provenance`.
- `toRecordDetail` sets `detail.Provenance = record.Provenance().Normalized()`.
- `printRecordDetail` prints `origin`, `reviewed` (yes/no), `trust`, `session`, `harness`,
  `last_session`, `last_harness` via the existing helpers.
- `ProvenanceView` gains the four fields; `provenanceView` fills them from the stored struct.
- Update `openapi.json` schema for `ProvenanceView` (additive properties), then run the localapi
  contract test; update `testdata/localapi-v1.operations` only if the test reports a route change
  (it should not).

- [ ] **Step 4: Run the tests**

Run: `go test ./cmd/brain ./internal/mcpserver ./internal/adapters/localapi ./internal/agentcontrol -count=1`
Expected: PASS.

- [ ] **Step 5: Orchestrator commits**

```powershell
git add internal/mcpserver/records.go internal/mcpserver/records_test.go internal/adapters/localapi internal/agentcontrol/memory.go cmd/brain/record.go cmd/brain/links.go cmd/brain/record_test.go
git commit -m "feat(read): expose session attribution on records"
```

---

### Task 6: Topic upserts keep creator and update last writer

**Files:**
- Modify: `internal/app/topic_write.go` (`prepareTopicNote`, `prepareTopicDecision`,
  `prepareTopicAttempt`, `prepareTopicHandoff`)
- Modify: `internal/adapters/fsstore/topic.go` (merge the incoming last pair into the stored
  provenance in the four replace paths)
- Test: `internal/app/topic_upsert_test.go` (or the existing topic test file)

**Interfaces:**
- Consumes: `domain.Provenance.LastSession`, `LastHarness` (Task 0).
- Produces: on a content-changing topic upsert, `next.Provenance.LastSession = input.Provenance.Session`
  and `next.Provenance.LastHarness = input.Provenance.Harness`; creator fields and origin/trust stay.

- [ ] **Step 1: Write the failing topic test**

Create a topic note with provenance `{OriginAgent, Session:"ses_a", Harness:"opencode"}`, then
upsert the same `topic_key` with `{OriginAgent, Session:"ses_b", Harness:"claude"}`. Assert the
stored record keeps `Session=="ses_a"`, sets `LastSession=="ses_b"`, `LastHarness=="claude"`.
Repeat the upsert with a human zero provenance and assert `LastSession`/`LastHarness` become empty
while the creator pair stays. Add one analogous case for a decision (the other two follow the same
helper pattern).

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/app -run TestTopicAttribution -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement the last-writer stamp**

In each `prepareTopic*` function, after the body is replaced and before `History` is built, add:

```go
next.Provenance.LastSession = input.Provenance.Session
next.Provenance.LastHarness = input.Provenance.Harness
```

Do not touch `Already` (no content change) or `next.Provenance.Origin/Reviewed/Trust/Session/
Harness`.

- [ ] **Step 4: Run the tests**

Run: `go test ./internal/app -run 'Topic' -count=1`
Expected: PASS.

- [ ] **Step 5: Orchestrator commits**

```powershell
git add internal/app/topic_write.go internal/app/topic_write_test.go
git commit -m "feat(topic): track the last writer of a topic record"
```

---

### Task 7: Server create passthrough

**Files:**
- Modify: `internal/adapters/httpapi/handlers_knowledge.go` (four request structs and create handlers)
- Modify: `internal/adapters/httpclient/store.go` (four Append methods)
- Test: `internal/adapters/httpapi/*_test.go`, `internal/adapters/httpclient/httpclient_test.go`
- Modify: `docs/security.md`

**Interfaces:**
- Consumes: `domain.Provenance` (Task 0) and the Postgres columns (Task 1).
- Produces: optional `provenance` object on the four create request bodies; absent means
  human/reviewed/verified; `httpclient` sends the record's provenance.

- [ ] **Step 1: Write the failing server tests**

Add an HTTP API test that posts a note with
`provenance: {origin:"agent", reviewed:true, trust:"stated", session:"ses_srv", harness:"opencode"}`
and asserts the created record returns it. Add a case without `provenance` and assert
human/reviewed/verified. Add an invalid case (session over 256 bytes) and assert 400. Repeat at
least for a decision; the other two handlers share the helper.

Add an `httpclient` test that `AppendNote` sends the provenance fields.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/adapters/httpapi ./internal/adapters/httpclient -run 'Provenance|Attribution' -count=1`
Expected: FAIL — provenance dropped.

- [ ] **Step 3: Add the request field and helper**

In each of `noteRequest`, `decisionRequest`, `attemptRequest`, `handoffRequest` add:

```go
Provenance *domain.Provenance `json:"provenance,omitempty"`
```

Add a helper in the same file:

```go
func requestProvenance(p *domain.Provenance) (domain.Provenance, error) {
	if p == nil {
		return domain.Provenance{}.Normalized(), nil
	}
	prov := p.Normalized()
	if err := prov.Validate(); err != nil {
		return domain.Provenance{}, err
	}
	return prov, nil
}
```

Use it in the four create handlers before constructing the record; on error call
`a.writeError`. Leave the update handlers unchanged (they keep the stored provenance).

- [ ] **Step 4: Send provenance from the client**

In `httpclient/store.go`, add `Provenance *domain.Provenance` to the request structs and set it
from `note.Provenance` / `decision.Provenance` / `attempt.Provenance` / `handoff.Provenance` in
the four `Append*` methods. Only send it when the struct has any attribution field, so an
ordinary human client keeps the current body shape (helper `provenanceForRequest`).

- [ ] **Step 5: Document the authorization decision**

Add a short paragraph to `docs/security.md`: in server mode a client with project write access may
set a record's provenance (origin/reviewed/trust/session/harness); values are validated, and this
matches the local model where the writer chooses its own provenance.

- [ ] **Step 6: Run the tests**

Run: `go test ./internal/adapters/httpapi ./internal/adapters/httpclient -count=1`
Expected: PASS.

- [ ] **Step 7: Orchestrator commits**

```powershell
git add internal/adapters/httpapi/handlers_knowledge.go internal/adapters/httpapi/*_test.go internal/adapters/httpclient/store.go internal/adapters/httpclient/httpclient_test.go docs/security.md
git commit -m "feat(server): persist client provenance on record creation"
```

---

### Task 8: Docs and templates

**Files:**
- Modify: `docs/mcp.md`
- Modify: `docs/cli.md`
- Modify: `docs/quickstart.md`
- Modify: `docs/ARCHITECTURE.md`
- Modify: `docs/install.md`
- Modify: `templates/AGENTS.md`
- Do **not** touch `docs/localapi-v1.md` (Task 5) or `docs/security.md` (Task 7).

**Interfaces:**
- Consumes: the final names and messages from Tasks 0–7 (read the code, not this plan, for exact
  output).
- Produces: user-facing documentation of the new fields, required MCP arguments, CLI flags, hook
  behavior and the server passthrough.

- [ ] **Step 1: Update `docs/mcp.md`**

Add `session_id`/`harness` to the four tool rows, document the refusal and the exact values from
the session-start block, update the legacy `mem_save` mapping (`session_id` is now required,
harness `engram`), and add one JSON example of a refusal. Keep the existing table style.

- [ ] **Step 2: Update `docs/cli.md`**

Document `--session`/`--harness` on `brain note`, `brain decision`, `brain attempt` and
`brain handoff`: both-or-neither, agent provenance when both are present, human unchanged.

- [ ] **Step 3: Update `docs/quickstart.md` and `docs/ARCHITECTURE.md`**

Add the frontmatter example with `session`, `harness`, `last_session`, `last_harness`, and a
sentence that old records without them stay valid. Keep the docs-change rules from AGENTS.md
(no duplication of the command list).

- [ ] **Step 4: Update `docs/install.md`**

Explain what the session hooks record, that the start context prints the exact pair, and how to
resume a session (`opencode --session <id>`, `claude --resume <id>`, `codex resume <id>`).

- [ ] **Step 5: Update `templates/AGENTS.md`**

Add one line to the working agreement: agent writers pass the session-start attribution values to
MCP writes or use the CLI flags; records without a session are human/legacy.

- [ ] **Step 6: Check the docs**

Run: `git diff --check`
Expected: no whitespace errors. Run any docs link check the repo already provides; if none, skip.

- [ ] **Step 7: Orchestrator commits**

```powershell
git add docs/mcp.md docs/cli.md docs/quickstart.md docs/ARCHITECTURE.md docs/install.md templates/AGENTS.md
git commit -m "docs: document session attribution"
```

---

### Task 9: Documentation site (sibling repository, after the engine branch is green)

**Files (repository `C:\0project\lv24-brain\lv24-brain-docs`):**
- Modify: `docs/mcp/index.md`, `docs/ru/mcp/index.md`, `docs/zh/mcp/index.md`
- Modify: `docs/knowledge/index.md`, `docs/ru/knowledge/index.md`, `docs/zh/knowledge/index.md`
- Modify: `docs/install/index.md`, `docs/ru/install/index.md`, `docs/zh/install/index.md`
- Modify: `docs/reference/cli/index.md`, `docs/ru/reference/cli/index.md`,
  `docs/zh/reference/cli/index.md`

**Interfaces:**
- Consumes: the final engine docs from Task 8.
- Produces: the same commands and field names on all three language pages.

- [ ] **Step 1: Mirror the engine docs**

Copy the attribution sections into all three languages with identical commands, argument names
and field names. Translate prose only.

- [ ] **Step 2: Run the site checks**

Run: `npm test`, `npm run lint`, `npm run docs:build`.
Expected: all pass.

- [ ] **Step 3: No deploy**

Deploy happens with the 0.29 release, not in this task. Report the branch and the check output.

---

## Integration and Review Gates

- **Wave 0:** Task 0 alone; the orchestrator runs its step 7 before starting any other task.
- **Wave 1 (parallel, disjoint files):** Tasks 1, 2, 3, 4, 5, 6, 7, 8.
- **Wave 2 (parallel, read-only):** one reviewer per implemented task, using its task text, the
  spec and the file list; the reviewer re-runs the task's own test command and reports severity
  (Blocker / Important / Minor / Info).
- **Wave 3:** the same implementer applies its reviewer's fixes; the orchestrator re-runs the
  task's tests, then the full `go test ./...`, `go vet ./...`, `gofmt -l .` and the plugin tests.
- **Wave 4:** Task 9 (docs site) after the engine branch is green.

The orchestrator commits after each reviewed task; implementers never commit. The orchestrator
also runs the final whole-branch review and the DSN-gated Postgres suite when a test database is
available.
