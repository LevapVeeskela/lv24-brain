# Reflection and takeaways

A **takeaway** is a short, evidenced lesson an agent draws from a finished work
session: "when *trigger*, do (or avoid) *recommendation*", with at least one
cited record or commit. Takeaways are stored as files, reviewed by a person and,
once accepted, shown to later sessions in a `## Lessons` block. The design is
`docs/superpowers/specs/2026-12-06-s2-reflection-takeaways-design.md`.

## Files and fields

- Project takeaways: `projects/<project>/takeaways/<id>.md`; global ones:
  `global/takeaways/<id>.md`. Ids look like `tk-YYYY-MM-DD-<slug>-<ulid>`.
- `polarity` (`positive` or `negative`), `category` (`approach`, `tooling`,
  `codebase`, `process`, `environment`, `verification`), `scope` (`project`,
  `harness`, `global`), `trigger` and `recommendation` (one line each,
  8..300 characters), `confidence` (0..1), `evidence` (`attempt`, `decision`,
  `note`, `handoff`, `session` or `commit`), an optional `body`.
- Engine-owned fields: `status` (`proposed`, `accepted`, `rejected`,
  `retired`), `seen` and `reinforced_by` (sessions that repeated it), `helpful`
  (`up`/`down` votes), `origin` (`agent`, `worker`, `human`), `reviewed`,
  `trust`, `session`, `harness`, `model`. No surface accepts them from input.

## The reflect flow

1. **Prepare.** The agent asks for the reflection pack of its session:
   `brain_reflect(action=prepare, session_id, harness)` or
   `brain reflect prepare --session <id> --harness <name>`. The pack lists the
   records the session wrote, failed tool calls, commits, `Decision:` lines, the
   rubric and the JSON schema of a takeaway draft.
2. **Submit.** The agent submits zero to `reflection.max_per_session` drafts and
   the session outcome: `brain_reflect(action=submit, …)` or
   `brain reflect submit --file takeaways.json`. Every item answers on its own:
   - `created <id>`: a new proposed takeaway;
   - `reinforced <id>`: a repeat (or close paraphrase) of an existing takeaway;
     `seen` grows and no file is created;
   - `refused <code>: <message>`: for example `missing_evidence`,
     `unknown_polarity`, `evidence_not_found`, `over_limit`;
   - `created <id> contradicts <other>`: stored, and the pair is listed by
     `brain review` as a contradiction.
   A whole call can be refused with a stable code: `reflection_off`,
   `too_many_items`, `session_mismatch` (the session belongs to another
   harness), `session_closed` (an agent reflects only on a session that is open
   or ended in the last 24 hours), `invalid_session`, and for the background
   worker only `already_reflected` (the session already holds an outcome;
   nothing is written).
3. **Outcome.** When the session record is found, the outcome
   (`success`, `partial`, `failed`, `abandoned`) and a one-line note are stored
   on it. A later agent outcome replaces an earlier one; a worker submit never
   replaces a stored outcome (the result says `has_outcome`).

A submit file for `brain reflect submit`:

```json
{
  "session_id": "<id printed by the session-start context>",
  "harness": "claude",
  "outcome": "success",
  "note": "store tests fixed",
  "model": "<your model name>",
  "takeaways": [
    {
      "polarity": "negative",
      "category": "tooling",
      "trigger": "Running the Postgres store test packages in parallel",
      "recommendation": "Run them one at a time with go test -p 1",
      "evidence": [{"kind": "commit", "id": "abcdef1"}]
    }
  ]
}
```

Unknown fields are refused; flags override the file values.

## Review

- `brain review` lists `takeaway-proposed` (proposed takeaways, the most
  reinforced first), `takeaway-unhelpful` (three or more `down` votes and no
  `up`), `takeaway-contradiction` and `takeaway-unreadable` findings. Findings
  carry ids and counters, never takeaway text.
- `brain takeaway list|show` read takeaways; `brain takeaway accept|reject|retire
  <id> [--reason]` change the status. Transitions: proposed to accepted or
  rejected, accepted to retired.
- The local API offers `GET /v1/takeaways`, `POST /v1/takeaways/{id}/status`
  and `POST /v1/takeaways/{id}/feedback` ([localapi-v1.md](localapi-v1.md)).

## Promotion

`brain takeaway promote <id> --global` copies an accepted project takeaway to
`global/takeaways/`, so every project's sessions see it. It is a person's
decision only; an existing global copy with the same text and polarity is reused
instead of duplicated.

## Feedback

