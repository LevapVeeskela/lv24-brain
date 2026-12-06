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
  reject|retire <id> [--reason]`. MCP: the `brain_judge` actions `accept`/`reject` take a
  takeaway id. Local API (additive): `GET /v1/takeaways`, `POST /v1/takeaways/{id}/status`,
  `POST /v1/takeaways/{id}/feedback`.
- `security.quarantine_agent` applies: with it on, agent takeaways are unreviewed and excluded
  from injection until accepted. With `auto_accept_seen: N` a takeaway reinforced by N
  independent sessions (different session ids, at least two calendar days apart) is accepted
  with `reviewed: false, trust: inferred`.
- `brain takeaway promote <id> --global` copies a project takeaway to `global/takeaways/`.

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

## 12. Open questions

- Q-S2-1. Kind name: `takeaway` (owner's word) or `lesson`. Recommended: `takeaway`.
- Q-S2-2. `auto_accept_seen` default: 0 (never) recommended; 3 makes the loop hands-free.
- Q-S2-3. Should the stop hook ask for reflection in sub-agent sessions? Recommended: no.
