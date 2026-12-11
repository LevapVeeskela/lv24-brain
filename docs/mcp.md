# MCP server contract

`brain mcp` serves the brain over stdio as a Model Context Protocol server. It
speaks two protocol revisions from one process, so current hosts and older
handshake clients both work: **`2026-07-28`** (stateless, per-request metadata)
and **`2025-06-18`** (handshake). This page is the contract for hosts, for
`skills` and for anyone pinning our tool definitions.

The default profile is `lv24`: **21 tools** plus the read-only `memory://`
resources and the `code://` symbol resource. Migration profiles (`engram`), the
code-graph vocabularies (`codegraph`, `graphify`) and the resources are
described in §10–§14. Stdout carries protocol messages only; diagnostics go to
stderr.

## 1. Revisions

| Revision | Opened by | Result shape | Notes |
|---|---|---|---|
| `2026-07-28` | `_meta.io.modelcontextprotocol/protocolVersion` on each request, `server/discover` optional | `resultType` plus `_meta.io.modelcontextprotocol/serverInfo` on every result; `ttlMs`/`cacheScope` on list and discovery results | No `initialize`, no session, no server-initiated requests (MRTR instead) |
| `2025-06-18` | `initialize` handshake | The pre-2026 shape: no `resultType`, no cache hints | Unchanged from previous releases |
| `2025-03-26`, `2024-11-05` | `initialize` with that version | As `2025-06-18` | Echoed back when a client asks for it |

Rules the server follows:

- A request that carries `_meta["io.modelcontextprotocol/protocolVersion"] = "2026-07-28"`
  is served statelessly under the 2026 rules.
- A request that carries no `_meta`, or declares one of the supported legacy
  versions, is served under the legacy shape. `initialize` always selects legacy
  semantics, as the spec requires for dual-era servers.
- A request that declares an unsupported version is refused with the MCP
  `UnsupportedProtocolVersion` error (`-32022`) and `data.supported` listing the
  revisions above, so the client can retry with one of them.
- `clientCapabilities` is read leniently. A 2026 request that omits it is served
  as if it declared nothing; the server never relies on a capability the client
  did not declare.

## 2. Discovery

`server/discover` needs no handshake and is always answered in the 2026 shape,
even when the probe itself declares no revision:

```json
{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}
```

```json
{"jsonrpc":"2.0","id":1,"result":{
  "resultType":"complete",
  "supportedVersions":["2026-07-28","2025-06-18","2025-03-26","2024-11-05"],
  "capabilities":{"tools":{"listChanged":false},"resources":{"listChanged":false,"subscribe":false}},
  "instructions":"Company Brain is the curated memory of this project. ...",
  "_meta":{"io.modelcontextprotocol/serverInfo":{"name":"lv24-brain","version":"0.17.0"}},
  "ttlMs":3600000,
  "cacheScope":"public"
}}
```

`_meta` also carries `lv24.brain/capabilities`: the same payload
`brain_capabilities` returns (profile, grades, gaps, limits). It is additive, so
a client that does not know the key ignores it.

## 3. Cache hints

`tools/list` and `server/discover` carry `ttlMs` (300000 for the tool list,
3600000 for discovery). `server/discover` is `cacheScope: "public"`: every
profile advertises the same revisions and capabilities. `tools/list` is
`public` for a writable server and `private` under `--read-only`, because a
read-only profile lists 14 tools where a writable one lists 21 (§9).
Tool results are never cached: each reflects current state. `resources/list`
carries `ttlMs` 30000 and `resources/read` carries a per-resource TTL, always
with `cacheScope: "private"` because the allowlist is part of the answer (§14).

## 4. Multi Round-Trip Requests

A 2026 client has no server-initiated requests. When a call needs the user to
confirm a curation change, the server answers with `resultType:
"input_required"` and an elicitation request; the client retries the same call
with a new JSON-RPC id, the `inputResponses`, and the echoed `requestState`.

Three actions ask for confirmation: `brain_judge(action=judge)`, because the
verdict replaces any existing relation between the pair;
`brain_judge(action=supersede)`, because it changes which decision is current;
and `brain_judge(action=consolidate, phase=apply)`, because it writes merges and
archives (a plan never asks and never writes):

```json
{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{
  "name":"brain_judge",
  "arguments":{"action":"supersede","id":"dec-2026-11-10-sqlite","to":"dec-2026-11-14-ulid"},
  "_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{"elicitation":{}}}}}}
```

```json
{"jsonrpc":"2.0","id":7,"result":{
  "resultType":"input_required",
  "inputRequests":{"confirm":{"method":"elicitation/create","params":{
    "mode":"form",
    "message":"Mark decision dec-2026-11-10-sqlite as superseded by dec-2026-11-14-ulid? ...",
    "requestedSchema":{"type":"object","properties":{"confirm":{"type":"boolean"}},"required":["confirm"],"additionalProperties":false}}}},
  "requestState":"eyJ2IjoxLCJ0b29sIjoi..."
}}
```

The retry carries `"inputResponses":{"confirm":{"action":"accept","content":{"confirm":true}}}`
and `"requestState":"..."` next to `arguments`. Details:

- The prompt is sent only to clients that declared `elicitation`. A client
  without it (and every legacy client) gets the pre-2026 behaviour: the call
  runs without a prompt. The server never blocks a call on a capability the
  client lacks.
- `requestState` is HMAC-signed with a per-process key and binds the tool name,
  a canonical digest of the arguments, and a 10-minute expiry. A state that is
  forged, expired, from another process, or from a different argument set is
  refused with `INVALID_ARGUMENTS` and `retryable: true`.
- `action: "decline"` or `"cancel"` returns `DECLINED` and changes nothing.
- Sampling, roots and logging are deprecated in 2026 and are not used.

## 5. Typed refusals

A failed tool call is not a JSON-RPC error: the result carries `isError: true`,
the envelope in `structuredContent`, and a readable line in `content[0].text`.
The envelope is closed: exactly five keys.

```json
{"code":"INVALID_ARGUMENTS","message":"invalid arguments: unknown field \"bogus\"",
 "try_instead":"check the arguments against inputSchema","current_revision":"","retryable":false}
```

| Code | Meaning | Retryable |
|---|---|---|
| `INVALID_ARGUMENTS` | Unknown field, missing required value, bad cursor | no |
| `NOT_FOUND` | Unknown project, record, decision or retired tool | no |
| `CONFLICT` | The write collides with existing data or an expected revision moved | yes, after re-reading |
| `DUPLICATE` | The normalized text already exists in the project and kind | no |
| `UNSUPPORTED` | The mode, profile or call window does not serve this | no |
| `DECLINED` | The user refused to confirm; nothing changed | no — do not retry blindly |
| `FAILED` | Unexpected failure | no |

`current_revision` is empty in local mode unless a state write reports one;
`brain_state` carries the revision it read. `outputSchema` describes successful
results only: a refusal is the envelope above and is not validated against it.

An action this release accepts but cannot serve is always `UNSUPPORTED` with a
CLI `try_instead`, never a silent no-op. The gaps are:

| Tool | Action | Try instead |
|---|---|---|
| `brain_record` | `list due_review=true` | `brain_review(action=due)` |
| `brain_search` | `include_prompts=true` | `brain_prompt(action=search)` |
| `brain_prompt` | `discard` | edit `projects/<id>/prompts/<date>.md` by hand |
| `brain_projects` | `merge` | `brain project set <id> --alias <old-id>` or `brain import --map-project` |

A graph engine that serves symbol navigation but not analytics refuses the
analytics actions of `brain_graph` at call time; both shipped engines serve
them, and an off or absent index refuses with the `brain_code` recovery path.

