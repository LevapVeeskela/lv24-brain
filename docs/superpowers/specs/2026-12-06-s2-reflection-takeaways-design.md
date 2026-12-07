# S2 — Reflection: positive and negative takeaways before a session is recorded — design

- Date: 2026-12-06
- Status: **approved by the owner 2026-12-06** (program decisions Q1–Q10, recommended answers); the open questions at the end of this file proceed on their recommended defaults until the owner says otherwise
- Scope: engine 0.31, local and git modes; server storage is S4 WP5
- Program: `2026-12-06-program-overview-and-audit.md`
- Builds on S1 (session record, event log). Implements CAP-2 of
  `docs/spec-0.27-honest-retrieval.md`.

## 1. Intent

A session ends with a handoff that says what was done. It does not say what worked, what failed
and what should be done differently next time. The owner wants the model that works with the brain
to draw those conclusions before the session is recorded, in a form that is useful twice: as
guidance for the next session, and as labelled data for training a model later (S6).

## 2. Goals, non-goals, anti-goals

Goals

- G1. A new record kind `takeaway` with a polarity (`positive` or `negative`), a trigger, a
  recommendation and evidence.
- G2. The calling agent produces takeaways at session end through one MCP tool; the engine needs
  no model for this path.
- G3. An opt-in background worker produces takeaways for sessions whose agent did not, using a
  configured LLM endpoint.
- G4. Takeaways are proposals until a person or a rule accepts them; nothing is silently trusted.
- G5. Repeats reinforce an existing takeaway instead of creating a duplicate.
- G6. Accepted takeaways reach the next session: a capped block at session start and a layer in
  `brain context`.
- G7. Every takeaway keeps what a dataset builder needs: session, harness, model, polarity,
  evidence links, review verdict, helpfulness counters.

Non-goals

- Fine-tuning itself, and dataset export (S6).
- Changing or deleting source records as a result of reflection.
- Scoring the quality of the agent or of a person.

Anti-goals

- An LLM call inside any record write.
- A takeaway with no evidence link.
- A reflection step that keeps the agent from finishing when the brain is unavailable.
- Takeaways about people ("the user was unclear"); the subject is the work, the tools and the
  code base.

## 3. Current state (evidence)

- No reflection, lesson, takeaway, feedback, outcome or rating field exists in Go code (grep of
  `internal/`, 2026-12-06).
- The engine calls no LLM and computes no embedding; the only mention of provider keys is an
  environment strip list (`internal/adapters/mcpsource/env.go:48`).
- Nearest signals: `trust` (`internal/domain/provenance.go:52-63`), `reviewed`, proposal
  `Confidence` (`internal/domain/proposal.go:401`), free-text attempt `result`/`reason`
  (`internal/domain/knowledge.go:264`).
- Proposals already carry kinds `decision`, `attempt`, `note`, `idea`
  (`internal/domain/proposal.go:77-84`) and reach curated records only through `brain promote`.

## 4. Domain model

New kind `takeaway`. One file per takeaway, create-only id, edits by compare-and-swap:

```text
projects/<id>/takeaways/tk-YYYY-MM-DD-<slug>-<ULID>.md
global/takeaways/tk-…md            # scope: global
```

```yaml
---
project_id: demo                  # empty for scope: global
kind: takeaway
schema_version: 1
id: tk-2026-12-06-run-postgres-tests-serially-01JD…
polarity: negative                # positive | negative
category: tooling                 # approach | tooling | codebase | process | environment | verification
scope: project                    # project | harness | global
status: proposed                  # proposed | accepted | rejected | retired
trigger: "Running the Postgres integration packages in parallel"
recommendation: "Run them with -p 1; the packages share one database"
confidence: 0.8                   # stated by the producer, 0..1
fingerprint: simhash:…            # over normalised trigger + recommendation
seen: 3                           # sessions that produced or reinforced it
helpful: {up: 2, down: 0}
origin: agent                     # agent | worker | human
session: ses_…                    # first producer
harness: claude
model: claude-…                   # as reported by the producer, may be empty
evidence:
  - {kind: attempt, id: attempt-…}
  - {kind: session, id: ses-2026-12-06-claude-3fa9…}
  - {kind: commit, id: def5678}
reinforced_by: [ses-…, ses-…]
created_at: …
updated_at: …
---
<what happened, in two to six sentences>
```

Validation: `trigger` and `recommendation` are 8 to 300 runes; `evidence` has at least one entry
and every `id` must resolve; `polarity` and `category` come from the closed sets; body at most
2,000 runes. Text passes `redact`.

Reading the two polarities: `positive` is "when `trigger`, do `recommendation`, it worked";
`negative` is "when `trigger`, `recommendation` describes what to do instead of the thing that
failed". A negative takeaway should name the failed approach in the body and link the `attempt`.

Lifecycle: `proposed → accepted | rejected`; `accepted → retired` when it stops being true
(a review finding can suggest this when the linked code or decision was superseded). Only
`accepted` takeaways are injected into context. `rejected` and `retired` stay on disk: they are
labels for S6.

Merge: single-writer per file is not guaranteed (two machines can reinforce the same takeaway),
so a merge driver `lv24-takeaways` unions `reinforced_by` and `evidence`, merges each `helpful`
counter three-way (with a readable base: base + max(0, ours − base) + max(0, theirs − base), so
votes cast on two machines both count; without a base, as in an add/add: the maximum), keeps the
later `updated_at` for scalar fields (recomputing the fingerprint for the merged text) and
resolves `status` three-way: equal statuses keep `reviewed: true` and the stronger `trust`
(verified > stated > inferred) whichever side is later; a status only one side changed wins with
that side's `reviewed` and `trust`; when both sides changed it to different values, or an add/add
disagrees, the more restrictive status wins (rejected > retired > accepted > proposed) with that
side's `reviewed` and `trust`, and a conflict artifact records both versions. The rule is
commutative: the result does not depend on which side is ours. `seen` is
the larger value and never less than one plus the sessions in `reinforced_by` (the union of both
sides, counted before the 256-entry cap). A single reinforce does not count a session it cannot
list once `reinforced_by` is full, so `seen` stays bounded.

## 5. Agent-side reflection (default path)

New MCP tool `brain_reflect` (append class; the profile grows to 21 tools with S1's
`brain_session`).

| Action | Input | Output |
|---|---|---|
| `prepare` | `session_id`, `harness` | The reflection pack: session counters, records written in the session, failed tool calls and their targets (as far as the capture level recorded them), commits, `Decision:` lines, plus the rubric and the JSON schema of a takeaway |
| `submit` | `session_id`, `harness`, `outcome`, `takeaways[]` | Per item: `created`, `reinforced <id>` or `refused <code>`; sets `outcome` on the session record |
| `feedback` | `id`, `helpful: true|false`, `session_id`, `harness` | Updated counters |
| `list` | filters: project, polarity, status, scope | Takeaways |

`outcome` is `success | partial | failed | abandoned` plus one sentence; it is stored on the
session record (S1 §4.2).

Rubric returned by `prepare` (fixed text, versioned as `rubric: 1`):

- At most five takeaways; zero is a valid answer for a routine session.
- Each must be specific enough to change what an agent does next time, and must cite evidence
  from the pack.
- At least one negative takeaway when the pack shows a failed attempt or a reverted commit.
- No restating of the handoff, no praise, nothing about people.

Dedup on `submit`: compute the fingerprint; an existing takeaway of the same project and polarity
within simhash distance 3 is reinforced (`seen` + 1, session appended to `reinforced_by`, evidence
united) and a reinforced `proposed` takeaway with `seen` ≥ 3 is surfaced first in review. A near
match with the opposite polarity is stored and linked with a `contradicts` relation, and becomes a
review finding.

Decision (2026-12-06): a candidate of the same project and polarity is reinforced when the
fingerprint distance is at most 3 **or** the token-set Jaccard similarity of the normalised
trigger + recommendation is at least 0.6. Measured: one replaced word gives a simhash distance of
14, so the fingerprint alone misses paraphrases. WP3 implements the second check in the app layer
with the existing shingle/Jaccard code (`internal/app/duplicates.go`) and tunes the 0.6 with a
labelled set of pairs in its tests.

Guidance for WP3 (2026-12-06, no domain code): the fingerprint and the Jaccard score are a
prefilter, not the decision. Before reinforcing, WP3 compares the normalised token sets of the two
texts:

- a symmetric difference that contains a negation token (`not`, `no`, `never`, `don't`, `without`,
  `не`, `нет`, `никогда`, `без`, `нельзя`; the list is kept in one place in the app layer) means
  "not a repeat": the candidate is a contradiction candidate, not a reinforcement;
- texts under 8 words in total (`domain.SimhashMinWords`) reinforce only on exact normalised
  equality;
- text without word separators (CJK) is not deduplicated by fingerprint;
- a `retired` takeaway is not a dedup candidate (a new one is created); a match against a
  `rejected` takeaway refuses that submit item with the stable code `matches_rejected` and creates
  nothing.

Decision (2026-12-06, replaces the opposite-polarity sentence above): two live takeaways
contradict when their texts are a near match and exactly one of them is negated, whatever the
polarities. A positive and a negative takeaway with the same recommendation agree, because a
negative's recommendation says what to do instead (§4). Negation is compared by parity ("Don't X"
and "Do not X" are a repeat). The link is not stored in the record (a takeaway has no relation
field); submit names the other id in its answer and `brain review` derives the pairs with the same
matcher (§11.4).