An agent that followed or was misled by a lesson reports it:
`brain_reflect(action=feedback, id, helpful, session_id, harness)` or
`brain reflect feedback <id> --helpful|--unhelpful --session <id> --harness <name>`.
Both agent paths require the voting session. A person may also vote through
the local API without a session; such a vote is not bounded by the per-session
rule. The votes rank lessons and feed the `takeaway-unhelpful` finding.

## Background worker

In `worker` or `both` mode, with a `provider` block, the engine can reflect on
finished sessions itself. `brain agent` runs a pass every 15 minutes (the first
2 minutes after start); `brain reflect worker` runs one pass by hand. A pass is
local to this machine and never runs in server mode. If the agent cannot set
the worker up, it logs `reflection worker not started: <code>` in
`agent/agent.log` and runs without it.

**Candidates.** A session qualifies when it is closed, has no outcome yet, was
recorded with `capture: excerpt` or `full`, ran on this machine, ended at least
10 minutes and at most 14 days ago, has at least `min_tool_calls` tool calls,
is not settled or put off in the worker's state, has an event log with at
least one hook event and carries no `reflection_failed` marker. The 14-day
window also means that switching the worker on never sends the whole session
history to a provider; older sessions are never picked, not even with
`--retry-failed`. The record checks run first, then the state, and only then
the event log is read; the scan stops once it has the pass's sessions (oldest
first, at most 5, `--limit`). A session whose log is missing, empty or has no
hook event is settled without a call; an unreadable log counts as an error of
that session and never stops the scan.

**Request.** The worker sends the same pack as `brain reflect prepare` plus an
excerpt of the session's hook events. Every string of the pack and the excerpt
passes ingest redaction first, and long event fields are capped. The system
text is fixed by the engine and asks for one JSON object; the session data
travels as one JSON document in the prompt and is marked as data, never as
instructions. When the document is larger than `max_input_tokens`, the worker
keeps the first prompt and the longest run of most recent events that fits, and
replaces every dropped run with `{"kind":"omitted","count":N}`. When even the
pack alone does not fit: with `max_input_tokens` below 4000 the pass stops with
`provider_misconfigured` and asks to raise
`reflection.provider.max_input_tokens` (nothing is marked); at 4000 or more the
session is settled as a failure without a call.

**Answer.** One JSON object `{"outcome","outcome_note","takeaways"}`, the
takeaways in the `prepare` draft shape, at most 256 KiB. One Markdown code
fence around it is tolerated; unknown fields, a byte-order mark, trailing text
or a second object, and an invalid outcome make the answer unusable. The worker
submits it like `brain reflect submit`, with `origin: worker` and `model` set
to the model the provider reported (or the configured
`reflection.provider.model` when that name is empty, too long or has control
characters). A worker submit never overwrites an outcome: when the session
already holds one, the submit is refused with `already_reflected` before
anything is written, and the worker counts the session as skipped.

**Failures.**

| Case | What the worker does |
|---|---|
| Unusable answer (bad JSON, too large, truncated, filtered with a 2xx status, the whole submit refused by validation) | retries once; a second unusable answer settles the session and marks it `reflection_failed` |
| Some items refused by validation | the answer is used: the session is `reflected` and the refused items are counted |
| Provider refused the request with a 4xx status | no retry; once another session gets an answer past the provider in the same pass, the refused session is settled and marked; otherwise it is put off for 1h, 2h, 4h, ... up to 24h per refusal and settled after 5 |
| A second 4xx refusal in the same pass | stops the pass with `provider_refusing` and touches neither session; no pass calls the provider for 1h, 2h, 4h, ... up to 24h (reported with the time); the first answered call resets this backoff |
| Provider unavailable | stops the pass with an error, no marker; the session is tried again later |
| Unauthorized, blocked redirect or misconfigured provider | stops the pass with an error, no marker |
| An error tied to one session (its pack, its log, its submit, its marker) | result `error` with a code; the pass goes on; the session is settled after 3 passes with an error |
| Submit stored takeaways and then failed, or stored no outcome | the session is settled at once (and marked when the marker fits): another call would only repeat the takeaways |
| Session got an outcome meanwhile | skipped without a submit |

A session receives at most 2 answered calls in total (the count survives
between passes); a settled session costs no call until `--retry-failed`. When
the marker cannot be appended (for example a full event log), the settled flag
in the state is enough.

**`--retry-failed`** (the foreground command only) ignores the marker, the
settled flag, the per-session wait and the run-level backoff, for after a
person fixed the configuration. It clears only what keeps a picked session from
a call (its unusable-answer count, wait and settled flag); the 14-day window,
the daily budget and the other counts still apply.