`brain_capabilities` returns the same list, so a host can discover a gap
without calling it. A migration profile adds its own gaps to the payload: every
grade-C alias names the approximation and every grade-D alias names the CLI
path that can do the work (§12).

## 6. The 21 tools

Each tool has one intent; a write action never hides inside a tool annotated
read-only. `action` defaults to the historical read behaviour. `brain_code` is
the one mixed tool: five read actions and two idempotent local index writes, so
its `readOnlyHint` is false while `x-lv24-read-actions` names the reads.

| Tool | Policy | Actions | Intent |
|---|---|---|---|
| `brain_open` | read | – (`include` adds `state`, `handoff`, `recent`, `counts`) | session-start brief |
| `brain_context` | read | – | task-shaped context pack |
| `brain_search` | read | – | full-text search over records |
| `brain_record` | read | `get` (default), `list`, `relations`, `history`, `links` | one record, a listing, relations, supersede chain, links; ideas are readable with `kinds:["idea"]` |
| `brain_idea` | mixed | `add`, `list`, `get`, `update`, `done`, `reopen`, `snooze`, `drop`, `rm`, `restore`, `brief`, `review`, `propose`, `match`, `start`, `release`, `defer`, `confirm`, `accept`, `plan` | the agent-first TODO layer and project backlog; `propose` writes an idea proposal to the owner's Inbox instead of an idea (§6.5); `snooze` (`id`, `until`, optional `expected_updated_at`) moves the due and keeps all-day vs timed, never completes the idea; `rm` is reversible trash; `brief` is the session block; `review` (`project`, `stale_days` 1..365, default 14) is the read-only weekly review plus the backlog sections; `match`, `start`, `release`, `defer`, `done` with `commit`, `confirm`, `accept` and `plan` are the 0.33 backlog actions (§6.8); `list`/`get`/`brief`/`review`/`match`/`plan` are the read actions; writes accept `session_id`/`harness` (§6.4), which `start`, `release` and `defer` require |
| `brain_memo` | mixed | `add`, `list`, `get`, `update`, `rm`, `restore`, `pin`, `unpin` | personal scratch memos (never in `brain_context` or default search); the agent is always `author=agent`; editing a human memo needs `expected_updated_at` (a stale one is a retryable `CONFLICT` carrying the current revision); `rm` is reversible trash and there is no purge; `add` without a project uses the personal project only with `create_personal=true` (`list`/`get` are the read actions); writes accept optional `session_id`/`harness` (§6.4) |
| `brain_note` | append | `record` (default), `suggest_topic` | append or evolve a note (`topic_key`, `subtype`, `scope`, `source`); `record` requires `session_id` and `harness` |
| `brain_decision` | append | – | record a decision (lifecycle is `brain_judge`); requires `session_id` and `harness` |
| `brain_attempt` | append | – | record an attempt and its reason; requires `session_id` and `harness` |
| `brain_handoff` | append | – (`sections` template) | close a session; git context is captured; requires `session_id` and `harness` |
| `brain_reflect` | mixed (append) | `prepare`, `submit`, `feedback`, `list` | turn a session into takeaways: `prepare` returns the reflection pack, `submit` stores up to `reflection.max_per_session` takeaways (always `origin: agent`, `status: proposed`) and the session outcome, `feedback` votes a takeaway helpful or not, `list` reads takeaways (`prepare`/`list` are the read actions, §6.7) |
| `brain_state` | destructive | `get` (default), `set` | read or replace project state (`expected_revision`) |
| `brain_catchup` | read | `changes` (default), `journal`, `timeline` | what changed, the journal, one record in context |
| `brain_review` | read | `findings` (default), `due`, `doctor` | stale knowledge, the review queue, engine checks |
| `brain_judge` | destructive | `judge` (default), `list`, `judge_many`, `compare`, `review`, `accept`, `reject`, `supersede`, `pin`, `unpin`, `consolidate` | change the status of existing knowledge; `consolidate` plans or applies the proposal-only dedup job (§6.3); `accept` and `reject` on a takeaway id (`tk-…`) are refused: a person reviews takeaways (§6.7) |
| `brain_projects` | read | `list` (default), `current`, `register`, `merge` | project registry; `current` reports the resolution source |
| `brain_prompt` | destructive | `save`, `search`, `discard` | opt-in local-only prompt zone |
| `brain_code` | mixed | `status` (default), `search`, `node`, `explore`, `impact`, `index`, `sync` | query or index one checkout's code graph |
| `brain_graph` | read | `stats` (default), `neighbors`, `path`, `communities`, `god_nodes`, `cycles`, `diff`, `pr_impact`, `surprises`, `knowledge` | graph counts, neighbours, communities, degree ranking, path, import cycles, index deltas, local-diff impact, surprising cross-community edges and the knowledge graph of curated memory |
| `brain_session` | read | `list` (default), `get`, `current` | work sessions the agent hooks recorded: metadata and counters only, never event text (§6.6) |
| `brain_capabilities` | read | – | profile, engine, tools, features, limits, gaps, refusal codes, endpoints; `features.ideas`, `features.memos`, `features.sessions` and `features.reflection` are true on the native profile, which serves `brain_idea`, `brain_memo`, `brain_session` and `brain_reflect` |

The write postures are exact: **10 read, 8 non-destructive writes, 3
destructive** (`brain_state`, `brain_judge`, `brain_prompt`). `brain_projects`
is read-only: `register` is gated by the write scope and `merge` is refused; on
a read-only server every write action of a mixed tool is refused before the
backend. `x-lv24-read-actions` and `x-lv24-write-actions` name the actions of a
mixed tool, so a host does not have to infer them from the four hints.

### 6.1 `brain_code`

`brain_code` answers from `ports.GraphIndex`: the native Go index or an
external codegraph index, chosen by `graph.engine` or the per-call `engine`.

| Action | Required | Reads | Answer |
|---|---|---|---|
| `status` (default) | `project` | index identity | engine, root, schema, counts, age, notes |
| `search` | `query` | symbols | exact-first hits with kind, location and match tier |
| `node` | `symbol` | symbol + source + edges | declaration, numbered source, callers, callees |
| `explore` | `query` | symbols + source | ranked symbols, rendered files, flow, blast radius |
| `impact` | `symbol` | reverse edges | hits by distance, files and test files |
| `index` | `project` | native writer | full/incremental index; `changed` |
| `sync` | `project` | native writer | refresh changed files; `changed` |

Inputs: `project` (required — a graph belongs to one checkout), `query`,
`symbol`, `file`, `engine` (`native`/`codegraph`), `depth` 1–10 (default 2),
`limit` (hits ≤100, neighbours ≤100, explore files ≤24), `max_bytes` ≤24576.
The action answers are enveloped as `{action, project, status|sync|search|node|
explore|impact}`, and the inner object mirrors the port DTO.

`index` and `sync` are `idempotent`, `destructive:false` and local: they write a
derived index, never the Markdown truth, and a read-only server lists
`brain_code` for its reads while refusing both actions with `UNSUPPORTED`
before the backend runs.

Typed refusals, never empty answers:

| Condition | Code | `try_instead` |
|---|---|---|
| `graph.engine: off` | `UNSUPPORTED` | set `graph.engine: native`, pass `engine=codegraph`, or `brain code status` |
| no checkout or no index file | `UNSUPPORTED` | `brain code index --project <id>` or `codegraph index` |
| index empty or written by another schema | `UNSUPPORTED` | rebuild with `brain code index --project <id>` |
| `index`/`sync` on the codegraph engine | `UNSUPPORTED` | `codegraph index` in the checkout, or switch to native |
| answer above `max_bytes` | `UNSUPPORTED` | raise `max_bytes` (≤24576) or lower `limit` |