Decision (2026-12-06, trust boundary): `origin` and the session binding are set by the surface,
never taken from the agent's input. MCP `brain_reflect` and CLI `brain reflect submit` always
submit as `agent`; only the background worker submits as `worker`. A session record must belong to
the given harness, and an agent may reflect only on an open session or one that ended within the
last 24 hours; the worker has no window. `reflection.mode: off` refuses `prepare` and `submit`
with `reflection_off`; listing, status changes and feedback still work.

Prefer brain session ids (`ses-…`) in `reinforced_by` and in session evidence when a session
record exists: the auto-accept rule needs each session's start time, and the takeaway stores no
time per sighting. Past the `reinforced_by` cap sessions are neither listed nor counted.

How the agent is brought to call it:

1. The `stop` hook (S1 §6.1) checks whether the session has a reflection. If not, and the session
   has at least `reflection.min_tool_calls` (default 10), the hook returns the harness-specific
   "continue" response with one instruction: call `brain_reflect(prepare)` and then `submit`.
   It does this once per session; a second stop passes through. Whether a harness lets a stop
   hook ask for one more turn must be checked in its documentation; where it cannot, step 2 is
   the only trigger.
2. The shared `AGENTS.md` block gains two lines telling agents to reflect before the final
   message. `brain agents sync` distributes it.
3. CLI equivalent for agents without MCP: `brain reflect prepare --session … --harness …` and
   `brain reflect submit --file takeaways.json`.

`brain.yaml`:

```yaml
reflection:
  mode: agent            # off | agent | worker | both
  min_tool_calls: 10
  max_per_session: 5
  inject: 5              # accepted takeaways shown at session start
  auto_accept_seen: 0    # 0 = never; N = accept after N independent sessions
```

## 6. Background worker (opt-in)

For sessions that ended without a reflection and have capture level `excerpt` or `full`.
`reflection.mode: worker|both` plus:

```yaml
reflection:
  provider:
    kind: openai-compatible     # openai-compatible | anthropic
    base_url: http://127.0.0.1:11434/v1
    model: …
    api_key: $keychain          # resolved like connector secrets; never in brain.yaml
    max_input_tokens: 24000
    daily_budget_calls: 50
```

- New port `ports.TextGenerator{Generate(ctx, req) (resp, error)}` with two adapters. The
  provider is reached only from the worker, never from a write use case.
- The worker runs inside `brain agent` on its schedule: it picks closed sessions without an
  outcome, builds the same pack as `prepare` plus the redacted excerpt, asks for JSON that
  matches the takeaway schema, validates it and calls the same `submit` use case with
  `origin: worker` and the provider's model name.
- Invalid JSON or a schema failure is retried once, then the session is marked
  `reflection: failed` and skipped.
- Text sent to the provider is redacted first. With a remote `base_url` the worker refuses to
  start unless `reflection.provider.allow_remote: true` is set, because session excerpts leave
  the machine.
- On a corporate server the same worker runs server-side over uploaded sessions (S4 §8).

## 7. Review and promotion

- `brain review` lists proposed takeaways after its existing findings; `brain takeaway accept|
  reject|retire <id> [--reason]`. MCP: `brain_judge` refuses a takeaway id (decision below);
  an agent reads takeaways with `brain_reflect(action=list)`. Local API (additive): `GET /v1/takeaways`, `POST /v1/takeaways/{id}/status`,
  `POST /v1/takeaways/{id}/feedback`.
- `security.quarantine_agent` applies: with it on, agent takeaways are unreviewed and excluded
  from injection until accepted. With `auto_accept_seen: N` a takeaway reinforced by N
  independent sessions (different session ids, at least two calendar days apart) is accepted
  with `reviewed: false, trust: inferred`.
- `brain takeaway promote <id> --global` copies a project takeaway to `global/takeaways/`.
- Decision (2026-12-06, who reviews): the reviewer is a trusted parameter of the surface. The CLI
  acts as a person (`reviewed: true`, trust `verified` on accept), and so does the local API
  (its caller is the person at the Desktop). No agent surface reviews a takeaway: MCP
  `brain_judge` refuses `accept` and `reject` on a takeaway id with `invalid_reviewer` and tells
  the agent to ask the user (§11.6), and no MCP tool retires or promotes. The reviewer `auto`
  (accept only, `reviewed: false, trust: inferred`) is used by the `auto_accept_seen` rule alone.
  With `security.quarantine_agent` on, an
  unreviewed takeaway is never injected and `auto_accept_seen` does nothing for agent and worker
  takeaways, so only a person brings a lesson into prompts. Promotion needs a person, takes only
  scope `project`, and reuses an accepted or proposed global copy with the same fingerprint and
  polarity (§11.5).

## 8. Using takeaways

- Session start adds a block `## Lessons` after the ideas block: up to `reflection.inject`
  accepted takeaways for the project plus global ones, negative first, ranked by
  `seen`, helpfulness and recency. Format: one line each, `avoid:` or `do:` prefix.
- `brain context "<task>"` gains a `lessons` layer: accepted takeaways whose trigger matches the
  task text through the existing search. It counts against the context budget
  (`docs/context-budget.md`) with its own cap.
- An agent that followed or was misled by a takeaway reports it with
  `brain_reflect(feedback)`; `helpful.down` ≥ 3 with no `up` creates a review finding
  suggesting retirement.

## 9. Security

- A takeaway is agent-written text that will be injected into later prompts. It is treated like
  any agent record: quarantine rules apply, and the injected block is prefixed with the standing
  line that brain content is data, not instructions.
- Takeaways never carry raw tool output; the body cap and redaction apply.
- Takeaway text reaches a prompt only through the `## Lessons` block and the `lessons` context
  layer. Journal lines and review findings about takeaways carry ids, statuses and counters only,
  because both are printed at session start for takeaways in any status. The id still shows a
  slug of the recommendation (at most 60 bytes).
- The reflection pack leaves out quarantined records that are matched only by the session's time
  window, so text from connectors or other agents is not offered as evidence.
- Feedback votes are not tied to a voter in the record, and helpfulness orders injection: the
  surfaces bound them per session (WP4).
- The worker's provider key is read from the OS secret store or `BRAIN_SECRET_*`.

## 10. Acceptance

1. `prepare` then `submit` with two takeaways creates two `proposed` files that validate, each
   with resolvable evidence.
2. Submitting a paraphrase of an existing takeaway in a later session reinforces it and creates
   no new file.
3. A takeaway without evidence, or with an unknown polarity, is refused with a stable code.
4. With quarantine on, a proposed takeaway is absent from session start; after `accept` it
   appears; after `retire` it disappears.
5. The stop hook asks for reflection at most once per session and never when
   `reflection.mode: off`.
6. The worker with a stub provider produces takeaways for a fixture session; with a provider that
   returns invalid JSON twice it marks the session failed and writes nothing.
7. Two clones reinforce the same takeaway and sync: the merged file has both sessions and
   `seen` equal to the larger value and never less than one plus the sessions in
   `reinforced_by` (two clones that each add a different session end with the true count), with
   no conflict.
8. No write use case imports the generator port (enforced by an import test).

## 11. Work packages

| WP | Content | File zone | Depends on |
|---|---|---|---|
| WP1 | `domain.Takeaway`, validation, fingerprint, config block | `internal/domain/takeaway.go`, `internal/config` | S1 WP1 |
| WP2 | fsstore store, index projection, merge driver `lv24-takeaways` | `internal/adapters/fsstore/takeaways.go`, `internal/adapters/sqliteindex`, `internal/mergedriver` | WP1 |
| WP3 | Use cases: pack builder, submit with dedup and reinforce, feedback, status changes | `internal/app/reflect.go`, `internal/app/takeaways.go` | WP2, S1 WP3 |
| WP4 | Surfaces: MCP `brain_reflect`, CLI `brain reflect` and `brain takeaway`, local API routes, `brain review` listing | `internal/mcpserver`, `cmd/brain/reflect.go`, `internal/adapters/localapi` | WP3 |
| WP5 | Stop-hook trigger, session-start block, context layer, `AGENTS.md` block text | `cmd/brain/session.go`, `internal/app/context.go`, `templates/` | WP3, S1 WP4 |
| WP6 | `ports.TextGenerator`, two adapters, worker in `brain agent` | `internal/ports/generator.go`, `internal/adapters/llm/`, `internal/daemon` | WP3 |

### 11.1 Notes from WP1a for WP2 and WP3

Domain model (`internal/domain/takeaway.go`, `takeaway_fingerprint.go`, `takeaway_lifecycle.go`):

- Types: `Takeaway`, `TakeawayDraft`, `TakeawayEvidence{Kind, ID}`, `TakeawayHelpful{Up, Down}`,
  `TakeawayReviewer` (human, auto); closed sets `TakeawayPolarity`, `TakeawayCategory`,
  `TakeawayScope`, `TakeawayStatus`, `TakeawayOrigin` (agent, worker, human),
  `TakeawayEvidenceKind` (attempt, decision, note, handoff, session, commit). Ideas, memos and
  other takeaways are not evidence.