**Budget and state.** Every provider call, a blocked redirect included, is
counted against `daily_budget_calls` before it is made. The worker keeps
`agent/reflection.json` in the data directory (machine-local, ignored by git):
the day and call count (reset on a later UTC day, kept when the clock moves
back), the run-level backoff (`refusing`: count and until) and one record per
session (`failures`, `refusals`, `errors`, `next_try`, `settled`, `at`). A
record is dropped 30 days after its last change, past the 14-day window. A
broken state file (bad JSON, unknown version, malformed day, a negative count)
stops the pass rather than resetting the budget.

**Lock.** One pass at a time per data directory: the pass holds an OS lock on
`agent/reflection.lock`, released even when the pass panics. A second pass,
from the CLI or the agent, reports `already_running`. The agent logs one line
per pass with ids and counters only.

**Provider.** The worker talks to one endpoint, set in `brain.yaml`:

```yaml
reflection:
  mode: worker                     # or both
  provider:
    kind: openai-compatible        # or anthropic
    base_url: http://127.0.0.1:11434/v1   # anthropic: https://<api-host> (the engine adds /v1/messages)
    model: <model-name>
    api_key: $keychain             # omit for a keyless local runtime
    allow_remote: false            # true is required for any host outside this machine (https only)
```

`brain.yaml` never holds the key. Store it once with
`brain secret set reflection/provider/api_key` (the value is read from stdin and
never printed) or supply it in the environment variable
`BRAIN_SECRET_REFLECTION_PROVIDER_API_KEY`. A `base_url` outside this machine
sends the redacted session excerpt off the machine and needs
`allow_remote: true` plus https. The engine makes one request per call, follows
no redirect and keeps no cookies; see `docs/security.md` for what leaves the
machine.

## Trust rules

| Surface | Origin of a submit | Reviewer of a status change | What it may do |
|---|---|---|---|
| MCP `brain_reflect` / `brain_judge` | always `agent` | – | prepare, submit, feedback, list; `brain_judge` refuses `accept` and `reject` on a takeaway (`invalid_reviewer`, the hint asks the user) |
| CLI `brain reflect` | always `agent` (agents run it) | – | prepare, submit, feedback |
| Worker (`brain agent`, `brain reflect worker`) | always `worker` | – | submit for a candidate session; never changes a status |
| CLI `brain takeaway` | – | `human` | list, show, accept, reject, retire, promote |
| Local API | – | `human` (the caller is a person) | list, status, feedback (the session is optional) |
| `reflection.auto_accept_seen` | – | `auto` (accepted, still `reviewed: false`) | the owner's opt-in rule; off by default |

- Origin and reviewer are fixed by the surface, never read from input. No agent
  surface changes a takeaway's status: an agent could otherwise accept its own
  takeaway and inject its text into every later session.
- The CLI and the local API treat their caller as a person: any process of the
  same OS user with a shell, or with the local API token, can act as one (see
  [security.md](security.md)).
- With `security.quarantine_agent: true`, a takeaway that no person accepted
  never reaches session start, and `auto_accept_seen` does not accept agent or
  worker takeaways.
- Takeaway text is agent-written. Every surface renders it as data, and the MCP
  `list` text starts with a data marker.

## Configuration

The `reflection` block of `brain.yaml`:

| Key | Default | Meaning |
|---|---|---|
| `mode` | `agent` | `off`, `agent` (the calling agent reflects), `worker` (a background worker with a provider), `both` |
| `min_tool_calls` | `10` | sessions with fewer tool calls are not asked to reflect (0..10000) |
| `max_per_session` | `5` | takeaways one session may submit (1..20) |
| `inject` | `5` | accepted takeaways shown in `## Lessons` at session start (0..20) |
| `auto_accept_seen` | `0` (never) | accept a takeaway after that many independent sessions reinforce it (2..100) |
| `provider.*` | – | the worker's LLM endpoint (`kind`, `base_url`, `model`, `api_key: $keychain`, `max_input_tokens`, `daily_budget_calls`, `allow_remote`); required in `worker` and `both` mode |

In server mode (0.33) reflection is orchestrated by the client: `brain reflect`
and `brain_reflect` read sessions through the session routes and write
takeaways through `/v1/takeaways`, and `brain takeaway` reviews them on the
server. The server stores the takeaways and enforces `reflection.mode` (a
server setting) on the declared origin, which is advisory against a client that
misstates it. The background worker does not run in server mode, and the
server has no reflect route and no in-server worker yet (`reflection.worker`
is stored and not read). See [deploy.md](deploy.md) for the server routes.