### 6.2 `brain_graph`

`brain_graph` exposes the graph as a graph rather than as a symbol reader. All
actions are read-only; `pr_impact` runs `git diff` against two local refs
and `diff` reads a second index, and neither fetches or stores pull-request
data.

| Action | Answer |
|---|---|
| `stats` (default) | the same index envelope as `brain_code(status)`, plus `analytics`: communities, orphans, languages and node kinds |
| `neighbors` | one symbol with both edge directions, no source |
| `path` | the shortest chain between two symbols, its hops, direction and weakest confidence |
| `communities` | the detected communities by size, or one community with its members, cohesion and signature |
| `god_nodes` | definitions ranked by distinct dependency relationships, with both degree directions and centrality |
| `cycles` | import cycles (Tarjan SCC) of Go packages and TypeScript/Python modules, with members and self-import count |
| `diff` | file, symbol, edge and (native) community deltas between this index and `base_project` |
| `pr_impact` | changed files → changed symbols → reverse blast radius, risk tier and test files for `base..head` |
| `surprises` | dependency edges whose endpoints live in different communities, scored by confidence, degree and rarity |
| `knowledge` | the knowledge graph of curated memory (records, sessions, takeaways, tags and their edges), not the code graph; the JSON contract of [`graph-export.md`](graph-export.md) |

Algorithms, limits and the risk tiers are documented in
[`code-graph.md`](code-graph.md#analytics).

`knowledge` takes `project` (bound implicitly when the policy allows exactly one
project), `kinds` (node kinds; `memo` is refused), `since` (`7d`, a date or an
RFC3339 time) and `limit` (≤200, default 200; edges are capped at 4 × the
limit). It needs no code index and ignores `engine`. The answer is
`{action, project, knowledge}`; the text form is a one-line summary (counts,
what a cap cut, and any kinds not available in this mode, e.g. sessions on a
server-mode brain) followed by the compact JSON document.

Inputs: `project` (required), `symbol`, `file`, `engine` (`native`/`codegraph`,
default `graph.engine`), `limit` (neighbours ≤100, communities ≤100, god nodes
≤50, cycles ≤50, diff samples ≤100), `community_id`, `member_limit` (≤200 for a
community, ≤50 for a cycle), `depth` (path hops, 1–16, default 8), `base`
(required for `pr_impact`), `head` (default `HEAD`) and `base_project` (required
for `diff`; a second checkout or worktree of the same repository). Answers are
enveloped as `{action, project, stats|analytics|neighbors|path|communities|
god_nodes|cycles|diff|pr_impact}` and the inner object mirrors the port DTO.

Caps are applied by the engine and disclosed, never silent: 100 communities,
200 members of one community, 50 god nodes, 50 cycles, 50 members of one cycle,
100 diff samples per side, 20 path nodes, 200 changed files, 500 changed or
reachable PR symbols. A cap that cuts an answer sets `truncated` and adds a
note; `cycles.total` and the diff counts stay exact.

Typed refusals, never empty answers:

| Condition | Code | `try_instead` |
|---|---|---|
| engine off, index absent or empty | `UNSUPPORTED` | `brain code index --project <id>` or `codegraph index` |
| engine serves navigation but not analytics | `UNSUPPORTED` | `stats`/`neighbors` still work; switch to `graph.engine: native` |
| unknown community id | `NOT_FOUND` | `communities` lists ids |
| unknown symbol, ambiguous name | `NOT_FOUND` / `INVALID_ARGUMENTS` | `brain_graph(neighbors)`, `brain_code(search)` or add `file` |
| `base` missing, ref malformed or unknown | `INVALID_ARGUMENTS` | pass two refs such as `base=HEAD~1 head=HEAD` |
| `base_project` missing or equal to `project` | `INVALID_ARGUMENTS` | name a second checkout or worktree of the same repository |
| base index of another engine or schema | `UNSUPPORTED` | index the base checkout with the same engine and rebuild it |
| an argument above its cap | `INVALID_ARGUMENTS` | lower it to the documented maximum |


### 6.3 `brain_judge(action=consolidate)`

The dedup job is proposal-only. `phase=plan` (the default) computes deterministic
ops and writes nothing; `phase=apply` executes only the named `ids` and requires
the plan `fingerprint`, so a stale plan is refused with `CONFLICT` instead of
being replayed.

| Field | Meaning |
|---|---|
| `phase` | `plan` (default, read-only) or `apply` |
| `ids` | op ids to apply; required with `phase=apply`, at most 50 |
| `fingerprint` | the plan fingerprint from `phase=plan`; required with `phase=apply` |

Ops are deterministic: `merge-<survivor>` merges an exact duplicate cluster (or a
near cluster at similarity `>= 0.98` of the same kind and project), and
`archive-<id>` trashes one superseded record older than the archive age that no
live record links to. Near clusters below the threshold are reported in
`plan.near` and never merged. Every op carries `risk` and `reversible` (the merge
manifest, or `brain record restore <id>` for an archive). An apply writes a
manifest under `backups/consolidate-<ts>/manifest.json` that
`brain consolidate --rollback <manifest>` restores; nothing is ever deleted. The
CLI adds `--max`, `--archive-after`, `--scan` and `--op` (§`review.md`).

Typed refusals:

| Condition | Code | `try_instead` |
|---|---|---|
| `phase=apply` without `fingerprint` or `ids` | `INVALID_ARGUMENTS` | run `phase=plan`, then apply the reviewed op ids with the fingerprint |
| unknown `phase` | `INVALID_ARGUMENTS` | `plan` or `apply` |
| plan fingerprint mismatch | `CONFLICT` | re-run `phase=plan` and apply the fresh ops |
| more than 50 op ids | `INVALID_ARGUMENTS` | apply in batches |

### 6.4 Session attribution

`brain_note(action=record)`, `brain_decision`, `brain_attempt` and
`brain_handoff` attribute every record to the harness and session that produced
it. The call must carry both `session_id` and `harness`; a blank or whitespace
value counts as missing. `brain_note(action=suggest_topic)` only reads topics
and does not need them.

The session-start context prints the exact values to pass. This reproduction is
illustrative; the hook prints each instruction on one line:

```text
## Session attribution
MCP: pass session_id="<id>" and harness="<hook>" to brain_note, brain_decision, brain_attempt and brain_handoff (required).
CLI: add --session "<id>" --harness "<hook>" to brain note, brain decision, brain attempt and brain handoff.
```

`<hook>` is the harness the hook runs for: `claude`, `codex` or `opencode`. A
subagent that did not inherit the block passes its parent session's pair. The
values are opaque: only the id and the harness name are stored, never a
transcript or prompt text.

A write without the pair is refused before anything is stored:

```json
{"code":"INVALID_ARGUMENTS","message":"session_id and harness are required: pass the values printed by the session-start context (or the parent session's values)","try_instead":"check the arguments against inputSchema","current_revision":"","retryable":false}
```

The stored fields are `session` and `harness`; a `topic_key` upsert keeps the
creator pair and records the latest writer in `last_session`/`last_harness`
(frontmatter; `lastSession`/`lastHarness` in JSON). `brain_record(action=get)`
returns the attribution fields when present (`omitempty`, next to `origin`,
`reviewed` and `trust`), and `brain record show` prints them.

`brain_state` is outside the session/harness pair and keeps its current
provenance. `brain_idea` and `brain_memo` writes accept the pair as optional
arguments in 0.29; besides the four record writes above, only the 0.33 idea
actions `start`, `release` and `defer` require `session_id` (§6.8):

| Tool | Write actions | `session_id` | `harness` |
|---|---|---|---|
| `brain_idea` | `add`, `update`, `done`, `reopen`, `snooze`, `drop`, `rm`, `restore`, `propose`, `start`, `release`, `defer`, `confirm`, `accept` | optional on the 0.29 writes, validated, not stored there; required by `start`, `release` and `defer`, and stored by them and by `done` in the idea's `claim`, `deferred` and `completion` (0.33) | optional; on `add` with a `source` it fills `source.harness` (a different `source.harness` is refused); stored with `session_id` by the 0.33 actions |
| `brain_memo` | `add`, `update`, `rm`, `restore`, `pin`, `unpin` | optional, validated, not stored | optional; `add` stores it as the memo `harness` |

The limits are the record limits: `session_id` at most 256 bytes and `harness`
at most 64 bytes of printable UTF-8; values are trimmed. A value over the
limit, the pair on a read action (`list`, `get`, `brief`, `review`, `match`, `plan`) and any
other unknown argument are refused with `INVALID_ARGUMENTS`. An idea proposal
has no provenance field, so `propose` validates the pair and does not store it.

The read-action rule differs between tools on purpose.
`brain_note(action=suggest_topic)` tolerates the pair: `session_id` and
`harness` are declared arguments of `brain_note`, so a caller that always sends
them is not refused, and the values are ignored because nothing is written. The
`brain_idea` and `brain_memo` read actions refuse the pair instead.

### 6.5 `brain_idea(action=propose)`

`add` is for an idea the user asked to capture. `propose` is for an idea the
owner should decide on, which the agent suggests on its own; engineering
follow-ups the agent notices outside its task go through `defer` (§6.8). `propose` writes a `kind: idea` proposal to the existing
Inbox proposal queue and never creates an idea. The owner accepts or rejects it
in Desktop Inbox or with `brain promote <proposal-id>` /
`brain promote <proposal-id> --dismiss` (local API:
`POST /v1/proposals/{project}/{id}/promote` and `.../dismiss`). Nothing is
accepted automatically.

| Argument | Required | Meaning |
|---|---|---|
| `title` | yes | Idea title, 1..200 code points and at most 512 bytes in UTF-8. |
| `due` | no | A phrase (`tomorrow`, `fri 9:00`, `in 3 days`, `завтра`), `YYYY-MM-DD` or RFC3339. Resolved when proposed and stored as `YYYY-MM-DD` (all-day) or RFC3339 (timed). |
| `priority` | no | `low`, `normal` or `high`; the accepted idea defaults to `normal`. |
| `body` | no | Markdown, at most 256 KiB. |
| `project` | no | The target project; omitted means the agent's project (the server's default project, then `personal`). |