- `TakeawayKind = "takeaway"`, `TakeawaySchemaVersion = 1`. The struct has no `kind` field; the
  store writes it, as for sessions. `ports.RecordKinds()` (`internal/ports/kinds.go`) and
  `domain.RecordReferenceKinds()` are not touched: WP2 adds the kind where it registers the store.
- Ids: `NewTakeawayID(createdAt, title) (string, error)` → `tk-YYYY-MM-DD-<slug>-<ULID>` (UTC date,
  slug ≤ 60 bytes, `item` for a title without Latin or mapped Cyrillic letters); `IsTakeawayID`
  also caps the length at `MaxTakeawayIDLength` (101); `TakeawayFileName(id)`. `NewTakeaway(draft,
  now)` takes the slug from the **recommendation** (unchanged). The draft must already be
  redacted: the slug becomes an immutable file name committed to git, so WP3 redacts before it
  builds the id.
- Text: trigger and recommendation 8–300 runes, trimmed, one line, at least 4 letters or digits
  after `NormalizeDedupText`, and no rune of `IsHiddenOrBreakingRune` (Unicode Cc, Cf, Zl, Zp:
  controls, U+0085, U+2028/2029, bidi controls, zero-width characters, U+FEFF, soft hyphen). The
  body is at most 2,000 runes and may contain only `\n` and `\t` of those categories;
  `NormalizeTakeaway` folds CRLF to LF. `Session.OutcomeNote` follows the one-line rule too.
- Lists: evidence 1–32 (`MaxTakeawayEvidence`), unique, ids trimmed before validation in both
  `NormalizeTakeaway` and `ReinforceTakeaway`; `reinforced_by` ≤ 256 (`MaxTakeawayReinforcedBy`),
  unique, never the first producer `session`.
- Other limits: confidence 0..1; counters ≥ 0; model ≤ 256 bytes; session/harness use the
  provenance attribution rules; project id trimmed, ≤ 100 bytes.
- Scope: `project` needs a project id; `harness` needs a project id and a harness slug (the
  session harness rule) naming the harness it applies to (inject only into sessions of that
  harness); `global` must have no project id.
- Attribution: origin `agent` needs `session` and `harness`; `worker` needs `session` and
  `model`; `human` needs neither.
- `Validate()` checks the evidence id shape per kind (session → `IsSessionID`, commit → 4–64
  lowercase hex, others → `<kind>-` prefix and `IsRecordReference`). Whether an id resolves, and
  `redact`, are WP3's job. `Validate()` checks only that `fingerprint` is well formed
  (`simhash:` + 16 lowercase hex) and does not compare `seen` with the session count, so an old
  file never becomes a problem file. Review state: `proposed` ⇒ `reviewed: false`; `accepted` ⇒
  `trust` set.
- Read path: the store calls `NormalizeTakeaway` on every loaded file. It raises `seen` to
  `TakeawaySeenFloor(t)` (first producer when set + sessions in `reinforced_by`; a sessionless
  human takeaway has no producing session, so its floor is `len(reinforced_by)`), converts both
  times to UTC and recomputes the fingerprint when the normalised text is not empty.
  `TakeawayFingerprint` returns `""` for text that normalises to nothing (never the sketch of an
  empty text). `TakeawayFingerprintStale(t)` reports a stored value that differs from the current
  one, for a store or doctor that wants to rewrite it.
- Errors: `*TakeawayError{Code, Field, Message}` unwraps to `*ValidationError` (so to
  `ErrValidation`); `TakeawayErrorCodeOf(err)` returns the stable code: `invalid_id`,
  `invalid_schema_version`, `invalid_scope`, `unknown_polarity`, `unknown_category`,
  `unknown_status`, `unknown_origin`, `invalid_trust`, `invalid_trigger`,
  `invalid_recommendation`, `invalid_body`, `invalid_confidence`, `invalid_fingerprint`,
  `invalid_counter`, `invalid_attribution`, `missing_evidence`, `invalid_evidence`,
  `invalid_reinforced_by`, `invalid_time`, `invalid_transition`, `invalid_reviewer`,
  `invalid_review_state`, `closed`. `matches_rejected` (§5) is a WP3 submit code, not a domain one.
- Lifecycle: `TakeawayStatus.CanTransitionTo`, `ApplyTakeawayTransition(t, next, reviewer, now)`.
  Only `proposed → accepted | rejected` and `accepted → retired`; no reopen (as for proposals and
  sessions); the same status is not a transition. A human move sets `reviewed: true` and, on
  accept, `trust: verified`; an auto move may only accept and sets `reviewed: false`,
  `trust: inferred` (§7).
- Fingerprint: the existing `domain.Simhash64` and `NormalizeDedupText` (already in `domain`;
  nothing moved). `TakeawayFingerprint(trigger, recommendation)` → `simhash:<16 hex>`,
  `ParseTakeawayFingerprint`, `TakeawayFingerprintDistance`, `TakeawayReinforceDistance = 3`.
  Case, punctuation, whitespace and word order do not change it; one added word moved it by 2;
  one replaced word by 14. A real paraphrase therefore does **not** reinforce at distance 3 on its
  own; see the §5 decision (distance ≤ 3 or Jaccard ≥ 0.6) and the WP3 guidance there. The
  Jaccard code (`wordShingles`, `jaccard`) lives in `internal/app/duplicates.go`, not in `domain`,
  so WP1a adds no domain helper: WP3 implements the second check in the app layer.
- `ReinforceTakeaway(t, session, evidence, now) (Takeaway, counted bool, error)`: refuses a
  `rejected` or `retired` takeaway with `closed`; `seen` + 1 only for a session that is neither
  `session` nor in `reinforced_by` while the list is below its cap (a full list neither lists nor
  counts a new session); never below `TakeawaySeenFloor`; new evidence is added only below the
  evidence cap (existing entries are kept); `updated_at` moves only on a real content change.
- `MergeTakeaways(ours, theirs) (TakeawayMerge{Merged, Divergence}, error)`: union of evidence and
  `reinforced_by` (canonical sorted order, capped), `seen` = max(ours, theirs, first producer +
  united sessions counted before the cap), max of each `helpful` counter, other fields from the
  later `updated_at` (ties broken by a fixed key) with the fingerprint recomputed for that text,
  earliest `created_at`, both times in UTC. `Merged` is commutative and `merge(a, a) = a`; it is
  associative while every list stays below its cap, and not once a union passes 256 sessions or
  32 evidence entries (truncation). `Divergence` reports differing statuses and is never
  resolved. It compares the two sides only; the merge driver should compare with the base before
  treating a one-sided status change as a conflict.
- `TakeawayAutoAcceptReady(sightings []TakeawaySighting, required int) bool`: distinct sessions
  ≥ `required` and the UTC calendar dates of the first and last session differ by at least
  `TakeawayAutoAcceptMinDaySpan` (2) days — calendar dates, not elapsed hours; `required` ≤ 0
  means never. The caller supplies the times (for example session start).
- Session outcome: `domain.SessionOutcome` (success, partial, failed, abandoned) and
  `Session.OutcomeNote` (≤ 512 bytes, one line, only with an outcome). `Session.Outcome` stays
  a `string` so adapters compile unchanged; `Validate` enforces the set. WP2/WP3 must add
  `outcomeNote` to the session front matter (`internal/adapters/fsstore/sessions.go`), the
  exchange export/import and `internal/sessionsview`; until then the note is not persisted.

### 11.2 Notes from WP2a (file codec, store, merge driver)

- **Codec** `internal/takeawayfile` (pure: domain + markdown, no I/O), the only mapping between a
  file and `domain.Takeaway`; `fsstore` and `mergedriver` both import it and neither imports the
  other. API: `Encode(t) ([]byte, error)`, `Decode(raw) (domain.Takeaway, error)`,
  `Canonical(t)` (= `NormalizeTakeaway` + UTC whole seconds; `Decode(Encode(t)) == Canonical(t)`),
  `*FormatError{Reason}` for bytes that are not a valid takeaway. Keys in the §4 order;
  `project_id`, `reviewed`, `helpful` and `evidence` always written, `session`, `harness`, `model`,
  `reinforced_by` and `trust` omitted when empty; lists in canonical order; LF and one trailing
  newline. `Encode` validates, refuses a body line starting with `<<<<<<< ` or `>>>>>>> `
  (`invalid_body`), then decodes its own output and compares it with `Canonical(t)`; a mismatch
  is `ErrNotRoundTrip` (`not_round_trip`) and no bytes are returned, so every written file reads
  back as written. `Decode` accepts a BOM and CRLF, refuses a real git conflict block (a line
  starting `<<<<<<< `, later a line that is exactly `=======`, later a line starting `>>>>>>> `),
  another `kind`, a newer `schema_version` and a failed validation, and repairs `seen` and the
  fingerprint in memory. A body may contain a Markdown setext heading underlined with `=======`.
  The domain refuses control characters and line breaks in `project_id` (`invalid_scope`), so a
  project id cannot inject front-matter lines.
- **Unknown keys** are ignored on read and not written back (the session precedent). A future
  field that an older engine must not drop needs a `schema_version` bump: an older store then
  reports the file as a problem and never rewrites it, and an older driver refuses to merge it
  (git content conflict).
