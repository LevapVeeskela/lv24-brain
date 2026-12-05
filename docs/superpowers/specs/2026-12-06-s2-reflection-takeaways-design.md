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
so a merge driver `lv24-takeaways` unions `reinforced_by` and `evidence`, takes the maximum of
`seen` and of each `helpful` counter, keeps the later `updated_at` for scalar fields and writes a
conflict artifact when `status` diverges.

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
   `seen` equal to the larger value, with no conflict.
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

## 12. Open questions

- Q-S2-1. Kind name: `takeaway` (owner's word) or `lesson`. Recommended: `takeaway`.
- Q-S2-2. `auto_accept_seen` default: 0 (never) recommended; 3 makes the loop hands-free.
- Q-S2-3. Should the stop hook ask for reflection in sub-agent sessions? Recommended: no.