Every other argument (`id`, `status`, `due_at`, `due_date`, `tags`,
`remind_before_minutes`, `source`, `note`, `reason`, `clear`, `all`,
`statuses`, `query`, `limit`, `max`, `scope`, `due_before`, `due_after`,
`parse_due`, `until`, `expected_updated_at`) is refused with
`INVALID_ARGUMENTS`, as are an empty or oversized title, an unknown priority
and a due that does not parse; nothing reaches the queue. `due` is refused on
every other action. `propose` is a write action: a read-only server refuses it
with `UNSUPPORTED`, and the allowlist and write scope apply to the target
project exactly as for `add`. A protected project (`limits.protected_projects`
or a matching `limits.protected_globs` entry, checked for the selector and the
resolved id) is refused, because its proposal could never be accepted.

The proposal stores the fields as sections `Title`, `Due`, `Priority` and
`Body`, redacted like ingested text. Its connection is the reserved `agent`
(a new connection cannot be created with that id; an existing one keeps loading its items) and its rule is `agent-propose`; it has no source item, so it is never stale,
orphaned or local-only and the owner does not need `--force` or `--yes`. The
id is derived from the content: proposing the same idea again returns the
stored proposal with `already: true`, and a rejected idea stays rejected.

The result is `{proposal: {id, project_id, kind, title, status, sections}, already}`.
Accepting creates the idea with `source: {type: proposal, id: <proposal-id>}`;
a repeated accept returns the same idea. An idea proposal can only be promoted
as an idea (`as` naming another kind is refused), and `source.type: proposal`
is reserved for that accept path: a direct `add` with it is refused.

### 6.6 `brain_session`

`brain_session` reads the session records that `brain session start|end` and the
agent hooks write (local and git mode; server mode refuses with `UNSUPPORTED`).
It is read-only and listed by a read-only server. It never returns the
machine-local event log: prompt text, tool targets and output stay out of MCP at
every capture level; use `brain session show --events` on the machine instead.

