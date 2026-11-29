# Session and harness attribution for agent-written records — design

- Date: 2026-11-29
- Status: **approved by the owner 2026-11-29** (answers to Q1–Q4 in §11; swarm execution
  ordered: parent orchestrates, sub-agents write code)
- Scope: engine 0.29, local/git and server modes
- Inputs: owner request 2026-11-29 ("session id and harness must be mandatory on saved
  conclusions, so an agent can open the session and read the context"); builder-check findings
  incorporated below.

## 1. Intent

Agent-written conclusions (notes, decisions, attempts, handoffs) carry `origin`, `reviewed` and
`trust`, but not which harness or session produced them. The session hooks already receive both
values (`session_id` on stdin, harness as `--hook claude|codex|opencode`) and drop them into
`<data>/index/hooks.log`. As a result a later agent cannot tell which session a conclusion came
from and cannot reopen that session to recover its context.

The change stores `harness` + `session` on every agent-written record, fills them automatically
where the engine already knows them, and makes them **required** on the native MCP write tools.

## 2. Goals, non-goals, anti-goals

Goals

- G1. Every MCP-written note/decision/attempt/handoff carries `harness` and `session`.
- G2. Session-end capture (handoff and `Decision:` lines) stamps the same values automatically.
- G3. `brain session start` tells the agent the exact `session_id`/`harness` values to pass.
- G4. The CLI write commands accept the same pair through additive flags, so the documented
  agent CLI path can attribute its writes without breaking human use.
- G5. The values survive every storage path: frontmatter, `brain record show` (text and JSON),
  MCP record detail, local API, server create endpoints, Postgres and exchange bundles.
- G6. Topic records keep the creator pair and the last-writer pair.
- G7. Old records without the fields read, search and render exactly as before.

Non-goals

- Storing transcripts, message bodies or any session content. Only the opaque session id and the
  harness name.
- Backfilling existing records; their session is unknown and must stay unknown.
- A new `brain session resume` command; agents use the native harness command (`opencode
  --session <id>`, `claude --resume <id>`, `codex resume <id>`).
- Requiring attribution from the owner's manual CLI writes or from imports/connectors. CLI
  writes become agent-origin only when both flags are passed.
- Desktop UI work (the local API gains the fields additively; the desktop may show them later).
- A machine-id field. Session ids are machine-local; see §10.
- Attribution for `brain_state` and `brain_idea`; they keep their current provenance and are
  documented as out of scope.

Anti-goals (a failure even if it "works")

- Inventing a placeholder (`session: unknown`, a generated uuid) to satisfy the requirement.
- A write that silently loses attribution because a field was dropped by an intermediate layer.
- An old client breaking on read, or an old record becoming invalid.
- Storing prompt text or transcript paths in curated records.

## 3. Current state (evidence)

| Place | What happens today |
|---|---|
| `cmd/brain/session.go:43-51` | `hookInput` parses `session_id`; the harness is the `--hook` flag. |
| `cmd/brain/session.go:130-151` | Both are written only to `index/hooks.log` (`Host`, `Session`). |
| `cmd/brain/session.go:332-387` | The automatic handoff is written with `a.AutoCaptureProvenance()` (origin/trust only). |
| `cmd/brain/session.go:425-443` | Captured `Decision:` lines get the same provenance, no session. |
| `internal/domain/provenance.go:83-87` | `Provenance` has only `Origin`, `Reviewed`, `Trust`. |
| `internal/domain/knowledge.go:19-31,85-87` | A record `source` can hold a session, but validation also requires an item/proposal/URL; MCP maps only `externalId` (`cmd/brain/mcp.go:574-583`). |
| `cmd/brain/mcp.go:449-455` | `writeProvenance()` returns origin/reviewed only. |
| `internal/mcpserver/tools.go:845-957` | `brain_note` has no session/harness arguments; the same for decision/attempt/handoff. |
| `internal/mcpserver/server.go:168-170` | `initialize` ignores `clientInfo`, so the harness is not derivable there. |
| `cmd/brain/main.go:1313-1385` | CLI writes pass a zero provenance (human); no session/harness flags. |
| `cmd/brain/session.go:290-291`, `templates/AGENTS.md:9-11` | The documented agent path is the CLI, not MCP. |
| `internal/app/topic_write.go:38`, `internal/adapters/fsstore/topic.go:88` | Topic upserts keep the stored (creator) provenance. |
| `cmd/brain/codexsession.go:109-114` | A flushed Codex checkpoint uses the new session's options, not the checkpoint session. |
| `cmd/brain/session.go:230-232` | An unregistered cwd produces no session-start context at all. |
| `internal/adapters/httpapi/handlers_knowledge.go:87-94,221,349,471` | Server create endpoints hardcode human provenance. |
| `internal/domain/idea.go:115` | Ideas already carry `source {type, id, harness}` — the naming precedent. |

A session id is available to shell commands from OpenCode (`OPENCODE_SESSION_ID`, checked
2026-11-29), but an MCP server is a separate long-lived process and cannot be trusted to see the
current session's environment.

## 4. Approaches

### 4.1 Where the values live

| | (a) extend `Provenance` | (b) new `SessionRef` field | (c) reuse `SourceRef.session` |
|---|---|---|---|
| Uniform across 4 record kinds | yes, already embedded | needs a field on each struct | only `source` |
| Frontmatter/JSON plumbing | one struct, one renderer | new renderer + parsers per kind | needs relaxing `SourceRef.Validate` |
| Semantic clarity | provenance = who wrote it, including session | explicit | `source` means external origin, not authoring session |
| Compatibility | additive | additive | breaks the "source must name an item" invariant |
| Verdict | **chosen** | workable but duplicates plumbing | rejected |

`source.session` keeps its current meaning: the session an *imported* record came from
(`docs/import-engram.md`). `provenance.session` is the session that *created* the record;
`provenance.lastSession` is the session that wrote its current body.

### 4.2 How MCP writes get the values

| | (a) explicit arguments + session-start injection | (b) env + `clientInfo` auto-detection | (c) session marker file read by MCP |
|---|---|---|---|
| Guarantee | deterministic; the agent copies exact values | fails when the MCP process predates the session | deterministic per project, but concurrent sessions can be mis-attributed |
| Agent burden | two extra arguments per write | none | none |
| Works for subagents | if the parent's context is inherited; otherwise explicit | no | yes |
| Complexity | small: schema + handler + context block | medium: env parsing, initialize plumbing | medium: new state files + TTL + concurrency rules |
| Verdict | **chosen** | rejected as the primary source | rejected for now |

### 4.3 Enforcement point

- **Chosen: the MCP surface.** Native write tools refuse a write without both values; the session
  hook fills them automatically; the CLI accepts them additively. Domain validation only validates
  values that are present, so imports, exchange replay and tests do not need to fabricate a
  session.
- Rejected: requiring them in `Provenance.Validate()` for every `origin: agent` record — imports
  and legacy fixtures are legitimately agent-origin without a session, and this would break many
  existing paths and tests.
- Rejected: best-effort for MCP (owner chose a hard requirement).

## 5. Design

### 5.1 Data model

`domain.Provenance` gains four optional fields:

```go
type Provenance struct {
    Origin   Origin `json:"origin,omitempty"`
    Reviewed bool   `json:"reviewed,omitempty"`
    Trust    Trust  `json:"trust,omitempty"`
    // Session is the session that created the record, as reported by the
    // harness. Optional on read; required on agent writes at the MCP surface.
    Session string `json:"session,omitempty"`
    // Harness is the agent harness that created the record, for example
    // opencode, claude or codex.
    Harness string `json:"harness,omitempty"`
    // LastSession and LastHarness name the writer of the current body after a
    // topic upsert. Empty means the last write was human or predates 0.29.
    LastSession string `json:"lastSession,omitempty"`
    LastHarness string `json:"lastHarness,omitempty"`
}
```

Validation (`Provenance.Validate`): each present value is trimmed, contains no control
characters, `Session`/`LastSession` ≤ 256 bytes, `Harness`/`LastHarness` ≤ 64 bytes, all valid
UTF-8. Empty is valid for reads, imports and human writes. `Normalized()` does not invent values.
`ReviewedState`, `Quarantined` and review writes copy all four fields unchanged.

### 5.2 Storage

- `internal/adapters/fsstore/records.go` — `provenanceFrontmatter` gains `session`, `harness`,
  `last_session`, `last_harness`, serialized only when non-empty;
  `provenanceToFrontmatter` / `provenanceFromFrontmatter` map both directions. Review
  (`provenance_edit.go`) re-renders from the parsed struct, so it keeps the fields.
- `internal/adapters/postgres/migrations/0011_record_attribution.sql` — `session`, `harness`,
  `last_session`, `last_harness`, all `text not null default ''`, on `notes`, `decisions`,
  `attempts`, `handoffs`; bump `postgres.SchemaVersion`. Update the column lists, scans and
  inserts in `notes.go`, `decisions.go`, `attempts.go`, `handoffs.go`. Never edit 0010.
- Exchange bundles embed `domain.Provenance`, so the fields travel without a schema change; add
  a round-trip assertion.

### 5.3 MCP surface

`internal/mcpserver` inputs gain `SessionID string` and `Harness string`.

| Tool | Schema | Runtime |
|---|---|---|
| `brain_note` | optional (needed for `action=suggest_topic`) | `action=record` refuses without both |
| `brain_decision` | required | refuses without both |
| `brain_attempt` | required | refuses without both |
| `brain_handoff` | required | refuses without both |

Refusal is `INVALID_ARGUMENTS` with a message naming both fields and the fix: read the
`session_id`/`harness` values from the session-start context (or use the parent session's pair).
A blank or whitespace value counts as missing. `cmd/brain/mcp.go` passes both into
`writeProvenance(session, harness)` and then into `app.*Input.Provenance`; the backend also
rejects a missing pair as defence in depth.

Only these four record tools are in scope. `brain_state` and `brain_idea` share
`writeProvenance()` today; they keep their current provenance (origin/reviewed, no session) and
are explicitly documented as unattributed. Ideas already carry their own
`source {type, id, harness}`, which this change does not touch.

Legacy Engram aliases (`internal/mcpserver/profile.go`): every writing alias — `mem_save`,
`mem_update`, `mem_capture_passive`, `mem_session_summary`, `mem_session_finalize`,
`mem_session_end` — maps its `session_id` argument to `Session` and sets `Harness` to the alias
family (`engram`); `session_id` stops being listed as dropped. A legacy client that omits
`session_id` is refused with the same actionable error (owner decision Q4). Aliases that write
nothing stay exempt: `mem_session_end` with an empty summary and a `mem_session_finalize` replay
of an existing handoff do not require the pair. This is a documented compatibility change in the
profile contract (§7).

### 5.4 Session hooks and the OpenCode plugin

- `cmd/brain/session.go`, `sessionContext` and the workspace-overview branch append a short block
  when both values are known:

  ```text
  ## Session attribution
  MCP: pass session_id="<id>" and harness="<hook>" to brain_note, brain_decision, brain_attempt and brain_handoff (required).
  CLI: add --session "<id>" --harness "<hook>" to brain note, brain decision, brain attempt and brain handoff.
  ```

- `AutoCaptureProvenance` takes `(session, harness)`; `sessionEnd` passes
  `opts.input.SessionID` and `opts.hook` to the handoff and to `captureDecisions`.
- Codex checkpoint replay: `flushCheckpoint` currently ignores `checkpoint.SessionID` and runs
  with the new session's options (`cmd/brain/codexsession.go:109-114`). Set
  `flush.input.SessionID = checkpoint.SessionID` so a handoff flushed at the next session start
  is attributed to the session that produced it, not the one that happened to flush it. Add a test
  with two different session ids.
- Unregistered directory: `sessionStart` returns silently for `errNotRegistered`
  (`cmd/brain/session.go:230-232`). When a hook supplies a session id but the cwd belongs to no
  project, print the attribution block alone (no project context), so an agent that writes later
  with an explicit `project=` selector still has the values. Manual runs with no hook stay silent.
- A hook run without a session id (manual `brain session end --hook ...`) still writes the record
  with the harness and an empty session: hook capture is automation and must not be lost. Real
  Claude Code, Codex and OpenCode runs always pass an id.
- `integrations/opencode/brain-handoff.js`: `runBrainStart` writes a JSON stdin payload
  (`session_id`, `cwd`, `hook_event_name: "SessionStart"`, `source`) so the start hook prints the
  attribution block. Update `brain-handoff.test.mjs`; the end path already sends `session_id`.
- Claude Code and Codex already send `session_id` to both hooks; no installer change.

### 5.5 CLI writes (owner decision Q1)

- `cmd/brain/main.go` adds `--session` and `--harness` to `note`, `decision`, `attempt` and
  `handoff`. Rules:
  - both absent/blank → current behavior: zero provenance, human;
  - both present → provenance `OriginAgent`, `Reviewed: !security.quarantine_agent`,
    `Trust` default (verified), `Session`, `Harness`;
  - exactly one present → exit 2 with "pass both --session and --harness".
- The values flow through `app.*Input.Provenance`; no new app API is needed.
- `cmd/brain/completion.go` lists the new flags; `docs/cli.md` documents them.
- The session-start block (§5.4) and `templates/AGENTS.md` tell agents to pass them.

### 5.6 Topic upserts (owner decision Q2)

`brain_note(topic_key=…)` and the equivalents update a record in place: `next := existing`, and
`fsstore.replaceNote` re-renders `current.Provenance` (`internal/app/topic_write.go:38`,
`internal/adapters/fsstore/topic.go:88`).

- The creator pair (`session`, `harness`) and `origin/reviewed/trust` stay unchanged.
- On a content-changing topic upsert (not the `Already` path), set
  `next.Provenance.LastSession`/`LastHarness` from the writer's provenance. A human write sets
  both to empty, which truthfully records that the last body was human.
- The fsstore replace path re-renders the stored provenance, so it merges the incoming last pair
  into `current.Provenance` (creator fields from disk, `LastSession`/`LastHarness` from the
  upsert) before rendering. App-only stamping does not reach disk.
- `HistoryEntry` keeps `At` + `Body`; previous bodies carry no attribution (documented).
- Applies to notes, decisions, attempts and handoffs. Non-topic edits (`brain record edit`) keep
  provenance as today and do not update the last pair.
- Review writes preserve all four fields.

### 5.7 Reading it back

- `internal/mcpserver.RecordDetail` gains `Provenance domain.Provenance` (`json:"provenance"`),
  populated from `app.Record.Provenance()` in `cmd/brain/record.go`
  (`toRecordDetail`/`toRecordDetailWithLinks`). `printRecordDetail` prints `origin`, `reviewed`,
  `trust`, `session`, `harness`, `last_session`, `last_harness`; `--json` carries the same block.
  The MCP record resource (`renderRecordMarkdown`) prints the same lines.
- `internal/adapters/localapi.ProvenanceView` gains `Session`, `Harness`, `LastSession`,
  `LastHarness`; `provenanceView` fills them. Additive to `localapi-v1`: update `openapi.json`,
  the operations fixture if the contract test needs it, and `docs/localapi-v1.md`.
- HTTP API knowledge responses already embed `domain.Provenance`, so they gain the fields
  automatically.

### 5.8 Server mode passthrough (owner decision Q3)

The server create endpoints currently hardcode `domain.Provenance{}.Normalized()`
(`internal/adapters/httpapi/handlers_knowledge.go:87-94,221,349,471`). The change adds full
passthrough:

- `noteRequest`, `decisionRequest`, `attemptRequest`, `handoffRequest` gain an optional
  `provenance` object (pointer so an absent value keeps the current human default).
- The handler validates it (`Validate`), normalizes it, and stores it on the created record.
  An absent object means human/reviewed/verified exactly as today.
- `httpclient.ApplyNote/AppendDecision/...` send `record.Provenance` in the request body, so the
  MCP server against a server store keeps `session`/`harness`.
- Authorization: the existing project write level (`requireProject(..., levelWrite)`) is the only
  gate. A client that may write a project may set its provenance; this matches the local model
  where the same process chooses origin/trust. Documented in `docs/security.md` and the server
  API docs. Update endpoints keep the stored provenance (they do not accept a new one).
- Postgres columns from §5.2 make the values survive server reads and exchange imports.

## 6. Flows

1. **Session start** — harness hook → `brain session start --hook X` reads `session_id` →
   context includes the attribution block → the agent knows the exact pair.
2. **Agent MCP write** — `brain_note(session_id=…, harness=…, …)` → handler validates → backend
   stamps `Provenance{OriginAgent, Session, Harness}` → fsstore frontmatter/Postgres columns.
3. **Agent CLI write** — `brain note --session … --harness …` → agent provenance with the pair;
   without the flags the write stays human.
4. **Topic evolution** — the creator pair stays; `lastSession`/`lastHarness` become the writer.
5. **Session end** — hook reads `last_assistant_message` + `session_id` → captured decisions and
   the automatic handoff carry the pair without any agent action.
6. **Later read** — `brain record show <id>` / `brain_record get` / local API → attribution
   includes session+harness → `opencode --session <id>`, `claude --resume <id>` or
   `codex resume <id>` recovers the context on the machine that hosted it.

## 7. Compatibility

- Reads: absent fields stay empty; no record becomes invalid.
- Writes: human CLI without flags, imports, connectors and exchange keep working without a
  session.
- MCP: native agent writes now require two arguments — an intentional breaking change at the
  agent surface, announced in release notes and `docs/mcp.md`; the session-start context makes it
  mechanical. Legacy Engram aliases require `session_id` (previously ignored) — documented.
- CLI: new flags are additive; nothing changes for the owner.
- Server API: the optional `provenance` object is additive; old clients keep the human default.
- Event ordering: an agent that writes before the first session-start injection (or a subagent
  without inherited context) must pass the parent's values; the refusal message says so.
- `localapi-v1` stays additive; no route removed or renamed.

## 8. Tests

| Area | Test |
|---|---|
| domain | validation limits/control chars for all four fields; normalization keeps values; old JSON parses |
| fsstore | round-trip all 4 kinds; review preserves; legacy file without fields reads empty; topic upsert writes last pair and keeps creator |
| mcpserver | schema required flags; refusal messages; `brain_note(action=suggest_topic)` still works; profile alias mapping incl. refusal without session_id |
| cmd/brain | session end stamps handoff + captured decision; session start injects the block for claude/codex/opencode; workspace root; unregistered cwd; Codex checkpoint flush uses the checkpoint session; CLI flags both/one/neither |
| mcp backend | `writeProvenance` carries the pair for all 4 writes |
| record show | text + JSON include all four fields |
| localapi | view fields; OpenAPI/schema check green |
| httpapi/httpclient | create with provenance round-trip; absent stays human; invalid provenance refused; update keeps stored provenance |
| exchange | export/import preserves the fields |
| postgres | DSN-gated integration round-trip; migration applies on an existing schema |
| plugin | `brain-handoff.test.mjs` asserts the start stdin payload |

Verification commands: `go test ./...`, `go vet ./...`, `gofmt -l .`, `go test -race ./...`,
`npm test` in `integrations/opencode`, and the DSN-gated Postgres suites.

## 9. Docs and release

- `docs/mcp.md` — tool table, required arguments, refusal example, legacy alias mapping.
- `docs/cli.md` — `--session`/`--harness` on the four write commands.
- `docs/quickstart.md`, `docs/ARCHITECTURE.md` — provenance section and frontmatter example.
- `docs/install.md` — what the session hooks record and what the start block means.
- `docs/localapi-v1.md` + `openapi.json` — new view fields.
- `docs/security.md` — write-level access may set provenance in server mode.
- `templates/AGENTS.md` — agent writers pass the session-start attribution values (MCP args or
  CLI flags).
- Release notes for 0.29 and the docs site (`lv24-brain-docs`, en/ru/zh pages for MCP,
  provenance and hooks) with `npm test`, `npm run lint`, `npm run docs:build` before deploy.

## 10. Risks

| Risk | Mitigation |
|---|---|
| Third-party MCP clients without hooks cannot write until they pass the pair | clear refusal text; explicit args; documented in MCP docs and release notes |
| Subagents do not inherit the parent's session-start context | refusal tells them to use the parent's values; documented in AGENTS template |
| Wrong attribution by copy/paste of a stale pair | values are opaque and tied to a live session; a stale id is detectable (session no longer opens) |
| Session ids are machine-local, records sync | documented limitation; a machine id/transcript path is a possible follow-up, not in this change |
| Server clients can set provenance | write-level access already permits changing records; documented in security docs; values validated |
| Migration risk | forward-only new migration, defaults `''`, integration test on an existing schema |
| Topic upsert clears the last pair on a human edit | documented semantics: the last body was human; the creator pair remains |

## 11. Owner decisions (2026-11-29)

1. **CLI writes** — add optional `--session`/`--harness` to the four CLI write commands; human
   behavior unchanged without them.
2. **Topic upserts** — keep the creator pair and add separate `lastSession`/`lastHarness` fields.
3. **Legacy Engram profile** — strict: a write without `session_id` is refused.
4. **Server mode** — include provenance passthrough in the create endpoints in this change.

No open questions remain.