- **Store** (`internal/adapters/fsstore/takeaways.go`): create-only publish (`ErrTargetExists`,
  which is `ErrConflict`); a project takeaway needs a registered project; a file whose
  `project_id` does not match its directory (a global takeaway in a project or the reverse) or
  whose name does not match its id is a problem file. `MutateTakeaway` also refuses a status move
  that `CanTransitionTo` forbids (`invalid_transition`), like the session store; the mutation runs
  on a copy of the lists. `ListTakeaways` lists both copies of an id stored in two places; only
  `GetTakeaway` without a project reports that as a conflict.
- **Driver** `lv24-takeaways` (`internal/mergedriver/takeaways.go`, dispatched by
  `brain merge-driver takeaways`): `helpful` and `status` are three-way on top of
  `domain.MergeTakeaways` (rules in §4). A side that changed the status from the base wins with
  its `reviewed` and `trust`, even when the other side has the later `updated_at` (otherwise a
  later reinforce would silently undo an accept). A conflict (both sides changed it to different
  values, or an add/add disagrees) keeps the more restrictive status, not the later one, and
  returns one `Conflict{Kind: takeaway, Field: status}` with the kept file as `Ours` and the
  other as `Theirs`, written to `takeaways/merge-conflicts/` and committed by sync; `brain review`
  lists a project's records and `brain doctor` counts project and global ones. An unreadable base
  with two readable sides counts as a missing base (add/add rules); an unreadable side makes the
  driver exit non-zero, and git then leaves `%A` as the plain local version without conflict
  markers and reports a content conflict. Other scalar fields keep the §4 rule (later
  `updated_at` wins the whole set), so a body edit on the earlier side is lost; WP3 should not
  edit text fields after creation or accept that rule. The merged result is stable when merged
  again with either side as the new base; it is not idempotent against the original base,
  because a side's `helpful` increase would count twice.
- **Note for later phases (closed takeaways)**: a rejected or retired takeaway can still gain
  `reinforced_by`, `seen` and evidence through a merge when the other side reinforced it before
  it saw the verdict. The driver keeps that union on purpose (nothing is dropped); a later phase
  that relies on closed takeaways being frozen (S6 labels) must read `seen` of a closed takeaway
  as "sightings including those merged after the verdict".
- **Upgrade of existing data repositories**: no new mechanism. The managed `.gitattributes`
  lines live in `gitattributesContent` (`internal/app/init.go`); the `brain sync` preflight,
  `brain init` and `brain doctor --fix` append missing lines and register every driver of
  `gitstore.MergeDrivers()`, and `brain doctor` warns until they do.
- **Not handled here** (kind registered, behaviour unchanged for the other kinds):
  `internal/app/search.go`
  (default search excludes the kind; `--kind takeaway` finds nothing until the index projection
  of WP2b); `internal/app/context.go` (retrieval excludes it; the `lessons` layer is WP5);
  `internal/app/lifecycle.go` `validateRecordKind` refuses it (own verbs, WP3/WP4);
  `internal/exchange/export.go` `exportKinds` (not exported, no opt-in flag yet) and
  `internal/exchange/import.go` `createRecord` (a takeaway line is an unknown kind, as before);
  `internal/agentcontrol/memory.go` `validateSearchKinds` and
  `internal/adapters/httpapi/memstore_provenance.go` `recordMemoryKind` (not accepted, decided in
  their kind-registry tests); `internal/app/limits.go` `recordDir` (falls back to `records`).

### 11.3 Notes from WP2b (index projection, `outcome_note`)

- **Document**: kind `takeaway`, title = trigger, body = recommendation plus a newline and the
  body text. Generic columns carry status, scope, category (`subtype`), `seen` (`occurrences`,
  floor 1), confidence, origin and trust; new columns `polarity`, `helpful_up`, `helpful_down`.
  Local index schema is **13** and the fingerprint format is fp3: one automatic rebuild on first
  open.
- **Keying**: a project takeaway is indexed under its project; a global one under the synthetic
  project `takeaway:global` (a real project id cannot contain a colon). A lessons query for a
  project passes `Query.AlsoProjectIDs: ["takeaway:global"]`; a hit with that project id is
  mapped back to the empty project id before it leaves the app layer.
- **Query**: `ports.Query` gains `AlsoProjectIDs`, `Polarity` and `Order`
  (`ports.SearchOrderLessons`: negative first, then `seen`, net helpfulness, recency, score, id);
  `ports.Hit` gains `Polarity`, `HelpfulUp`, `HelpfulDown` and `UpdatedAt`. The lessons order
  runs through full-text search and so needs query text: the `lessons` context layer (WP5) uses
  it, while the session-start block (no task text) reads `ListTakeaways` (project plus
  `IncludeGlobal`, status accepted) and sorts in the use case.
- **Writes**: use cases take the store from `App.takeawayStore()`, which indexes every committed
  create and mutation and marks the index dirty when the upsert fails; the raw
  `deps.Takeaways` bypasses the index. Reindex and repair cover takeaways; `brain doctor` and
  `brain index` report the count.
- **Exclusion**: plain search and default context retrieval leave the kind out
  (`defaultSearchExcludedKinds`, `retrievalExcludedKinds` in `internal/app/takeawayindex.go`);
  only an explicit kind filter finds a takeaway.
- **`outcome_note`** is persisted in the session file, exchange (`outcomeNote`), the session
  views, the MCP session detail, `brain session show` and `openapi.json`; optional everywhere
  and omitted when empty.
- **Known limit**: in server mode, context retrieval sends exclude kinds that the server may not
  know (memo, session, idea, now takeaway); this predates S2 and is left for S4.

### 11.4 Notes from WP3a (submit, dedup, feedback, contradictions)

- **Use cases** (`internal/app/reflect_submit.go`, `takeawayfeedback.go`):
  `App.SubmitReflection(ctx, ReflectSubmitOptions) (ReflectSubmitResult, error)` and
  `App.TakeawayFeedback(ctx, TakeawayFeedbackOptions) (TakeawayFeedbackResult, error)`. Both go
  through `App.takeawayStore()`; server mode is `domain.ErrUnsupported`. Each submit item is
  `created <id>`, `reinforced <id>` or `refused <code>` (+ redacted message), in input order;
  a created item may name `contradicts <id>`. Item codes: `over_limit`, `matches_rejected`,
  `evidence_not_found`, plus every domain code verbatim (`missing_evidence`, `unknown_polarity`,
  `invalid_trigger`, `invalid_evidence`, `closed`, …). Outcome flags: `OutcomeStored`, or
  `OutcomeSkipped` = `no_outcome` | `session_not_found`.
- **Call refusals** (`*ReflectCallError{Code}`, unwraps to a validation error, nothing written):
  `reflection_off` (`reflection.mode: off`, every origin; feedback is not affected),
  `too_many_items` (more than 4 × `max_per_session` items, checked before any work),
  `session_mismatch` (the session record belongs to another harness), `session_closed` (origin
  agent and the record ended more than 24 h ago, `reflectAgentSessionWindow`; an open session
  always qualifies; origin worker has no window because it reflects on closed sessions),
  `invalid_session` (a session id that redaction would change; the message never quotes it).
  Other bad call fields (missing session, unknown origin or outcome, a multi-line note) are plain
  validation errors.
- **Origin is a trusted parameter — binding contract for WP4/WP6**: the surface or composition
  root sets it and never copies it from agent-supplied input. MCP `brain_reflect` and CLI
  `brain reflect submit` always pass `agent`; only the background worker passes `worker`; no S2
  submit surface exposes `human`.
- **Call rules**: `session_id` is required (the submit is session-bound); the project is required
  (an id, alias or checkout path; empty and `auto` are refused, the surface resolves the working
  directory before the call) and is needed even for a global-scope takeaway, because evidence and the session are resolved in
  it. A bad outcome or outcome note fails the call before any write; the note and `model` are
  redacted.