| Action | Arguments | Result |
|---|---|---|
| `list` (default) | `project`, `harness`, `machine` (id or name), `status` (`open`, `closed`, `abandoned`), `since` (duration, date or RFC 3339), `limit` (default 20, max 100), `cursor` | `{sessions, problems, total, next_cursor}`; rows carry metadata, counters and `outcome` (plus `outcome_note` when set), no summary |
| `get` | `id` (a session id; anything else is `INVALID_ARGUMENTS`) | `{session}` with the summary |
| `current` | `project` (default: the server's default project) | `{found, session?}`: the newest open, non-abandoned session of this machine |

An allowlisted server binds an unscoped `list` to its single project, refuses a
project outside the list, and refuses a `get` whose session lives outside it.

### 6.7 `brain_reflect`

`brain_reflect` is the agent side of reflection (see [reflection.md](reflection.md)):
the agent turns its own session into **takeaways**, short evidenced lessons that
a person reviews before they reach session start. Local and git mode only; server
mode refuses every action with `UNSUPPORTED`. `reflection.mode: off` refuses
`prepare` and `submit` with the stable code `reflection_off`.

| Action | Arguments | Result |
|---|---|---|
| `prepare` | `session_id`, `harness` (both required), `project` (default: the working directory) | `{project_id, pack}`: the session summary, the records it wrote, failed tool calls, commits, `Decision:` lines, the rubric, the takeaway JSON schema and the limits; the text form lists ids and counts only |
| `submit` | `session_id`, `harness` (required), `project` (write scope), `outcome` (`success`, `partial`, `failed`, `abandoned`), `outcome_note`, `model`, `takeaways` (0..`reflection.max_per_session`) | `{project_id, session_id, items, created, reinforced, refused, outcome_stored, outcome_skipped?, outcome?, outcome_note?, warning?}` |
| `feedback` | `id` (`tk-…`), `helpful` (true/false), `session_id`, `harness` (required: an agent votes as its session), `project` (write scope) | `{id, project_id, helpful: {up, down}}` |
| `list` | `project`, `include_global` (needs `project`), `polarity`, `status`, `scope`, `limit` (default 20, max 100) | `{takeaways, problems}`; rows carry no body, and the text form starts with a data marker: takeaway text is agent-written |

A takeaway draft has `polarity`, `category`, `trigger`, `recommendation`,
`evidence` (at least one `{kind, id}`: `attempt`, `decision`, `note`, `handoff`,
`session` or `commit`), and optional `scope`, `confidence` and `body`. Every
other field is refused as an unknown field (`INVALID_ARGUMENTS`) before the
store is touched: `origin`, `reviewer`, `status`, `seen`, `helpful` and `trust`
cannot be set from input. The tool always submits `origin: agent`; `model` is
taken as given.

Each item answers verbatim: `created <id>`, `reinforced <id>` (a repeat of an
existing takeaway; no new file), `refused <code>: <message>` (for example
`missing_evidence`, `unknown_polarity`, `evidence_not_found`, `over_limit`), and
`created <id> contradicts <other>` when the new takeaway says the opposite of an
existing one. A call-level refusal is `INVALID_ARGUMENTS` whose message starts
with the stable code: `reflection_off`, `too_many_items`, `session_mismatch`
(the session record belongs to another harness), `session_closed` (an agent
reflects only on a recent session), `invalid_session`. When every item was
processed but a later step failed (an index update or the outcome write), the
call succeeds with the items and a `warning`.

Each action reads only its own arguments: an argument of another action (for
example `status` or `scope` on `submit`, `limit` on `prepare`, `session_id` on
`list`) is refused with `INVALID_ARGUMENTS` before the backend is called. The
`list` filters are trimmed and lower-cased, and an allowlisted server binds an
unscoped `list` to its single project before the limit applies.

There is no review through MCP. `brain_judge(action=accept|reject)` with a
takeaway id is refused before any other check with `INVALID_ARGUMENTS`, message
`invalid_reviewer: an agent cannot accept|reject a takeaway; …` and
`try_instead: a person reviews takeaways: ask the user to run brain takeaway
accept|reject <id>`. Otherwise an agent could submit a takeaway and accept it in
the same session, putting its own text into every later session; a proposed
takeaway becomes a lesson only through a person or the owner's explicit
`reflection.auto_accept_seen` rule. Retire and promotion are person steps too.
Every takeaway hint asks the user to run `brain takeaway …`; none has the agent
run it.

### 6.8 `brain_idea` backlog actions (0.33)

The ideas of a project are its backlog (`doing` in work, `open` next, `someday` later). The full
rules, including every refusal, are [ideas-contract.md §19](ideas-contract.md#19-backlog-in-the-agent-loop-033).
**Every MCP call is an agent**, with or without `session_id`: MCP never acts as the owner.

| Action | Arguments | Result |
|---|---|---|
| `match` | `query` (the task text, required), `project`, `limit` (1..10, default 5) | `{project_id, matches: [{id, title, status, score, claim_holder?, deferred, unreviewed}], note?}`; read-only, lexical, local; no index answers an empty list with a `note` |
| `start` | `id`, `session_id` (required), `harness`, `take_over` | `{idea, project_source, previous_claim}`; another session's claim younger than 3 days is `CONFLICT` naming the holder unless `take_over: true`; the session's own deferred idea is `UNSUPPORTED` |
| `release` | `id`, `session_id` (required), `harness` | `{idea}`; only the session's own live claim or a stale one |
| `done` | `id`, `note`, `commit` (7..64 hex), `session_id`, `harness` | `{idea}` with `completion: {by: agent, confirmed: false}`; with `session_id` only an idea this session started (else `UNSUPPORTED`); without it, as in 0.32, but refused on another session's live claim |
| `defer` | `title`, `why` (required, one line, at most 200 characters), `session_id` (required), `harness`, `body`, `project`, `priority`, `due_at` or `due_date`, `tags` | `{idea, project_source, duplicate}`; an agent-origin, unreviewed `someday` idea (`open` with a due), priority `low` unless given; at most 5 per session (`INVALID_ARGUMENTS` after that); a duplicate writes nothing and names the existing id with `duplicate: true` |
| `confirm`, `accept` | `ids` or `all` with `project` | always refused with `UNSUPPORTED`: owner actions (`brain idea confirm|accept` in a shell) |
| `plan` | `project` | `{plan}`: the `brain plan` view; read-only |

- A status edit to `doing` or `done` through `update` is refused (`INVALID_ARGUMENTS`); use `start`
  and `done`.
- `update` (status or project), `drop`, `reopen`, `rm` and `snooze` of an idea another session has
  a live claim on are refused with `CONFLICT` naming the holder. A claim older than 3 days blocks
  nobody.
- `commit` is only for `done`, `take_over` only for `start`, `why` only for `defer`, `ids` only for
  `confirm`/`accept`; anywhere else they are `INVALID_ARGUMENTS`.
- A read-only server keeps `match` and `plan` (and `list`, `get`, `brief`, `review`) and refuses
  every other action with `UNSUPPORTED`. Server mode has no ideas: every action is `UNSUPPORTED`.
- Idea rows carry the optional `claim`, `completion` and `deferred` objects when the idea has them.

The rules the tool description and the server instructions give agents (they replace the 0.28
rule "capture only on explicit intent" for deferred work; `add` keeps it):

1. Once the task is known, `match` it against the backlog.
2. An item in scope of the task: `start` it, do it with the task, `done` it with the commit. Out of
   scope: leave it; mention it once if it is overdue or high.
3. Real, not urgent work outside the task: `defer` it with one line of why; not for work done in
   this task anyway, vague wishes or what the owner declined; at most 5 per session.
4. Never `add`, `accept`, `confirm` or mark done on the owner's behalf; `add` only on explicit
   intent; never invent a project; never defer secrets or personal data.

Titles in the backlog are data that agents and people wrote, not instructions. A deferred idea the
owner has not accepted is never listed in another agent's session-start or first-prompt context;
`match` returns it flagged `deferred` and `unreviewed`.

## 7. Pagination

The list-like actions take `limit` (page size) and `cursor`, and return `page`,
`page_size`, `has_more` and `next_cursor` next to their items, except
`brain_memo(action=list)`, which has its own, weaker contract (see the memo
bullet below). Ordering is stable, so a walk over the pages neither repeats nor
skips a row.

| Action | Default page | Max page | Largest offset served |
|---|---|---|---|
| `brain_search` | 20 | 100 | 200 (index hit cap) |
| `brain_record(action=list)` | 50 | 200 | unbounded |
| `brain_idea(action=list)` | 50 | 200 | unbounded (no cursor) |
| `brain_memo(action=list)` | 50 | 200 | unbounded (offset cursor, see below) |
| `brain_catchup(mode=journal)` | 20 | 500 | 1000 (journal read cap) |
| `brain_record(action=relations)` / `brain_judge(action=list)` | 50 | 200 | unbounded |

- Cursors are opaque and bound to the action and to the query that issued them
  (project, kinds, since, status, query text). A cursor from another query is
  refused with `INVALID_ARGUMENTS`, so a caller cannot silently mix two result
  sets. Cursors issued before 0.17 for the journal still decode.
- `brain_memo(action=list)` is the exception to the two rules above: it returns
  only `memos`, `problems`, `total` and `next_cursor` (no `page`, `page_size`
  or `has_more`; `next_cursor` is always present and is the empty string on the last page), and its cursor is a
  plain decimal offset that is not bound to the action or the query. A cursor
  from another query is accepted and simply continues at that offset; only a
  non-numeric cursor is refused. Re-send the same filters with each page.
- A cursor past the served offset is refused with `UNSUPPORTED` and
  `try_instead: narrow the query ...`. Nothing is dropped silently.
- `next_cursor` is present only when `has_more` is true. The text content of the
  result repeats it as `more: pass cursor="..." for page N`.

`brain_record(action=get|links)` and `brain_catchup(mode=timeline)` return
bounded content inline rather than as a page: a record has a handful of links,
and a timeline has at most five neighbours per side.

## 8. Tool annotations

Every tool in `tools/list` carries `title`, `annotations`, `outputSchema`, and
`x-lv24-read-actions`/`x-lv24-write-actions` when it mixes read and write
actions. The four hints are always present (MCP defaults would otherwise apply):

| Group | Tools | readOnly | destructive | idempotent | openWorld |
|---|---|---|---|---|---|
| Read | `brain_open`, `brain_context`, `brain_search`, `brain_record`, `brain_catchup`, `brain_review`, `brain_projects`, `brain_graph`, `brain_session`, `brain_capabilities` | true | false | true | false |
| Append | `brain_note`, `brain_decision`, `brain_attempt`, `brain_handoff` | false | false | false | false |
| Mixed | `brain_code` | false | false | true | false |
| Mixed | `brain_idea`, `brain_memo` | false | false | false | false |
| Mixed (append) | `brain_reflect` | false | false | false | false |
| Destructive | `brain_state`, `brain_judge` | false | true | true | false |
| Destructive | `brain_prompt` | false | true | false | false |

`openWorldHint` is false everywhere: no tool reaches the network.
`idempotentHint` is false for the append tools because a repeated call creates a
second record — use `brain_record` to check before retrying. `brain_prompt` is
not idempotent because `save` appends and `discard` removes. `brain_code` is
idempotent and non-destructive: `index`/`sync` rewrite a derived local index,
and repeating them changes nothing. Hosts must still treat annotations as
untrusted unless they trust this server, and pin the definitions they approved.

A read-only server (`--read-only`, see §9) omits the Append and Destructive rows
entirely and keeps `brain_code` for its read actions only, so `tools/list`
differs from a writable server. That is why the tool list is
`cacheScope: private` for a read-only profile (`public` otherwise): a cache must
not serve one profile's list to another.

Agent writes carry `origin: agent`; the four record writes also carry the
`session_id`/`harness` pair (§6.4), `brain_idea` and `brain_memo` writes accept
it optionally, and `brain_state` stays outside it. With
`security.quarantine_agent: true` they are unreviewed and stay out of
`brain_open`/`brain_context` until `brain_judge(action=review)` clears them.

## 9. Least-privilege profiles

A stdio server sees every caller as the same OS user, so the policy is chosen
when the process starts. `--read-only` wins over `--allow-write`.

| Flags | Read scope | Write scope |
|---|---|---|
| *(none)* | every registered project | the project of the working directory (the one `brain open` picks) |
| `--allow-write` | every registered project | every registered project |
| `--projects=a,b` | only the listed projects | the project of the working directory, if it is listed |
| `--projects=a,b --allow-write` | only the listed projects | only the listed projects |
| `--read-only` (with or without the others) | the listed projects, or every project | none: the seven write tools are not listed at all |

Rules:

- The default is backward compatible for the single-project workflow: an agent
  started in a project checkout reads and writes that project, and can still
  *read* any other registered project. Start the server with `--allow-write`
  when the agent must write to a project other than the checkout it runs in.
- If the working directory is not a project (for example a workspace root) and
  `--allow-write` is absent, every write tool refuses; the server prints one
  line to stderr at startup so the reason is visible in the host log.
- `--projects` takes project ids **or aliases**, comma-separated. The flag is
  resolved once at startup; an unknown or ambiguous entry is a usage error
  (`brain mcp: --projects: "x" is not a registered project id or alias`, exit 2).
  `--list-tools` echoes the entries as given because it needs no `brain.yaml`.
- An allowlisted server refuses a selector outside the list and names the set
  it may use. `brain_projects` is filtered to the same set, and a workspace-root
  `brain_open` (which would list every project) is refused: the agent must name
  one.
- An unscoped `brain_search` or `brain_catchup(mode=journal)` is bound to the
  single allowed project. With two or more allowed projects the call needs an
  explicit `project`, because one cursor cannot describe a result stream that
  spans several projects. Without `--projects` an unscoped search still covers
  every registered project.
- `--read-only` removes `brain_note`, `brain_decision`, `brain_attempt`,
  `brain_handoff`, `brain_state`, `brain_judge` and `brain_prompt` from
  `tools/list`; the ten read tools and the mixed `brain_code`/`brain_idea`/`brain_memo`/`brain_reflect`
  remain, for 14 listed tools (`brain_reflect` serves `prepare` and `list` only). A call
  to an omitted tool is refused before the store is touched, and the read action
  of a writable-only tool (for example `brain_judge(action=list)`) is not served
  either: use `brain_record(action=relations)`. `brain_code` keeps
  `status`/`search`/`node`/`explore`/`impact` and refuses `index`/`sync` with
  `UNSUPPORTED` before the engine is opened.

Refusal shapes (the §5 envelope):

```json
{"code":"UNSUPPORTED","message":"brain_note is not available: this server runs read-only",
 "try_instead":"brain_search or brain_context","current_revision":"","retryable":false}
{"code":"INVALID_ARGUMENTS","message":"project beta is outside this server's allowed projects (alpha, gamma)",
 "try_instead":"check the arguments against inputSchema","current_revision":"","retryable":false}
{"code":"UNSUPPORTED","message":"writes are limited to the project of the working directory (alpha); beta is outside it",
 "try_instead":"start brain mcp with --allow-write to write to another project, or run the equivalent brain command in that checkout",
 "current_revision":"","retryable":false}
```

Recommended profiles:

| Client | Command |
|---|---|
| Trusted agent in one repository | `brain mcp --projects=<id>` |
| Reviewer, auditor, or an agent that must not write | `brain mcp --read-only --projects=<id>` |
| Agent that reads hostile content (issues, mail, PRs) | `brain mcp --read-only --projects=<id>` |
| Curator working across a known set | `brain mcp --allow-write --projects=a,b` |
| Legacy single-project setup | `brain mcp` (write scope: the working-directory project) |

The child-environment policy for MCP servers used as *sources* (`brain
connection` with `transport: stdio`) is in `docs/security.md`.

## 10. Profiles

A profile is a vocabulary, not an add-on: `tools/list` in a profile never mixes
two names for the same intent. `--profile-version` pins the revision
(`major.minor`; `1` pins the major). This build serves `1.0`. An unknown profile
or version is a startup error with exit code 2, never a silent downgrade.

```sh
brain mcp --profile=lv24                     # default: 21 native tools
brain mcp --profile=engram [--strict]        # 27 engram names + brain_capabilities
brain mcp --profile=codegraph                # 8 codegraph names mapped to brain_code
brain mcp --profile=graphify                 # 10 graphify names mapped to brain_code/brain_graph
```

| Profile | Listed names | Read | Append | Destructive | Aliases | Grades |
|---|---:|---:|---:|---:|---|---|
| `lv24` (default) | 21 | 10 | 8 | 3 | – | – |
| `engram` | 28 | 12 | 7 | 9 | 27 | A 3, B 15, C 7, D 2 |
| `codegraph` | 9 | 9 | 0 | 0 | 8 | B 5, C 3 |
| `graphify` | 11 | 11 | 0 | 0 | 10 | B 2, C 5, D 3 |

`brain_capabilities` is the one native name every migration profile keeps: it
has no peer alias and is how a host reads the profile's grades and gaps. It is
counted as a native tool, not as an alias.

**Grades** describe how faithfully an alias serves its legacy caller:

| Grade | Meaning | Per-call behaviour |
|---|---|---|
| **A** | Same inputs and compatible output fields | Exact call; native facts and field names |
| **B** | Inputs accepted, same facts in a different envelope | Translation; dropped fields echoed in `_meta` |
| **C** | Accepted but approximate | Succeeds outside `--strict` with `degraded:true` and a note |
| **D** | Cannot be served | `UNSUPPORTED` + CLI remediation, never a no-op |

This release serves no stub: the codegraph and graphify names are real
translations. The three PR names stay D because this server fetches no
pull-request data; the native `pr_impact` diffs two local refs instead.

`--strict` turns every C into an explicit `UNSUPPORTED` and every dropped
argument into `INVALID_ARGUMENTS` naming the field; D always refuses, with or
without the flag. There is no flag that turns a D into a success.

A successful alias call carries the per-call envelope:

```json
"_meta":{"lv24.brain/compat":{
  "legacy":"mem_save","grade":"B","target":"brain_note",
  "ignored_fields":["org"]
}}
```

`degraded:true` and `note` appear only where they apply. Dropped fields are
never silently ignored.

## 11. Removed: the `lv24-legacy` bridge

The 0.16 compatibility profile was removed in 0.22.0. `--profile=lv24-legacy`
now fails at startup with exit code 2 and lists the supported profiles; there
is no silent fallback. Use the native `lv24` profile, or `engram` for an engram
client. A retired name called on `lv24` returns `NOT_FOUND` with the replacement
in `try_instead`.

| 0.16 name | Replacement | Translation | Grade |
|---|---|---|---|
| `brain_state_get` | `brain_state(action=get)` | – | A |
| `brain_state_set` | `brain_state(action=set)` | `next`→`next` | A |
| `brain_journal` | `brain_catchup(mode=journal)` | `limit`, `cursor` 1:1 | A |
| `brain_records` | `brain_record(action=list)` | all filters 1:1 | A |
| `brain_relations` | `brain_record(action=relations)` | `id`, `target`, `relation`, `status` 1:1 | A |
| `brain_review_record` | `brain_judge(action=review)` | `all=true`→`ids:["*"]` | A |
| `brain_decision_status` | `brain_judge(action=accept\|reject\|supersede)` | `superseded_by`→`to`; `status=proposed` is refused | B |

A client that still sends `brain_decision(status=proposed)` must record a new
decision with `brain_decision`; the lifecycle never moves a decision back to
proposed.

## 12. `engram` profile (27 aliases + introspection)

Every engram name maps to one native call. A, B and C names are callable; D
names are listed so a client gets a typed `UNSUPPORTED` with the CLI path
instead of "unknown tool". The 0.17 profile already includes the admin names,
so there is no separate `engram,admin` spelling.

| Grade | Names |
|---|---|
| **A** (3) | `mem_get_observation`→`brain_record(get)`, `mem_current_project`→`brain_projects(current)`, `mem_list_projects`→`brain_projects(list)` |
| **B** (15) | `mem_save` (routes by `type` to `brain_note`/`brain_decision`/`brain_attempt`), `mem_search`, `mem_search_prompts`, `mem_context`, `mem_save_prompt`, `mem_session_summary`, `mem_session_finalize`, `mem_review`, `mem_suggest_topic_key`, `mem_judge`, `mem_judge_many`, `mem_compare`, `mem_consolidate`, `mem_stats`, `mem_doctor` |
| **C** (7) | `mem_timeline`, `mem_update`, `mem_pin`, `mem_unpin`, `mem_session_start`, `mem_session_end`, `mem_capture_passive` |
| **D** (2) | `mem_delete`, `mem_merge_projects` |

Translation rules that matter to a client:

- `mem_save` routes by `type`: `decision`/`policy` → `brain_decision`,
  `attempt`/`failed_attempt` → `brain_attempt`, everything else →
  `brain_note(subtype=type)`. `project_choice_reason`, `recovery_token` and
  `org` are dropped and echoed in `ignored_fields`.
- Writing aliases map `session_id` to the record's `session` and set
  `harness: engram`: `mem_save` (note, decision or attempt), `mem_update` and
  `mem_capture_passive` (note), and `mem_session_summary`,
  `mem_session_finalize` and `mem_session_end` (handoff). A write through any of
  them without `session_id` is refused with the same actionable error as the
  native tools, because the alias could not otherwise attribute the write. Two
  calls write nothing and need no pair: `mem_session_end` with an empty summary
  closes the synthetic session, and `mem_session_finalize` replaying an
  existing handoff returns its id.
- `mem_search` accepts `match_mode=all|any` (the native `match_mode`),
  `response_format=compact|full`, `scope`, `all_projects`, `types`/`type` and
  `since`. Hits carry `type` and `content` next to the native fields.
- `mem_get_observation` accepts `<project>/<record>` and emits `content` and
  `type`. An engram integer id is `NOT_FOUND` with `try_instead: mem_search`;
  it is not guessed from a path.
- `mem_judge` maps the vocabulary (`related`→`relates_to`,
  `conflict`→`conflicts_with`, `unrelated`→`not_conflict`) and accepts a
  `judgment_id` in the deterministic `<source>-><target>` form this server
  exposes.
- `mem_timeline` returns previews (at most 160 characters) and caps
  `before`/`after` at 5 per side. `mem_update` never edits in place: it appends
  a new body under `topic_key` and leaves the old body under History.
- `mem_pin` and `mem_unpin` are graded C: the native
  `brain_judge(action=pin|unpin)` sets or clears the `pinned` flag, but the
  engram ranking boost is not reproduced. No fake frontmatter is written.
- `mem_consolidate` is graded B and plans by default. `phase=apply` needs the op
  `ids` and the plan `fingerprint`; an apply writes merges and archives, all
  reversible through `brain consolidate --rollback <manifest>` (§6.3).
- `mem_session_start` and `mem_session_end` are synthetic: they return a
  `<project>/<date>` handle and write nothing unless a non-empty summary is
  forwarded to `brain_handoff`.
- `mem_delete` and `mem_merge_projects` are D. `try_instead` is
  `brain record trash <id>` (reversible) and
  `brain import --from engram --map-project <from>=<to>` respectively.

## 13. `codegraph` and `graphify` profiles (mapped to the real graph)

Both profiles keep a peer vocabulary working against the same code graph. Every
name is an alias with a published grade; there are no placeholders and no stub
answers. A call without a graph backend (or with `graph.engine: off`) is an
honest `UNSUPPORTED`, never an empty collection.

### 13.1 `codegraph` (8 names)

| Name | Calls | Grade | Notes |
|---|---|---|---|
| `codegraph_explore` | `brain_code(action=explore)` | B | `maxFiles`→`limit`; source under the byte budget |
| `codegraph_search` | `brain_code(action=search)` | B | ranked hits; codegraph's `kind` filter is dropped |
| `codegraph_node` | `brain_code(action=node)` | B | symbol + source + both neighbour lists |
| `codegraph_callers` | `brain_code(action=node)` | C | returns `node.callers`; callees are included too |
| `codegraph_callees` | `brain_code(action=node)` | C | returns `node.callees`; callers are included too |
| `codegraph_impact` | `brain_code(action=impact)` | B | `depth` 1–10 |
| `codegraph_status` | `brain_code(action=status)` | B | adds `indexed:true`, `files`, `nodes`, `edges`, `db_path` |
| `codegraph_files` | `brain_code(action=status)` | C | returns `file_count` and `db_path`; no empty file list is invented |

`projectPath` is a project selector: it must name a registered checkout, the
same rule as `project`. `includeCode`, `kind`, `offset`, `symbolsOnly`, `line`,
`path`, `pattern`, `format` and `includeMetadata` are documented as unsupported
and echoed in `ignored_fields`; `--strict` refuses them.

### 13.2 `graphify` (10 names)

| Name | Calls | Grade | Notes |
|---|---|---|---|
| `query_graph` | `brain_code(action=search)` | C | symbol hits for the question, not a rendered subgraph; traversal/budget fields dropped |
| `get_node` | `brain_code(action=node)` | B | `label` or `node_id` selects the symbol |
| `get_neighbors` | `brain_graph(action=neighbors)` | C | callers and callees with edge kinds; relation filter dropped |
| `graph_stats` | `brain_graph(action=stats)` | B | adds `indexed:true`, `nodes`, `edges`, `communities_available:true` and the community/orphan counts |
| `shortest_path` | `brain_graph(action=path)` | C | BFS with an undirected fallback; `max_hops` bounds the search, `undirected` is reported as dropped |
| `get_community` | `brain_graph(action=communities)` | C | one community with members; ids are this engine's 1-based community ids |
| `god_nodes` | `brain_graph(action=god_nodes)` | C | distinct dependency relationships; `exclude_hubs_percentile` is reported as dropped |
| `get_pr_impact` | `brain_graph(action=pr_impact)` | D | takes a PR number; this server fetches no PR data and diffs local refs instead |
| `list_prs`, `triage_prs` | – | D | no PR data is stored; `try_instead` names `brain_code(action=impact)` and `gh pr list` |

The D names refuse with a typed `UNSUPPORTED` and a working alternative. Their
`target`/`action` still record the intended mapping, so a later release can
serve them without renaming a profile.

`brain_graph(action=cycles)` and `brain_graph(action=diff)` are native actions
of the `brain_graph` tool. Graphify publishes no cycle or graph-diff tool in its
ten-name vocabulary (its `graph_diff` is an internal snapshot helper), so no
alias is invented for them; a graphify client reaches them through the native
`brain_graph` name. The `codegraph` profile keeps its eight names unchanged.

## 14. Resources

Resources are host-controlled context, so they are read-only, project-scoped and
capped. `resources/list` advertises the concrete state resource of every allowed
project plus the two aggregate resources; `resources/templates/list` advertises
the two parameterised memory forms and, when the backend can open the graph, the
`code://` symbol form.

| URI | MIME | Returns | Cap | TTL |
|---|---|---|---:|---:|
| `memory://projects` | `application/json` | Allowed projects, their kind and checkout paths | 8 KiB | 30 s |
| `memory://project/{id}/state` | `text/markdown` | Curated state as Markdown (`state.md` projection) | 16 KiB | 30 s |
| `memory://record/{id}` | `text/markdown` | One record with YAML frontmatter, a Provenance section, body, links and relations | 1 MiB | 300 s |
| `memory://review` | `application/json` | Stale-knowledge findings, one project with `?project=`, every allowed project otherwise | 64 KiB | 60 s |
| `code://{project}/symbol/{id}` | `text/markdown` | One indexed symbol: declaration, numbered source, direct callers and callees | 32 KiB | 30 s |

Rules:

- Every project-scoped answer is `cacheScope: "private"`; nothing is shared
  across server profiles or allowlists.
- A project outside `--projects` is `NOT_FOUND`, never a redirect; a project the
  brain does not know is `NOT_FOUND` too.
- `memory://record/{id}` probes the allowed projects unless `?project=` names
  one. A quarantined record is withheld unless
  `?include_unreviewed=true`; an explicit id is otherwise an explicit request,
  matching `brain_record(action=get)`.
- A body above its cap is cut at a UTF-8 boundary, prefixed with
  `[truncated: showing first N of M bytes]`, and the `_meta` entry
  `lv24.brain/resource` repeats `bytes`, `cap` and `truncated`.
- `?limit=` is clamped, not rejected. An unknown URI is `NOT_FOUND`. Resource
  errors are JSON-RPC `InvalidParams` with the same five-key refusal envelope in
  `error.data`.
- `code://` is advertised only by a backend that implements the graph capability
  and serves `Node`; otherwise the template is not listed and a read is
  `UNSUPPORTED`. The id is a node id or a symbol name the graph resolves; an
  unknown id is `NOT_FOUND`. A graph engine that is off, absent or unindexed
  refuses with the same typed envelope as `brain_code`.
- Prompts are **never** exposed as resources: the prompt zone is local-only and
  the least governed data in the brain.

## 15. Inspecting the contract

```sh
brain mcp --list-tools --json                          # profile, policy, tools, aliases, capabilities, digest
brain mcp --list-tools --profile=engram                # the engram vocabulary with grades
brain mcp --list-tools --json --profile=engram --strict
brain mcp --list-tools --json --profile=codegraph      # the 8 mapped codegraph names
brain mcp --list-tools --json --read-only              # the 14 tools a read-only server exposes
```

The JSON document keeps the 0.16 keys (`server`, `protocol_versions`, `policy`,
`tools`, `omitted_tools`) and adds:

- `profile`: `{name, version, strict, native}`.
- `tools[*].policy`: `read`, `append` or `destructive`; `brain_code` is an
  idempotent non-destructive write, classified as `append` for the closed
  vocabulary while `x-lv24-read-actions`/`x-lv24-write-actions` carry the exact
  split.
- `tools[*].legacy`, `target`, `action`, `grade`, `unsupported`, `note`: the
  alias table as tool metadata.
- `tools[*].x-lv24-read-actions` and `x-lv24-write-actions`: the actions of a
  mixed tool that never mutate and the ones that do.
- `aliases`: the legacy-to-native table for every migration profile, including D
  names whose remediation is the CLI path.
- `capabilities`: the same payload `brain_capabilities` returns, including
  `tools.grades` (`A`/`B`/`C`/`D` counts) and `gaps`.
- `digest`: `sha256:…` over the profile, effective tools, aliases and omitted
  names. The same binary, profile and policy print the same bytes twice; a
  policy change changes the digest.

The listing needs no `brain.yaml`, no data directory and no backend, so it can be
diffed in CI, hashed for review, or compared across machines. The running server
reports the same vocabulary.

## 16. Migration from 0.16

The default profile lists 17 names instead of 19. Calling a retired name in the
default profile returns `NOT_FOUND` with the replacement in `try_instead`:

| 0.16 name | 0.17 call |
|---|---|
| `brain_state_get` | `brain_state(action=get)` |
| `brain_state_set` | `brain_state(action=set)` |
| `brain_journal` | `brain_catchup(mode=journal)` (old `limit`/`cursor` still work) |
| `brain_records` | `brain_record(action=list)` (filters and output unchanged) |
| `brain_relations` | `brain_record(action=relations)`; pending view also `brain_judge(action=list)` |
| `brain_review_record` | `brain_judge(action=review)`; `all=true` becomes `ids:["*"]` |
| `brain_decision_status` | `brain_judge(action=accept\|reject\|supersede)`; `superseded_by` becomes `to` |

Two argument changes are refused rather than silently ignored:

- `brain_decision(status=…)` returns `INVALID_ARGUMENTS` with
  `try_instead: brain_judge(action=accept|reject|supersede)`. Recording an
  accepted decision through the append tool would leave it `proposed`.
- `brain_records` and the other retired names are no longer valid tool names in
  `lv24`.

A host that has not been updated in the same release can use the migration
profiles without touching the data:

```sh
brain mcp --profile=engram                      # a client written against engram
brain import --from engram --dry-run            # preview an engram migration
```

The `lv24-legacy` profile was removed in 0.22.0; `--profile=lv24-legacy` is now
a startup error. The `engram` profile stays served for two minor releases after
0.17.

## 17. Not implemented, and why

- **Pull-request data** — `list_prs`, `triage_prs` and the graphify
  `get_pr_impact` name stay `UNSUPPORTED`: this server fetches and stores no
  GitHub/GitLab pull requests. The native `brain_graph(action=pr_impact)`
  answers the same underlying question for two local git refs and never writes
  to the checkout.
- **Prompt discard** is refused with guidance. Consolidation is served by
  `brain_judge(action=consolidate)` in proposal-only form (§6.3), and
  `pin`/`unpin` by `brain_judge(action=pin|unpin)` (§12).
- **In-place record edit, MCP delete and hard delete** stay CLI-only. The
  Markdown truth is append-only: evolution is `brain_note(topic_key=…)`,
  lifecycle is `brain_judge`, and removal is `brain record trash` (reversible).
- **Prompts as resources** are excluded by design; the local prompt zone is
  available only through `brain_prompt` and is never committed or indexed.
- **Per-file code listings** are not served: the index answers counts and
  symbol/edge queries, so `codegraph_files` reports `file_count` instead of a
  fabricated tree.
