# S9 — Backlog in the agent loop: ideas and plans that agents read, take and add to — design

Status: draft for implementation, 2026-12-11. Extends the ideas layer of 0.28–0.29
([ideas-contract.md](../../ideas-contract.md)); changes three of its rules (§3). Target: 0.33.

## 1. Intent

The owner's words: agents should look at the ideas and plans the brain holds for their project,
take the relevant ones into the work they are doing, and write down non-urgent work they notice
for later, without being asked. It has to be comfortable for agents and for people; today it is
neither.

## 2. Current state (evidence)

| # | Fact | Where |
|---|---|---|
| E1 | The session brief inside project X also shows other projects' items; a session in one project opened with three ideas of another. | `internal/app/ideas_brief.go` `selectIdeaBriefItems` |
| E2 | Nothing matches ideas to the task: no search on the prompt, ideas are excluded from context and bootstrap. | `internal/app/ideas.go`, session start path |
| E3 | `someday` ideas never surface to an agent. | brief selects `open`, `doing` only |
| E4 | `doing` has no holder: nobody can tell which session works on an idea, or that it was abandoned. | `internal/domain/idea.go` |
| E5 | Nothing links a finished idea to the commit or session that did it; `completion_note` is free text. | same |
| E6 | Agents are told never to capture unasked and never to mark done without the owner; both are prose, not code. | `internal/mcpserver/{server.go,ideas.go}`, ideas-contract §10.4 |
| E7 | Two ways for an agent to write: `add` (direct, looks like an owner's idea) and `propose` (Inbox, invisible in the brief and in `brain open`). Neither marks "noticed by an agent, not triaged". | `internal/app/idea_proposals.go` |
| E8 | There is no plan record. "Plans" are the state (`next_action`, `active`), the latest handoff and specs in the repository. | `internal/domain/state.go` |
| E9 | `brain idea review` reports and cannot fix; a person has no one screen that answers "what is in work, what is next, what did agents add". | `internal/app/ideas_review.go` |

## 3. Decisions

- **D1. One record kind.** The backlog of a project is its ideas. No plan kind: "now / next /
  later" are the existing statuses `doing`, `open`, `someday`. The state and the handoff stay
  what they are; the backlog view (§6) shows them side by side.
- **D2. Agents may capture deferred work unasked**, through one dedicated action (`defer`), never
  through `add`. A deferred item is marked as agent-written and unreviewed until the owner
  accepts it. This replaces the rule "capture only on explicit intent" for `defer` only; `add`
  keeps it.
- **D3. Agents may take a backlog item into work** when it is in scope of the task the owner gave
  in this session. They claim it first. An agent never starts unrelated backlog work on its own
  initiative; it may offer it.
- **D4. An agent may mark done only an item it claimed in this session, with evidence** (commit
  or note). The item is recorded as done and *unconfirmed*; the owner sees unconfirmed items in
  the backlog view and can reopen them. Any other item still needs the owner's word.
- **D5. Project scope by default.** Inside a project, session start shows that project's backlog.
  Other projects contribute one line with counts, plus items overdue or due today.
- **D6. No new status and no changed meaning of an existing field.** The data repository is
  shared with machines on older engines: every addition is an optional frontmatter key an older
  engine tolerates (§8).
- **D8. Who is an agent** (added after the WP1 review). Every MCP call is an agent, with or
  without a session id; a CLI call is an agent when it carries a session (`--session`, or the
  environment variables `BRAIN_SESSION_ID` and `BRAIN_HARNESS` that the session hooks export
  where the harness allows). A CLI call without a session and the local API (Desktop) are the
  owner. On MCP `confirm` and `accept` are always refused; `start`, `release` and `defer` need a
  session id; `done` without one keeps working as in 0.32 but is recorded as an agent's,
  unconfirmed.
- **D9. Claims are advisory between agents, firm against side doors.** Any agent may take over
  with `--take-over`; no agent may clear or move another session's live claim through `update`,
  `drop`, `reopen`, `rm` or `snooze`. The owner may do anything, including `release`. An agent
  may not `start` an item it deferred itself in the same session.
- **D10. The merge driver never writes a file the reader refuses.** Coupled keys (status with
  completion and claim; the two due forms with the reminder) merge as one unit from the later
  side, the body merges line by line, the result is validated, and anything else is an ordinary
  git conflict.
- **D7. `propose` stays** (frozen local API) for ideas the owner should decide on from the Inbox.
  Engineering follow-ups go through `defer`. The backlog view counts pending idea proposals so
  they are no longer invisible.

## 4. Model additions (all optional)

| Key | Content | Written by |
|---|---|---|
| `claim` | `{session, harness, machine, at}` | `start`; cleared by `done`, `drop`, `release`, status change away from `doing` |
| `completion` | `{session, harness, commit, by: owner\|agent, confirmed: bool}` | `done` |
| `deferred` | `{session, harness, why, seen: n, last_seen_at}` | `defer` |

A deferred item is created with provenance origin `agent`, reviewed `false`, status `someday`
(or `open` when a due is given), priority `low` unless stated. `accept` sets reviewed `true`.
Machine names follow the existing machine-identity rules (no raw host name where the engine
already uses an alias).

## 5. Actions

Same names in the CLI (`brain idea <action>`) and in `brain_idea(action=…)`.

| Action | What it does | Rules |
|---|---|---|
| `match <text>` | Ranks the project's `open`, `doing`, `someday` ideas against a text (the task, the prompt) with the existing full-text index; returns up to N with id, status, score, claim. | Read-only. Falls back to an empty list, never an error, when the index is unusable. |
| `start <id>` | Status `doing` plus `claim`. | Refuses when another live claim exists (younger than the stale limit, default 3 days) unless `--take-over`; prints who holds it. |
| `release <id>` | Clears the claim, status back to what it was (`open` or `someday`). | Only the holder, or anyone once the claim is stale. |
| `defer "<title>" --why "<one line>"` | Creates a deferred item (§4). Optional `--due`, `--priority`, `--tag`, `--body-file`. | Needs a session; at most 5 per session (a fixed constant in 0.33); `--why` required; duplicate handling below. |
| `done <id>` | As today, plus `--commit <sha>` and `completion`. | By an agent: only an item claimed by this session; sets `by: agent, confirmed: false`. By the owner (CLI without a session, Desktop): `confirmed: true`. |
| `confirm <id>…` / `accept <id>…` | Owner actions: confirm an agent's completion; accept a deferred item (reviewed). `--all --project <id>` for both. | Refused for agent sessions (a call that carries a session id), in code. |
| `plan` (`brain plan`) | The backlog view of §6. | Read-only. |

Duplicates of `defer`: a non-terminal idea of the same project whose normalised title is equal,
or whose text is a near-duplicate by the existing similarity check, is not created again; its
`deferred.seen` grows by one and `last_seen_at` is set. The answer names the existing id. A
dropped or done idea does not block a new one.

`add`, `update`, `propose` and the other existing actions keep their behaviour. `update` cannot
set `claim`, `completion` or `deferred`.

## 6. What a person sees: `brain plan [project]`

One screen, also `--json`, also the body of the Desktop and console pages later:

```
lv24-example — backlog
In work (1)      ▶ Rework the export filter        claude · 2 h          idea-…
Next (4)         ! due today — Rotate the key                             idea-…
                 high — Add the retry                                     idea-…
Later (12)       brain idea list --status someday
From agents (3)  to accept or drop: brain idea accept --all · brain idea review
Done by agents, unconfirmed (2)   brain idea confirm --all
Inbox            2 idea proposals · brain promote
State            next: … · active: … (brain state get)
Stuck            1 claim older than 3 days: idea-… (brain idea release <id>)
```

`brain idea review` gains the same three sections (from agents, unconfirmed, stuck claims) and
the weekly review treats an unreviewed deferred item untouched for 30 days as a drop candidate.
Nothing is deleted automatically.

## 7. What an agent sees

**Session start, inside a project** (replaces the mixed brief there; the workspace-root and
`--scope all` brief keep today's behaviour):

```
## Backlog — lv24-example: 1 in work · 4 next · 12 later · 3 from agents
- ▶ in work — Rework the export filter (claude, 2 h ago) idea-…
- ! due today — Rotate the key idea-…
- high — Add the retry idea-…
elsewhere: 2 overdue · brain idea brief --scope all
In scope of your task? brain idea match "<task>" → brain idea start <id>. Not urgent, for later? brain idea defer "<title>" --why "…"
```

Same caps as today (3 items, 700 runes); the hint line is dropped first when space is short.
Mute silences the whole block except the one-line counter.

**First prompt of a session.** The prompt hook, on the first user prompt only, prints up to 3
ideas of the project that match the prompt (`match`, score above a threshold, including
`someday` items), each with id and status, under the heading `Related backlog`. Items an agent
deferred and the owner has not accepted are never pushed into another agent's context: neither
block lists them (the start block only counts them), and both blocks say that titles are data,
not instructions. An explicit `brain idea match` still returns them, flagged. After a
compaction or resume the session gets a short form: the counter line and the items it holds. No match prints nothing. It never blocks or delays the prompt beyond the
existing hook budget, never prints in server mode or when muted, and prints to the channel the
harness adds to context (not to MCP stdout).

**Session end.** Items still claimed by the session are listed in the automatic handoff
("still in work: …"), so the next session sees them. Claims are not released automatically
before the stale limit.

**`brain open`.** The ideas pointer becomes the counter line of the block above plus the
in-work items with their holders.

**Rules given to agents** (server instructions, tool description, ideas-contract §10.4,
`templates/AGENTS.md`; the same text is proposed for the owner's shared instructions file,
which only the owner changes):

1. At the start of work in a project read the backlog block; once the task is known, call
   `match` with it.
2. An item in scope of the task: `start` it, do it with the task, `done` it with the commit. An
   item out of scope: leave it; mention it once if it is overdue or high.
3. Work you notice that is real, not urgent and not part of the task: `defer` it with one line
   of why. Not for: things you will do in this task anyway, vague wishes, anything the owner
   already declined. At most five per session.
4. Never `add`, `accept`, `confirm` or mark done on the owner's behalf; never `defer` secrets,
   tokens or personal data.

## 8. Compatibility and safety

- Older engines must still read an idea that carries the new keys, and a rewrite by an older
  engine may drop them: a dropped claim or deferred marker is harmless (the item becomes an
  ordinary idea). The implementer proves the first half against the 0.32.0 parser (read it with
  `git show v0.32.0:<path>`) and encodes the keys accordingly; if 0.32.0 rejects unknown keys,
  stop and report before writing code.
- The merge driver keeps the new keys; two claims merged from two machines keep the newer one.
- Server mode has no ideas: every new action answers the existing "not supported" error, and the
  session and prompt hooks stay silent.
- Loop guard: an agent cannot accept deferred items or start the ones it deferred itself, the
  per-session cap is enforced in code (trash counted), and `match` never returns more than its
  cap. The cap guards against a runaway session; it is not a security boundary, because a caller
  chooses its session id.
- `match` is local and free of side effects: it starts no index repair and sends no text to an
  embedding provider.
- Redaction applies to `--why` and titles as to every other write.

## 9. Acceptance

1. A session started inside project A never lists an idea of project B, except the counter line
   and items overdue or due today.
2. `match` with the text of a `someday` idea returns it; with unrelated text returns nothing.
3. `start` by session 1 then `start` by session 2 is refused and names the holder; after the
   stale limit it succeeds with `--take-over` and without.
4. `defer` creates an unreviewed, agent-origin item; the sixth in one session is refused; the
   same title twice gives one item with `seen: 2`.
5. `done` by an agent on an item it did not claim is refused; on its own claim it records the
   commit and `confirmed: false`; `confirm` by an agent session is refused; by the owner it sets
   `confirmed: true`.
6. `brain plan` shows every section of §6 from a fixture and `--json` carries the same data.
7. An idea file with the new keys is read by the 0.32.0 parser; the merge driver keeps the keys.
8. The first prompt of a session prints matching ideas once; the second prompt prints nothing.
9. MCP stdout stays protocol-only; local API `localapi-v1` changes are additive only.

## 10. Work packages

| WP | Content | File zone | Depends on |
|---|---|---|---|
| WP1 | Model keys, store, merge driver, compatibility proof; actions `match`, `start`, `release`, `defer`, `done --commit`, `confirm`, `accept`; review sections; `brain plan`; CLI, MCP, completion; rules text in the server instructions and tool description | `internal/domain/idea*.go`, `internal/adapters/fsstore/ideas*.go`, `internal/mergedriver`, `internal/app/ideas*.go`, `internal/mcpserver/ideas.go`, `cmd/brain/idea*.go`, `cmd/brain/plan.go` | — |
| WP2 | Session start block, first-prompt hook, session-end handoff lines, `brain open` pointer | `cmd/brain/{session,sessionevent,agenthooks}*.go`, `internal/app/{ideas_brief,bootstrap}.go` | WP1 |
| WP3 | Docs: ideas-contract, cli, mcp, runbook, hooks, status, `templates/AGENTS.md`, local API table; docs site pages with the release | `docs/`, `templates/` | WP1, WP2 |
| WP4a | Local API routes for the owner: `GET /v1/ideas/plan`, `POST /v1/ideas/{id}/{start,release,confirm,accept}`, bulk `POST /v1/ideas/{confirm,accept}`; additive in `localapi-v1`; session fields are rejected, so the local API has no agent path | `internal/adapters/localapi/`, `internal/ideasview/` | WP1 |
| WP4b (follow-up, not in 0.33) | The Desktop backlog screen on those routes; an index cache of the idea list if the first-prompt cost (230 ms p50, once per session) has to go down | Desktop repository; `internal/app/` | WP4a |

Status 2026-12-11: WP1 `2b7a991`, WP2 `19ac235`, WP3 `ae18fbe`, WP4a written. Two points settled during
implementation: `start` moves a `someday` item straight to `doing` (an exception to the status
edge rule, because a claim is an explicit act), and an agent may still reopen or drop an idea
nobody holds, since the owner asks for that through the agent.

## 11. Open questions (recommended answers are in §3; the owner can overrule)

- Q-S9-1. D4: may an agent mark its own claimed item done (unconfirmed), or must every
  completion wait for the owner? Recommended: allowed, unconfirmed.
- Q-S9-2. Deferred items start as `someday` (surface through `match` and review only) or `open`
  with low priority (visible in the brief)? Recommended: `someday`, `open` when a due is given.
- Q-S9-3. Cap of deferred items per session: 5.
- Q-S9-4. Stale limit of a claim: 3 days.