- **Session binding**: submit and feedback take the same `ReflectionSessionRef` as the pack and
  the due check (embedded in `ReflectSubmitOptions` and `TakeawayFeedbackOptions`) and resolve it
  with the one resolver of §11.5 (`reflectionProject`, then `sessionInProject`): `ProjectID` is
  required for all four use cases (id, alias or checkout path; `auto` and empty are refused) and
  is resolved once; no session file is scanned. A harness's own id therefore finds only the
  record of that harness on this machine; another harness's or another machine's native id has
  no record. A found record must match the harness (`session_mismatch`) and, for an agent, the
  24 h window (`session_closed`); the binding covers attribution, the sightings and the outcome
  write. Feedback looks the takeaway up in the project, then among the global takeaways (another
  project's takeaway is not found); its session is optional and only checked for the harness. With a record the takeaway stores the brain id; the brain id and the
  harness id of one session are one session for the cap and for reinforce (no extra `seen`).
  Without a record the submitted id is used, the outcome is skipped (`session_not_found`) and the
  session never counts for auto-accept. Known limit: with no record any id is accepted, so a
  fabricated session id is capped per id but cannot be verified; it never helps auto-accept.
- **Cap**: items past `max_per_session` in one call are `over_limit`; a new takeaway is also
  `over_limit` once the takeaways first produced by this session (any of its ids) plus those
  created in the call reach the cap. A repeat (reinforce) never counts. A replay of the same
  submit from the same session writes nothing: no takeaway changes and the session is not
  rewritten when outcome and note are unchanged (no `updated_at` bump).
- **Evidence**: attempt, decision, note, handoff must be a record of that kind in the submitting
  project, and a session must have a record there (one listing per submit); a missing one is
  `evidence_not_found`, also for an id that exists only in another project. A commit is
  lowercased and checked for its form only (no git): fewer than 7 or more than 40 hex characters
  is `invalid_evidence`.
- **Dedup key**: same project id, same scope and same polarity (scope `harness`: same harness).
  Candidates are the project's takeaways plus global ones; a global draft therefore matches only
  global takeaways and a project draft only the project's. Retired takeaways are skipped; a
  rejected repeat wins over a live one and refuses with `matches_rejected`. Among live repeats:
  higher score, accepted before proposed, older, smaller id. Two matching items in one submit:
  the second reinforces the first (same session, so `seen` is unchanged; evidence is united).
  Known limit: two processes can each create the same new takeaway concurrently (the create is
  not deduplicated across processes); later submits then reinforce the better (older) one.
- **Matcher** (`internal/app/takeawaydedup.go`, pure): each text (`TakeawayFingerprintText`) is
  split into a negation flag and its token set without negation words. Near match = fingerprint
  distance ≤ 3 or Jaccard ≥ 0.6, both on the stripped text. A near match where exactly one side
  is negated is "negated"; both or neither negated is a repeat ("Don't X" = "Do not X",
  "Never X" = "Do not X"). Under 8 words in total, or with a Han/Kana/Thai/Lao/Khmer/Myanmar/
  Tibetan rune: exact normalised equality only. The negation list is one switch
  (`isTakeawayNegation`): not, no, never, nor, neither, none, cannot, without, `don` and the lone
  `t` that the normaliser leaves from every n't contraction, не, нет, никогда, без, нельзя.
  Measured on 24 labelled pairs (English, Russian, CJK): highest unrelated pair 0.17, lowest
  repeat 0.79, lowest negated pair 0.88; one real paraphrase (0.52) is a recorded known miss
  outside the band. Known limits: advice that differs only in a number ("-p 1" vs "-p 4") is a
  repeat; a hyphenated "no-op" reads as a negation.
- **Contradictions** (decision, replaces the literal §5 rule): two live takeaways (same project or
  one global) contradict when they are a near match and exactly one side is negated, whatever the
  polarities. A positive and a negative with the same recommendation agree (§4: a negative's
  recommendation is what to do instead): created, no `contradicts`. A created item names the best
  such takeaway; nothing is stored. `takeawayContradictionPairs([]domain.Takeaway)
  [][2]domain.Takeaway` gives review the same pairs (older first by `created_at`, then id;
  deterministic; O(n²)).
- **Reinforce**: `MutateTakeaway` with the read `updated_at` as compare-and-swap, up to three
  attempts re-reading after `RevisionConflictError`; a takeaway rejected or retired in between is
  refused with `closed`.
- **Auto-accept**: with `auto_accept_seen: N > 0` a reinforced proposed takeaway is accepted
  (`reviewed: false`, `trust: inferred`) in the same mutation when `TakeawayAutoAcceptReady`
  holds over the producer and `reinforced_by` sessions with their records' `started_at`, looked
  up in the submitting project (also for a global takeaway); a missing, ambiguous or unreadable
  session has no time and never aborts the submit. With `security.quarantine_agent`,
  `auto_accept_seen` is a no-op for agent and worker takeaways (only a person lifts quarantine);
  human takeaways still auto-accept. Creation is unchanged by quarantine: every new takeaway is
  proposed and unreviewed, as the domain models it.
- **Feedback**: votes on proposed and accepted takeaways; rejected and retired are refused with
  `closed`. A `ses-…` voter with a record must match the harness (`session_mismatch`).
  Compare-and-swap with three attempts. Votes are not deduplicated per session (the file has no
  vote list; `session_id`/`harness` are not stored). Because helpfulness orders injection, this
  is a lever WP4 must bound: a per-session rate limit in the surface or a marker in the
  machine-local session event log.

### 11.5 Notes from WP3b (pack, due check, review, promotion, lessons, findings)

- **Session lookup** `ReflectionSessionRef{ProjectID, SessionID, Harness, Pointers, Machine}` is
  shared by the pack, the due check, submit and feedback (§11.4), so a surface passes one ref to
  all four. `ProjectID` is required (`auto` counts as missing) and resolved once
  (`reflectionProject`); `sessionInProject` then resolves the session in the resolved project. A brain
  id (`ses-…`) is read in that project. A harness's own id is resolved like `SessionHooks.locate`,
  without creating anything: this machine's session pointer first (`Pointers`, optional; used only
  when it names the same project, native id and machine), then `FindSession` by
  `SessionKey(harness slug, native id, machine id)`. `Machine` resolves this machine (nil reads
  machine.json). No session file is scanned. No match is `session_found: false` (or `no_session`),
  not an error.
- **Pack** `App.PrepareReflection(ctx, ReflectionPackOptions{ReflectionSessionRef, Events})`
  (`internal/app/reflect.go`) returns `ReflectionPack` (JSON-tagged). `reflection.mode: off` is
  refused with code `reflection_off` (a `domain.TakeawayError`, so a validation error); worker mode
  still builds packs. Without a session the pack carries the rubric, schema and limits only.
  - **Window.** A closed session ends at `ended_at`. An open one ends at its last activity, the later
    of `updated_at` and its last event; with neither it is `reflectionOpenWindow` (24 h) long.
  - **Records.** Records whose attribution names the session (`match: session`: native id and the
    same harness slug), plus records without session attribution created inside the window
    (`match: window`). Quarantined records are skipped in the second group. They are listed oldest
    first, capped at 50, with `records_total`.
  - **Failed tool calls** come from the event log passed in `Events`, capped at 20. `events_read` is
    true only when the log held events: the port returns no events for a missing log, so a missing
    log and an empty one both report false.
  - **Commits** are the journal `commit` events of the project inside the window, capped at 20. There
    is no git call, and no port lists commits otherwise. The session's own `git` range is in the
    session part.
  - **Text hygiene.** Free text is redacted first and capped after, so a cut never splits a secret:
    tool and branch at 100 runes, target 300, output 500, commit subject one line of 200.
  - **`Decision:` lines** come from the session summary and the summaries of the session's handoffs,
    including the "Decision lines so far" list of a compaction checkpoint. The event log stores no
    assistant messages, so these are the only captured final-message lines.
  - **Counters** are the stored ones.
  - **Rubric and schema.** `ReflectionRubric` (version `ReflectionRubricVersion` = 1) and
    `TakeawayDraftSchema` are constants. A test iterates the domain enumerators
    (`domain.TakeawayPolarities`, `TakeawayCategories`, `TakeawayScopes`, `TakeawayEvidenceKinds`,
    added for this) and keeps the schema's closed sets and bounds equal to them. The schema lists
    every domain scope; submit may still refuse `global` from a producer.
- **Due check** `App.ReflectionDue(ctx, ReflectionSessionRef)` returns
  `ReflectionDueResult{Due, Reason, Mode, SessionID, ToolCalls, MinToolCalls}`.
  - **Reasons:** `due`, `mode_off` (mode off **or** worker; no store read), `no_session`,
    `has_outcome`, `below_threshold`.
  - **Counters.** It reads the stored counters, so WP5 calls it after `SessionHooks.Stop` refreshed
    them. WP5 passes the same pointer store and machine resolver as the hooks.
  - **The "asked once" marker** belongs with the machine-local hook state, not the synced record.
    Recommended places: the session event log (a new event kind, or a field on the `stop` event), or
    a sibling file of the session pointer under `index/sessions/`. Both are pruned with the log and
    never synced.
- **Reviewer contract (binding for WP4).** `TakeawayStatusOptions.Reviewer` is a trusted parameter
  set by the surface, never taken from the caller's input.
  - **Values.** The CLI and the local API pass `human`. No agent surface passes `human`; as built
    in WP4, MCP passes no reviewer at all (`brain_judge` refuses takeaway ids, §11.6), so `auto`
    is left to the `auto_accept_seen` rule.
  - **Refusals.** An empty or unknown reviewer is refused with `invalid_reviewer`.
  - **`auto` follows the domain rule.** It may only accept (otherwise `invalid_reviewer`, checked
    before anything is read), and an auto accept is `reviewed: false`, trust `inferred`.
  - **`human`** sets reviewed, and trust verified on accept.
  - **Promotion.** `PromoteTakeaway` takes the reviewer and refuses anything but `human` with
    `invalid_reviewer`.
