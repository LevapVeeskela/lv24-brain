# S7 — Feature proposals for personal and corporate use

- Date: 2026-12-06
- Status: **K-01, K-02, K-03 and K-05 accepted into the program by the owner 2026-12-06**
  (program decision Q10); the rest are proposals. None is designed in detail yet
- Program: `2026-12-06-program-overview-and-audit.md`

Each item is one paragraph: what the user gets, why it is worth more than its cost, what it needs
from S1–S6, and a size (S: days for one agent; M: one wave; L: several waves). A picked item gets
its own design file before any code.

## 1. Recommended now

| # | Feature | For | Size | Needs |
|---|---|---|---|---|
| K-01 | Rule synthesiser | both | M | S2 |
| K-02 | Repeat-failure guard | both | M | S1, S2 |
| K-03 | Work and personal brains on one machine | both | M | S4 WP3 |
| K-05 | Ask the brain, with citations | corporate first | L | S3, S5 |

### K-01 Rule synthesiser

Takeaways that several independent sessions reinforced are turned into a proposed change of the
instructions agents actually read: the shared `AGENTS.md` block, a project `AGENTS.md`, or a
skill file. `brain rules propose` groups accepted takeaways by topic, drafts the rule text (the
calling agent or the S2 worker writes it) and produces a diff for review; `brain rules apply`
writes it and `brain agents sync` distributes it. This closes the loop the owner wants from
fine-tuning, months earlier and without a training run: the lesson changes behaviour in the next
session on every machine. On a server, an admin reviews organisation-wide rule proposals. Each
applied rule keeps links to the takeaways behind it, so a rule that stops being true can be
traced and removed.

### K-02 Repeat-failure guard

Before an agent repeats something the brain knows has failed, it is told. Two levels. Passive:
`brain context` and the session-start block already carry negative takeaways (S2 §8). Active: a
PreToolUse hook compares the command or the file about to be touched with fingerprints of failed
attempts and negative takeaways of the project, and when one matches returns a one-line warning
with the record id (never a block by default; `guard.mode: warn | ask`). The match is a local
lookup in the index on the fast path of S1 §6.3, so it stays inside the hook budget. This is the
feature that makes recorded failures pay off in the moment they are about to recur.

### K-03 Work and personal brains on one machine

Today a machine has one brain. A developer with an employer's server and a personal git brain
needs both, with a hard wall between them. `brain profile add work --mode server …`, and the
registry maps each checkout to a profile; hooks, CLI and MCP resolve the profile from the working
directory. A checkout that matches no profile records nothing. Corporate code never lands in the
personal brain and personal notes never reach the employer's server. This is a precondition for
a corporate roll-out to people who already use the personal product, including the owner.

### K-05 Ask the brain

A console page (and `brain ask`) that answers a question from the brain with citations to
records, using the retrieval of S3 and the provider settings of S2 §6. The answer shows the
support tier of each citation and says "nothing in the brain supports this" instead of guessing,
which is the product's existing retrieval stance. It respects visibility: the model only ever
sees records the asking user can read. For a team this is the page a new colleague opens first.

## 2. Strong candidates

| # | Feature | For | Size | Needs |
|---|---|---|---|---|
| K-04 | Decisions linked to code symbols | both | M | S3 WP7 |
| K-06 | Remote MCP endpoint on the server | corporate | M | S4 |
| K-07 | Session capsule: continue on another machine | both | S | S1 |
| K-08 | Weekly digest of what was learned | both | S | S2 |
| K-09 | MCP-client ingestion (`brain connect`) | both | M | — |
| K-10 | Agent work analytics | corporate | M | S1, S5 |
| K-11 | Eval sets from past failures | both | M | S2, S6 |
| K-12 | Scheduled digest with proposal merge and trash | personal | S | — |

- **K-04 Decisions linked to code symbols.** The earlier WB-3.5 plan: a relation from a record
  to a symbol of the code graph. `brain code why <symbol>` lists the decisions and attempts
  behind a piece of code, and the graph page shows code and knowledge in one view. Review can
  flag a decision whose symbol was deleted.
- **K-06 Remote MCP endpoint.** The server exposes the `lv24` tool profile over an authenticated
  HTTP transport, so cloud and CI agents and machines without the CLI use the corporate brain
  with a token. The earlier refusal concerned an unauthenticated bridge; this one sits behind the
  same tokens, scopes and visibility filter as the API. The transport and its authorisation
  rules must follow the current MCP specification, to be read at design time.
- **K-07 Session capsule.** `brain session pack <id>` produces a short continuation brief from
  the session record, its records, the git range and the open questions; `brain session start
  --from <id>` on another machine injects it. It needs no transcript.
- **K-08 Weekly digest.** New takeaways, repeated failures, decisions made, stale items; printed
  by `brain digest --weekly`, shown on the console dashboard, optionally pushed to a chat
  channel (the earlier K16).
- **K-09 MCP-client ingestion.** The earlier landscape research recommended reading other tools
  through their MCP servers instead of writing a connector per product. The `mcp` source exists
  but returns recent results only; this makes it a full source with checkpoints.
- **K-10 Agent work analytics.** From session records: sessions and tool calls per harness and
  model, failure rates, time to first handoff, compactions, capture coverage per machine. A
  console page with a few charts. It describes tools and workflows; per-person rankings are
  left out on purpose.
- **K-11 Eval sets from past failures.** A failed attempt with its later fix is a regression
  case. `brain dataset build --recipe eval-tasks` writes task descriptions with the known wrong
  path and the accepted one, for checking a new agent set-up or a tuned model against the
  team's own history.
- **K-12 Scheduled digest, proposal merge and trash.** The known gap from `docs/status.md`.

## 3. Corporate hardening

| # | Feature | Size | Needs |
|---|---|---|---|
| K-13 | Policy packs: capture, redaction terms, retention, legal hold, as one reviewed file | M | S4 WP6 |
| K-14 | Group and deprovisioning sync (SCIM or periodic OIDC group refresh) | M | S4 |
| K-15 | Scheduled backup and tested restore command for the server | S | — |
| K-16 | Expertise map: who has decisions and takeaways on which topics | M | S5 graph |
| K-17 | Onboarding pack: a generated brief of a project's decisions and lessons for a new member | S | S2 |

K-16 is useful and sensitive at once. It should show topics per person only to admins, be
switched off by default and appear in the read audit.

## 4. Carried from the 2026-11-28 audit (ideas and desktop)

Unbuilt items K2 and K7–K20 of `docs/audit-2026-11-28.md` keep their numbers there. In this
program's order of value: K2 global hotkey capture; K7 commit trailer that links a commit to a
session and closes an idea; K19 promote a memo to an idea; K12 duplicate hint; K14 MCP resources
and prompts; K17 tray badge; the rest stay in the backlog.

## 5. Not proposed

- A hosted multi-organisation service, a mobile app, gamification, a query language: earlier
  non-goals with no new argument.
- Automatic acceptance of reflections or imports without a threshold the owner set.
- Ranking people by agent metrics.

## 6. Ranking

By value against cost, with dependencies respected: K-01, K-02, K-03, K-07, K-08, K-05, K-06,
K-04, K-15, K-11, K-10, K-13, K-17, K-09, K-12, K-14, K-16.