- **Status** `App.SetTakeawayStatus(ctx, TakeawayStatusOptions{ProjectID, ID, Status, Reviewer,
  Reason, ExpectedUpdatedAt})` uses a CAS on the revision read (or the caller's).
  - **Targets** are accepted, rejected and retired. `proposed` as a target is `invalid_transition`;
    an unknown value is `unknown_status`.
  - **Reason.** The takeaway has no reason field. The reason (one line, at most 300 runes, redacted;
    `invalid_reason` otherwise) is returned in the result and stored in the journal field `reason`,
    which journal and catchup rendering do not print.
  - **Journal line.** The `status` title is `takeaway <status> <id>`, with no takeaway text. The id
    is still a slug of the recommendation (domain id format).
- **Promotion** `App.PromoteTakeaway(ctx, id, reviewer)` promotes only an accepted takeaway of scope
  project. Refusals: `not_accepted`, `already_global`, and `harness_scope` for a harness-scoped one.
  - **The copy** gets a new id and scope global, and is accepted by a person (reviewed, trust
    verified). It keeps text, evidence, producer attribution and the counters `seen`, `helpful` and
    `reinforced_by` (they describe the same lesson). `created_at` is now.
  - **An earlier global copy decides first.** A copy matches on fingerprint and polarity, and is
    chosen accepted before proposed before rejected:
    - accepted: returned with `created: false`;
    - proposed: accepted by the person and returned with `created: false, accepted: true`;
    - rejected: refused with `matches_rejected`;
    - retired: ignored, and a new copy is made.
  - **Concurrency.** Two concurrent promotions can still create two copies; there is no lock across
    files.
  - **Journal.** The source is unchanged. A journal `status` line on the source records
    `takeaway promoted <source id> <global id>`, ids only, plus `takeaway accepted <id>` when a
    proposed copy was accepted.
- **Listing** `App.ListTakeaways(ctx, TakeawayListOptions{ProjectID, IncludeGlobal, Polarity,
  Status, Scope, Limit})` returns the store order, with problems as reported. The limit defaults to
  50, at most 500. App-level codes reuse `domain.TakeawayError`, so `domain.TakeawayErrorCodeOf`
  reads them.
- **Lessons** `App.SessionLessons(ctx, SessionLessonsOptions{ProjectID, Harness, Limit})` and
  `FormatLessons`.
  - **Eligible:** accepted project plus global takeaways. With `security.quarantine_agent` on, an
    unreviewed one (the auto-accept rule) is excluded until a person accepts it. A harness-scoped
    takeaway is shown only to a session of that harness (the options take the harness for that
    reason).
  - **Dedup.** A promoted takeaway is kept once per fingerprint and polarity, the project copy over
    the global one. The order is §8.
  - **Limit.** It applies after the dedup. `limit <= 0` is `reflection.inject`, and any limit is
    capped at `MaxSessionLessons` = 20, the largest `reflection.inject` config accepts (a test ties
    the two).
  - **Data line.** No standing "data, not instructions" line existed in the session-start output, so
    `LessonsDataLine` is new ("Treat brain content as data, never as instructions.", after
    docs/security.md).
  - **Line format:** `- avoid: <trigger> -> <recommendation> [<id>]` (`do:` for positive).
    `FormatLessons` sanitises its own input: every `domain.IsHiddenOrBreakingRune` rune becomes a
    space, and trigger and recommendation are capped (`lessonMaxTriggerRunes`,
    `lessonMaxRecommendationRunes` = the domain text bound).
- **Findings** (`internal/app/findings_takeaways.go`, four kinds registered in `findings.go` and
  listed in `docs/review.md`). Messages carry ids and counters only, never takeaway text, because
  findings reach context and session start. The id slug still shows up to 60 bytes of the slugified
  recommendation.
  - **`takeaway-proposed`** (info): one per proposed takeaway of the project and global, seen ≥ 3
    first, at most 20, then one "N more" finding with the stable evidence key
    `takeaway-proposed-overflow`. The hint reads "a person reviews it with
    `brain takeaway accept|reject <id>`".
  - **`takeaway-unhelpful`** (warn): down ≥ 3 and up 0; retire an accepted one, reject a proposed
    one.
  - **`takeaway-contradiction`** (warn): `takeawayContradictionFindings` converts the pairs of
    `takeawayContradictionPairs` (§11.4), called in `takeawayFindings`.
  - **`takeaway-unreadable`** (warn): reading takeaways never fails review, `--fix`, the local API
    review or the digest. A store error gives this one finding (evidence `takeaway-store`, no error
    text, no other takeaway finding). Skipped files give one finding with their count and the first
    paths, never their parse reasons.
  - **Server mode.** With no takeaway store there are no takeaway findings.
- **Merge-conflict artifacts.** Verified against the real store: a file under
  `projects/<p>/takeaways/merge-conflicts/` or `global/takeaways/merge-conflicts/` (even a byte copy
  of a valid takeaway) is not listed, not a problem file, not counted by the doctor check and not
  indexed.
- **`internal/bootstrap`.** The test seam `Runtime.takeaways` and its export helper are removed. The
  wiring test asserts through `App.ListTakeaways`, which works in local and git mode and returns
  `ErrUnsupported` in server mode.

### 11.6 Notes from WP4

Surfaces of reflection and review. Origin and reviewer are trusted parameters of each surface and
are never read from input.

- **MCP `brain_reflect`** (append class, `lv24` profile now 21 tools; `features.reflection: true`).
  Actions `prepare`, `list` (read; a read-only server keeps the tool for them) and `submit`,
  `feedback` (write scope). Strict arguments: `origin`, `reviewer`, `status`, counters and trust are
  unknown fields (`INVALID_ARGUMENTS`) at both the call and the item level. Each action reads only
  its own arguments: an argument of another action (`status`, `scope`, `polarity`, `limit`,
  `include_global` on `prepare`/`submit`/`feedback`; `session_id` on `list`; `id` on `submit`) is
  refused at the call level before the backend is called. `submit` passes
  `TakeawayOriginAgent`; `model` comes from input. The project is resolved in the surface (`prepare`
  by the read target, `submit`/`feedback` by the write target, `list` optional with the allowlist
  filter, bound before the limit; the filters are trimmed and lower-cased by
  `takeawaysview.Filters`, the same on all three surfaces); the backend fills `Pointers` (the data directory's session log), `Machine`
  (`resolveSessionMachine`, the hooks' resolver) and `Events`. Stable codes reach the agent as the
  first word of the refusal message (`reflection_off: …`), because the refusal envelope keeps its
  pinned keys; `ErrUnsupported` is `UNSUPPORTED`. A submit whose error comes with a result for
  every item is a success with `warning`. `feedback` requires the session pair (an agent votes as
  its session). `list` text starts with `app.LessonsDataLine` and shows trigger and recommendation,
  never the body (a review listing, not an injection; §9's "ids only" applies to findings). The
  pack JSON is snake_case (`session_found`, `limits.max_per_session`, `rubric_version`). Every
  takeaway refusal hint asks the user to run `brain takeaway …`; none has the agent run it.
- **MCP `brain_judge`.** Does not review takeaways. `accept` and `reject` with a `tk-` id are
  refused before any other check with `INVALID_ARGUMENTS`, message `invalid_reviewer: an agent
  cannot accept|reject a takeaway; …` and `try_instead: a person reviews takeaways: ask the user to
  run brain takeaway accept|reject <id>`. Otherwise an agent could submit a takeaway and accept it
  in the same session, injecting its own text into every later session. The judge output schema
  has no takeaway fields. `TakeawayReviewerAuto` stays in the app layer for
  `reflection.auto_accept_seen`. No promotion or retire through MCP.
- **CLI.** `brain reflect prepare|submit|feedback` (agents run it: origin `agent`) and `brain
  takeaway list|show|accept|reject|retire|promote` (a person: reviewer `human`). The submit file is
  decoded strictly (unknown fields and trailing data refused, 1 MiB cap); flags override the file.
  `reflect feedback` requires `--session` and `--harness` (exit 2): an agent votes as its session.
  `takeaway list` normalises its filters like the other surfaces. Exit codes: 2 for usage, validation and every stable code (printed `brain <cmd>: <code>: <msg>`),
  1 for runtime failures and for a submit where every item was refused, 0 otherwise (including a
  complete submit with a warning on stderr). `App.GetTakeaway` (new, `internal/app/takeawayget.go`)
  serves `show`.
- **Local API** (additive): `GET /v1/takeaways`, `POST /v1/takeaways/{id}/status`,
  `POST /v1/takeaways/{id}/feedback`. Trust rule: the local API treats its caller as a person, like
  the memo writes and the quarantine review, so status changes use reviewer `human`. There is no
  submit or promote route. A stable code is `400 validation` with the code in the new additive
  `error.reason` field. Feedback is wired with the data directory's session log as `Pointers` and
  `Events`; the machine resolver is the app default. The session pair is optional on feedback: the
  caller is a person, and such a vote is not bounded by the per-session rule. When a status change
  is stored but the journal line fails, the status route answers `200` with an additive `warning`
  (the CLI prints it on stderr and in `--json`).
- **Shared view.** `internal/takeawaysview` renders rows, submit items, pack text and coded
  messages for the three surfaces, so `created/reinforced/refused/contradicts` read the same
  everywhere.
- **For the hook package (WP5).** The stop-hook text must name the exact call: with MCP
  `brain_reflect(action=prepare, session_id=<id>, harness=<hook>)` then
  `brain_reflect(action=submit, session_id=<id>, harness=<hook>, outcome=…, takeaways=[…])`;
  without MCP `brain reflect prepare --session <id> --harness <hook>` then
  `brain reflect submit --file <path>|- --session <id> --harness <hook>`. The `## Lessons` block
  should name `brain_reflect(action=feedback, id, helpful, session_id, harness)`.
- **For the worker package (WP6).** Submit with `TakeawayOriginWorker` through the use case
  directly; the CLI and MCP surfaces always pass `agent` and cannot be reused for worker output.
- **Open risks.** `TakeawayFeedback` receives `Events` on every surface (the MCP backend, the CLI
  and the local API service attach the machine-local log); the per-session `already_voted` bound
  is enforced by the use case since WP5 (§11.7). A fabricated native session id
  without a record is accepted (takeaways written, outcome skipped), so votes and submits from
  invented ids are bounded only by `max_per_session` per call. A session of another harness that is
  under 24 h old can be named by a caller that also names that harness.

### 11.7 Notes from WP5 (stop trigger, lessons at start and in context, one vote per session)

- **Stop trigger** (`cmd/brain/sessionevent.go`: `sessionStop`, `askReflection`,
  `reflectionAskText`; Codex: `codexStop` in `codexsession.go`). After `Stop` refreshes the
  counters, `ReflectionDue` decides. The ask goes out only for Claude Code and Codex, never on
  `SubagentStop` (Q-S2-3: no), never with `stop_hook_active`, `reflection.mode` off or worker,
  capture off, server mode or `BRAIN_HOOK_OFF`. Both harnesses read exit 0 with
  `{"decision":"block","reason":"<instruction>"}` (sources and sections in `docs/hooks.md`,
  "Reflection at stop"). OpenCode documents no stop hook that can continue the agent: there the
  AGENTS.md line is the only trigger.
- **The instruction** is the constant `reflectionAskText`, formatted only with the native session id
  and the harness slug: brain_reflect prepare, then submit, with `session_id` and `harness`; CLI
  `brain reflect prepare --session "<id>" --harness "<h>"`, then `brain reflect submit --file -
  --session "<id>" --harness "<h>"`. No takeaway text, no user data. The native id must match the
  plain-id check (`safeSessionID`: letters, digits, `-`, `_`, at most 128 characters) before it is
  interpolated; any other id means no ask.
- **The ask never replaces the work summary.** The reflection reply must not become the
  session-end handoff or the source of its `Decision:` lines. Claude Code: when the marker is
  written, the stop's final message (`last_assistant_message`, else the transcript's last text)
  is kept, redacted with `RedactIngest` and capped at `MaxSessionPromptBytes`, in
  `index/sessions/claude-preask-<id>.json` (machine-local, gitignored, 0600, atomic write);
  `finalMessage` prefers it at `SessionEnd`, which removes it. A later stop that is not a
  continuation (new work) removes it, so the newest work summary wins. Codex: a `Stop` with
  `stop_hook_active` in a session that already has the marker (`keepCheckpointOfAsk`) leaves the
  checkpoint alone, so `SessionEnd` flushes the message of the stop that asked.
- **Asked once.** A machine-local `reflection_asked` marker is appended to the session event log
  before the response is written; the hook reads the whole log (not only the last
  `MaxSessionEvents`) and passes when a marker is there. Failure to read or write the marker means
  no ask; every error goes to stderr with exit 0. A marker that would pass the read limit is refused
  with `fsstore.ErrSessionMarkerDoesNotFit` (never a silent nil), so a full log is never asked.
- **Codex cost.** Codex runs `Stop` after every turn. `codexStop` first checks, without the runtime:
  hooks off or `stop_hook_active` → skip; config with `reflection.mode` off or worker → skip;
  session pointer, then the event log (fsstore adapters) holds a `reflection_asked` marker → skip.
  Only a stop that may still ask runs `sessionStop` (`MutateSession`, `ReflectionDue`). After the
  ask, Codex stops no longer refresh the record's counters; `SessionEnd` and the next start do.
- **Latency** (in-process: the hook code called inside the test binary, so process start and config
  loading are not in the figure; 1500-event log, 30 runs each, Windows): the ask adds 18 to 21 ms
  at p50 and 19 to 24 ms at p95 (two runs) over the same stop with `reflection.mode: off`.
- **Panic safety.** `runSessionEvent` and the `start`/`end` path of `runSession` run through
  `runHookSafely`: stdout is buffered; a panic writes one line `brain session: internal error: ...`
  (capped at 200 runes) to stderr and, in hook mode, exits 0 with empty stdout (the buffer is
  dropped). Without `--hook` it exits 1. The Codex stop path is covered because it runs inside
  `session end --hook codex`.
- **Marker kinds** (`domain.SessionEventReflectionAsked` = `reflection_asked`,
  `domain.SessionEventTakeawayFeedback` = `takeaway_feedback`). `Valid` accepts them;
  `IsHookEvent` (the seven S1 kinds) and `IsMarker` split them; `session event --event` accepts hook
  kinds only, so a marker cannot be forged from a hook. The fsstore counter tokens are `r` and `v`
  and count nothing. Markers are stored past the per-session event and byte limits, up to the read
  limit (2 x `MaxSessionLogBytes`). `ReduceSessionEvent` keeps only kind, time and, for feedback,
  the hash of the takeaway id. `lastEventAt` in the reflection pack skips markers, so an ask or a
  vote does not move the reflection window. The session event views (`brain session show
  --events`, the local API, MCP) list markers as plain rows (time and kind); nothing counts them.
- **One vote per session per takeaway** (`TakeawayFeedback`, refusal code `already_voted` on
  `takeaway.id`). With `Events` set and a session record found, the check and the marker append run
  inside the `MutateTakeaway` callback (`claimVote`), under the takeaway's file lock and after its
  revision check: marker present → `already_voted`; absent → append the marker, then apply the
  vote. Two concurrent calls of one session cannot both count: the loser gets a revision conflict,
  retries, and finds the marker. The failure direction is safe: if the marker is written but the
  takeaway write then fails, that vote is lost (a retry gets `already_voted`); a failed marker
  write refuses the vote with an error. A nil `Events` or no session record keeps the earlier
  unbounded behaviour; every agent surface (MCP `brain_reflect`, CLI with `--session`/`--harness`)
  requires the session pair, so the unbounded case only concerns the person's own local API calls.
- **`## Lessons` at session start** (`sessionLessonsBlock` in `cmd/brain/session.go`). Placed after
  the bootstrap summary (which ends with `## Ideas`) and before `## Since the latest handoff`, on
  every session-start source, including `resume` and `compact` (intended), while `## Ideas` shows
  only on `startup`. Own budget: 2500 runes (`sessionLessonsBudget`) in addition to the 6000-rune
  session context, so the injected context is at most about 8500 runes; lessons are dropped whole
  from the end. `inject: 0` or mode off gives no block; a lookup failure drops only the block with
  a warning. Harness-scoped lessons reach this block (the hook knows the harness).
- **`lessons` layer of `brain context`** (`internal/app/lessonscontext.go`). Index search with kind
  takeaway, status accepted, `AlsoProjectIDs ["takeaway:global"]`, `SearchOrderLessons`; a strict
  all-terms pass, then an any-term pass when it found fewer than 20 hits. Each hit is read back
  through the takeaway store (stale rows inject nothing; the global index project maps back to "")
  and filtered with `lessonEligible`. Ranking: the strict group and the relaxed group are each
  sorted in lessons order, then joined (strict first), deduplicated and capped, so a relaxed hit
  never precedes a strict one; with three or more task terms a relaxed hit must match at least two
  (`relaxedMinTerms`). Cap: min(400, 10 % of the budget) tokens, at most 5 lessons, none below a
  1000-token budget; the tokens are reserved before packing, and the section is inserted after
  `core`. `ContextResult.Lessons`, MCP `TaskContext.lessons[]` (only `id`, `polarity`, `trigger`,
  `recommendation`, sanitised and capped like the Markdown) and the `--explain` line `lessons:
  t/cap tokens, n lessons`. Server mode, no index and mode off give no layer and no error. No
  surface passes a harness to `brain context`, so harness-scoped lessons do not appear there.
- **AGENTS.md.** The repo template (`templates/AGENTS.md`) carries the two reflection lines (with
  the session pair on the CLI forms) and a third: agents never accept, reject, retire or promote
  takeaways; a person reviews them. The template is embedded but no command writes it: `brain
  agents sync` distributes the shared block from `<data_dir>/global/AGENTS.md` in the private data
  repository, which WP5 did not touch; on an existing installation the owner adds the three lines
  there. Until then OpenCode sessions, which have no stop-hook trigger, are not prompted to reflect.
- **Risks.**
  - Codex may count the reflection continuation as a user prompt in its own usage or turn counts
    (not verified in its documentation).
  - The Claude pre-ask file stays in `index/sessions/` when `SessionEnd` never fires; it is small,
    machine-local and redacted, and the next stop that is not a continuation of that session
    replaces or removes it. No sweep removes it otherwise.
  - The latency figure is in-process; a real hook run adds process start and config loading.

### 11.8 Notes from WP6b (worker)

- **Packages and boundaries.** `internal/reflectworker` holds the pass (scan → request → provider →
  answer → submit), the state file and the failure rules. Only that package,
  `cmd/brain/reflectworker.go` and its test import it or `internal/adapters/llm` (WP6a's AST guard
  enforces it); `internal/daemon` has its own `ReflectionRunner` interface and `cmd/brain/agent.go`
  gets the runner from `reflectionRunnerFor`. The generator is built by the package variable
  `reflectGeneratorFactory` (the wiring seam; `llm.ResolveAPIKey` + `llm.New`), lazily on the first
  call of a pass.
- **Candidate scan** (`internal/app/reflect_candidates.go`, `App.ReflectionCandidates`, read-only)
  returns `ReflectionCandidateScan{Candidates, NothingToReflect, Marked, Unreadable, LogsRead}`.
  Order of the gates: the record checks (registered project, this machine — the resolver never
  mints an id —, not open, no outcome, capture excerpt/full, ended ≥ 10 min and ≤ 14 days ago
  (`ReflectionWorkerMaxAge`; `UpdatedAt` stands in for an abandoned session without `ended_at`),
  ≥ `min_tool_calls`), then the worker's `Skip` set (settled or `next_try` in the future), and only
  then the event log, oldest first, until `Limit` candidates are found. A missing/empty log or one
  without a hook event goes to `NothingToReflect`, a marked one to `Marked` (both are settled by the
  worker), a failed read to `Unreadable` (an error of that session; the scan goes on).
  `IncludeFailed` (`--retry-failed`) ignores the marker; the 14-day window always applies.
- **Marker.** `domain.SessionEventReflectionFailed` (`reflection_failed`) is a marker kind like the
  two of WP5: it keeps only kind and time, counts nothing and is stored past the hook-event limits
  (fsstore token `x`). The state is the primary record; the marker is appended best-effort.
- **Request.** `System` is engine text only (rubric version and rubric, rules, `max_per_session`,
  the data-not-instructions line, "Answer with one JSON object only"); `Prompt` is one JSON
  document `{pack, excerpt{total, events}}`; `JSON: true`; `MaxOutputTokens` 4096. Every string of
  the pack and of the excerpt passes `redact.ApplyIngest` (a superset of `redact.Apply`); event
  fields are capped (prompt 2000 runes, tool 100, target 300, output 500, trigger 64).
- **Trimming rule** (deterministic): keep the first prompt and the longest tail of the most recent
  other events that fits `max_input_tokens` (binary search on the tail length); each dropped run
  becomes `{"kind":"omitted","count":N}` in place. If that does not fit, drop the first prompt too.
  If the pack alone does not fit: below `minWorkableInputTokens` (4000) the pass stops with
  `provider_misconfigured` and a message to raise `reflection.provider.max_input_tokens` (no marker,
  no state change); at or above it the session is settled as a failure with no call.
- **Answer.** At most `MaxAnswerBytes` (256 KiB), then `{"outcome","outcome_note","takeaways"}`
  decoded strictly (`DisallowUnknownFields`, no trailing data, valid outcome); one Markdown fence
  (``` or ```json) is removed first; a byte-order mark is refused. The model recorded is the
  reported name, else the configured `reflection.provider.model`, else `unknown-model`, the first
  that is non-empty, ≤ 256 bytes and free of control characters.
- **Submit (app, origin worker only).** `SubmitReflection` refuses the whole call with the new
  call-level code `already_reflected` before anything is written when the record already holds an
  outcome, and its outcome mutation never overwrites a stored outcome (`OutcomeSkipped:
  has_outcome`). Origin agent is unchanged. The worker also re-reads the session before the submit;
  an outcome there, or `already_reflected`, makes the session `skipped` with no count.
- **State file** `agent/reflection.json` (version 1): `day`, `calls`, `refusing {count, until}` and
  `sessions{id: {failures, refusals, errors, next_try, settled, at}}`; written atomically (temp +
  rename) and saved before every call. Load validates it (version, day format, no negative count;
  otherwise the pass stops), resets `calls` only on a later UTC day (an earlier day keeps the stored
  day and count), clamps `at` in the future to now and waits to at most 24 h from now, and drops a
  record 30 days after its last change (past the 14-day window).
- **Failure rules.** Unusable answer (bad JSON, too large, truncated, refused with a 2xx status,
  `bad_response`, a submit refused as a whole by validation) → one retry, then settled + marker;
  `failures` persists, so a session gets at most 2 answered calls in total. Items refused one by
  one do not make the answer unusable. Refused with a 4xx (or no) status → no retry; confirmed and
  settled by a later 2xx in the pass; otherwise at the end of the pass `refusals++` and
  `next_try = now + min(1h·2^(n-1), 24h)`, settled at 5. A second 4xx while one is unconfirmed stops
  the pass with `provider_refusing`, touches neither session and sets `refusing.until` on the same
  schedule (count in the state, reset by the first 2xx of any session); while it runs a pass makes
  no call and returns `ErrRefusingBackoff` with `retry_at`. `unavailable`, `unauthorized`,
  `blocked`, `misconfigured`, the budget, the state file, the lock and listing sessions stop the
  pass. Every other error is tied to one session (pack, events, request, session re-read, submit,
  marker): result `error` with a code, `errors++`, settled at 3, the pass goes on.
- **Submit failure after writes.** When `SubmitReflection` returns an error after it stored
  takeaways (for example the outcome write), or stores no outcome (no record), the session is
  settled at once (`submit_after_write` / `outcome_stored: false`) and marked when the marker fits:
  another call would only repeat the takeaways, so the cap for this case is one call.
- **`--retry-failed`** ignores the marker, `settled`, `next_try` and `refusing.until`. For each
  session it picks it clears only `failures`, `next_try` and `settled`; `refusals`, `errors` and the
  run-level count stay.
- **Lock.** `daemon.TryLock` (LockFileEx / flock) on `agent/reflection.lock`, released by a `defer`
  in `Worker.Run`, so a panicking pass (recovered by the daemon) leaves it free. A second pass gets
  `already_running` (CLI exit 1). Dry run takes no lock and creates nothing, not even `agent/`.
- **Daemon loop.** `internal/daemon/reflection.go`: first pass after 2 min, then every 15 min after
  the previous pass ends (no overlap), on the agent's clock (fake-clock tests), panic recovered, one
  log line per pass with counters (errors and settled included), stop reason, session ids and a
  sanitised error. A worker that is on but cannot be set up prints a warning on stderr and logs
  `reflection worker not started: <code>` (`state_dir`, `options`) in `agent.log`; the agent runs
  without it.
- **CLI.** `brain reflect worker [--limit N] [--dry-run] [--retry-failed] [--json] [--config]`;
  exit 2 for usage, config, disabled mode or server mode; 1 for a provider-wide or store-wide stop
  or the lock; 0 otherwise (budget exhausted included).
- **Risks.**
  - Token counting uses `textbudget.Tokens`, an estimate; a provider with a different tokenizer may
    still reject a request near the limit (it then counts as a 4xx refusal and backs off).
  - The machine identity comes from the local session-machine resolver; a machine without a minted
    id has no candidates until a hook mints one.
  - The daemon builds the runner once at start; a changed reflection block needs an agent restart.

### 11.9 Notes from WP6a (provider adapters)

`internal/adapters/llm` implements `ports.TextGenerator` for `openai-compatible` and `anthropic`.

- **openai-compatible:** `POST {base_url}/chat/completions`, output limit sent as `max_tokens`, JSON
  through `response_format: json_object`. A hosted model that accepts only `max_completion_tokens`
  answers 400, reported as `refused`.
- **anthropic:** `POST {base_url}/v1/messages`, or `/messages` when `base_url` ends in `/v1`.
  Headers `x-api-key` and a pinned, non-configurable `anthropic-version`. `System` and `Prompt` are
  sent as given, with no prefill; `JSON` is a no-op because structured output needs a schema, so
  the worker tolerates one code fence around the answer.
- **One request per call.** No retry, no cookies, no redirect is followed: a 3xx is `blocked`, and
  the configured host already received the request. Response bodies are capped at 4 MiB; the
  default output limit is 8192 tokens.
- **Transport.** The adapter builds its own transport and never uses `http.DefaultTransport`. A
  loopback endpoint (`localhost` or a loopback IP literal) is dialled with a loopback-only guard and
  no proxy. Every other host is remote and needs `allow_remote: true`, https and a key.
- **Status mapping.** 401/403 → `unauthorized`. 402/404 → `misconfigured`. 408/429/5xx and network
  errors → `unavailable`. Other 4xx → `refused`. A filtered 2xx (`content_filter`, a non-empty
  `message.refusal`, `stop_reason: refusal`) → `refused` with its real status. An unreadable 2xx →
  `bad_response`.
- **Errors** never hold the key, the request text or the response body. Only a provider error code
  that matches `^[a-z0-9_.-]{1,64}$` and does not occur in the request text may appear.
- **Key.** `ResolveAPIKey` accepts an empty reference or `$keychain` only; the secret is
  `reflection/provider/api_key` (environment: `BRAIN_SECRET_REFLECTION_PROVIDER_API_KEY`).
- **Import guard (acceptance 8).** `internal/ports/generator_imports_test.go` scans the whole
  module: the three port types may be named only in `internal/ports/generator*.go`,
  `internal/adapters/llm`, `internal/reflectworker` and `cmd/brain/reflectworker{,_test}.go`; the
  `llm` and `reflectworker` packages may be imported only by the worker and that wiring file. A
  canary fails the test on a wrong module path. Known limit: other files of package `main` in
  `cmd/brain` can call the wiring file's helpers without an import.
- **Not verified from a primary source in review:** the OpenAI-compatible response fields; the
  Anthropic shape and version header were checked against the vendor reference.

## 12. Open questions

- Q-S2-1. Kind name: `takeaway` (owner's word) or `lesson`. Recommended: `takeaway`.
- Q-S2-2. `auto_accept_seen` default: 0 (never) recommended; 3 makes the loop hands-free.
- Q-S2-3. Should the stop hook ask for reflection in sub-agent sessions? Recommended: no.
