# Program 2026-12: sessions, reflection, unified memory, corporate server, console, datasets

- Date: 2026-12-06
- Status: **approved by the owner 2026-12-06**: Q1–Q10 of §7 answered with the recommended
  option in every row; phase P0 started the same day
- Baseline: engine `0.29.0` (`main` = `96222bd`), desktop `1.9.0`, local index schema 11,
  Postgres schema 11, MCP profile `lv24` with 19 tools
- Input: owner brief 2026-12-06 (audit the product, formalise the ideas into specs agents can
  implement, propose extra features)
- This file is the entry point. It holds the audit, the map from each owner idea to a spec, the
  phase plan and the decisions the owner must make. The designs are in the sibling files listed below.

| Spec | File | Topic |
|---|---|---|
| S1 | `2026-12-06-s1-sessions-and-capture-design.md` | Session as a record, machine identity, wider hooks |
| S2 | `2026-12-06-s2-reflection-takeaways-design.md` | Positive/negative takeaways before a session is recorded |
| S3 | `2026-12-06-s3-unify-foreign-memory-design.md` | Import from other memory and vector stores, optional embeddings, graph export |
| S4 | `2026-12-06-s4-corporate-server-design.md` | Super-admin, private visibility, machines, server parity |
| S5 | `2026-12-06-s5-web-console-design.md` | Web console in Docker: admin pages, logs, graph page |
| S6 | `2026-12-06-s6-datasets-design.md` | Training datasets from personal and corporate brains |
| S7 | `2026-12-06-s7-killer-features.md` | Ranked feature proposals |
| S8 | `2026-12-07-s8-rag-consolidation-design.md` | Moving every project's RAG and agent memory into one brain: stages, tests, engine gaps (added 2026-12-07) |

## 1. Audit method

Five read-only passes over the code and docs on 2026-12-06 (server and access control; hooks and
capture; search, graph and import; old plans and audits; desktop and docs site). Key claims were
re-checked against the source by the orchestrator: role set (`internal/domain/user.go:9-11`),
migration list (`internal/adapters/postgres/migrations/` ends at `0011`), hook hosts
(`cmd/brain/agenthooks.go:38`), hook input (`cmd/brain/session.go:43-51`), connector contract
(`internal/ports/ingestion.go:61-69`), machine id (`internal/config/config.go:65-69`).

Not verified, treat as assumptions until an implementer reads the code: behaviour of
`internal/app/relations.go` in server mode; the digest → proposal → promote code path; whether any
MCP tool path bypasses the HTTP access checks in server mode.

## 2. What exists against what the owner asked for

| # | Owner idea | Exists today | Gap | Spec |
|---|---|---|---|---|
| 1 | Pull vector knowledge out of other databases and unify it in one store | `brain migrate --from engram`; LvEF import (brain to brain only); 15 connector sources into a raw zone; `folders` reads Obsidian/Logseq; dedup primitives (content hash, simhash, `record merge`) | No importer for any vector store or other memory product. No embeddings, no vector column, no hybrid search (explicit non-goal until now). `domain.Item` cannot carry a vector | S3 |
| 2 | Run as a server that remembers the machines connected to it | Single-node server, Postgres, JWT + refresh, API tokens with scopes, OIDC, audit log, SSE. `machine_id` exists only in `brain.yaml` for path provenance | No machine registry, no per-machine token, no hostname server-side, no work-session table | S4 (+S1) |
| 3 | Roles: users see only their own sessions; admin and super-admin see everything | Roles `admin`/`member`/`viewer`; project roles `viewer`/`member`/`maintainer`; `created_by` gates edit and delete only | No `superadmin`. No private visibility: a member reads every record of a project they can open. Sessions are not an entity | S4 |
| 4 | Convenient web interface deployed in Docker; admins configure and read logs | Compose file with server + Postgres. `GET /v1/audit` for admins | No web UI at all (no embedded frontend, no static files). No settings store. No log view | S5 (+S4) |
| 5 | Graphs: global and per user for admins, own graph for a user, drawn on a separate web page | Relations stored in frontmatter and projected to SQLite; analytics over the code graph through MCP `brain_graph` | No graph on the server (no relations table, no route). No graph route in `localapi-v1`. No graph view in the desktop. No graph export format | S5 (+S3, S4) |
| 6 | Better hooks for automatic recording | SessionStart/SessionEnd for Claude Code, +Stop for Codex, OpenCode plugin (idle/deleted/disposed). Auto handoff, `Decision:` lines become proposed decisions, journal rows, git post-commit event | No PreCompact, UserPromptSubmit, PostToolUse. Prompts are never captured automatically. Transcript is read only for the last assistant message. Three harnesses only. Hooks cannot reach a server when it is offline | S1 |
| 7 | The model draws useful and negative takeaways before the session is recorded | Nothing. Reflection exists only as CAP-2 in `docs/spec-0.27-honest-retrieval.md` | No takeaway kind, no reflection step, no feedback or outcome field anywhere | S2 |
| 8 | Collect a training dataset from a personal and a corporate brain | LvEF export (JSONL, not a training format) | No chat, instruction or preference format. Export does not redact. No PII detection. No consent model | S6 |
| 9 | Killer features | 15 K-items from `docs/audit-2026-11-28.md` are unbuilt | — | S7 |

## 3. Earlier plans this program picks up or leaves alone

| Earlier item | Source | Fate in this program |
|---|---|---|
| CAP-1 PreCompact deterministic capture | `docs/spec-0.27-honest-retrieval.md` | Built in S1 |
| CAP-2 reflection as a proposal | same; `docs/idea-scan-2026-11.md` #18 | Built in S2 |
| Embeddings as a derived, rebuildable sidecar | `ideas/_audit/12-tech-embeddings.md`; `tmp-research/D-landscape.md` §9 | Built in S3 behind an eval gate |
| Importers for other memory tools, raw zone first | `ideas/_audit/13-import-interop.md` | Built in S3 |
| Record to code-symbol bridge (WB-3.5) | `ideas/_audit/00-EXECUTIVE.md` §6.4 | S7 K-04 |
| Relation neighbour navigation | `docs/status.md` known gaps | S3 (graph export) and S5 (graph page) |
| Server-mode ideas and memos | `docs/status.md` roadmap | Deferred; listed in S4 §11 |
| Server Markdown import/export | `docs/status.md` known gaps | S4 WP8 (LvEF over the API) |
| CLI OIDC login | `docs/status.md` known gaps | S4 WP3 (device login) |
| MCP-client ingestion (`brain connect`) | `tmp-research/D-landscape.md` §10 | S7 K-09 |
| Scheduled digest, proposal merge/trash | `docs/status.md` known gaps | S7 K-12 |
| K2 global hotkey, K7 commit trailer, K8–K20 | `docs/audit-2026-11-28.md` | S7 backlog table |
| Multi-replica server, server auto-update | `docs/status.md` | Not in this program |
| `lv24-ideas` merge driver, OS-level reminders, live calendar subscription | `docs/status.md` roadmap | Not in this program |

## 4. Earlier non-goals this program changes

Each line is a deliberate change of direction and needs the owner's sign-off (§7).

| Earlier position | Source | New position | Why it stays safe |
|---|---|---|---|
| No embeddings or vector stores | `docs/spec-0.27-honest-retrieval.md:12`; `docs/idea-scan-2026-11.md` | Optional embedding sidecar, off by default | Derived and rebuildable; lexical search stays the default and the fallback; ships only if `brain eval` does not regress |
| No LLM extraction in the write path | `docs/idea-scan-2026-11.md` | Reflection runs in the calling agent, or in an opt-in background worker | Never blocks a write; output is always a proposal; the engine binary still needs no model |
| No stored session content; no machine field | `docs/superpowers/specs/2026-11-29-session-attribution-design.md` §2 | Session metadata is a record; transcript capture is opt-in and stays machine-local unless the server policy allows upload | Default capture level stores no prompt text and no transcript |
| Whether server mode is a product target was left open | `docs/audit-2026-11-17.md` §0.26 | Server mode is the corporate variant | Git mode stays the default for one person |
| Local API is not a browser surface | `docs/ARCHITECTURE.md` §8 | Unchanged. The console talks to the server API only | No change to `localapi-v1` trust rules |

Positions that do **not** change: no CRDT, no multi-tenant SaaS (one organisation per server), no
billing, no force-push, forward-only migrations, `localapi-v1` additive only, MCP stdout
protocol-only, no decay or TTL deletion of records.

## 5. Problems found during the audit

| # | Finding | Evidence | Action |
|---|---|---|---|
| F1 | `brain search` is slow on the owner's Windows machine: one run took 39.6 s (the eval baseline p95 is 1.53 ms); two runs started together did not return within 120 s. Diagnosed the same day: with the `index/dirty` marker set, `SearchWithReport` runs a full `Reindex` before answering (`internal/app/search.go:266`, `internal/app/indexrepair.go:56-62`): every project, 17,763 raw connector files and an index compaction, on a 260 MB `brain.db`. Nothing serialises the repair, so two searches reindex at once. Once the marker was cleared the same query took 116 ms. Second defect: `indexed_from` is stamped only by a full reindex (`internal/app/index.go:233-246`), so after any local write and sync `brain open` and `brain doctor` report the index as stale although it is complete | Session 2026-12-06: stopwatch around `brain search "server roles" --project lv24-brain` before and after the repair | Done 2026-12-06 (P0 package A, not committed, not installed): a repair writes only documents whose fingerprint changed, compacts only after 2,000 changed documents, runs in one process at a time (`index/repair.lock`; other searches answer from the existing index with a notice), and sync moves the freshness stamp across its own commits. Measured on a copy of the owner's data directory (20,585 files, 248 MB index): search with the marker set 32.4 s before, 9.7–10.4 s after (29.0 s on the first run, which seeds the fingerprints); search without the marker 143 ms and 164 ms. What is left of the 10 s is reading every source file; skipping unchanged files by size and modification time is the next step and is not done. Known limit: a hand edit without a commit is not seen by the freshness report |
| F2 | The stock Compose file does not pass `BRAIN_OIDC_GROUPS_CLAIM`, `_SCOPES`, `_DEFAULT_ROLE`, `_GROUP_ROLES`, `_ALLOW_SIGNUP`; `.env.example` does not list them. Group-to-role mapping is unreachable from the documented deploy | `deploy/docker-compose.yml:33-55`, `internal/server/config.go:374-401` | Done 2026-12-06 (P0 package B, not committed): the five variables plus `BRAIN_ACCESS_TTL` and `BRAIN_REFRESH_TTL` pass through Compose and are listed in `.env.example` and `docs/deploy.md`. Still not passed: `BRAIN_AUDIENCE`, `BRAIN_SSE_HEARTBEAT`, `BRAIN_SSE_RETRY`, `BRAIN_SHUTDOWN_TIMEOUT`, `BRAIN_MAX_BODY_BYTES`, `BRAIN_CONNECTOR_TIMEOUT` (S4 WP7) |
| F3 | Docs site states Postgres schema 10 and 9 on one page; the code is at 11 | `lv24-brain-docs/docs/server/index.md:252`, `:597` | Done 2026-12-06 (P0 package B, not committed): 21 pages in en, ru and zh state schema 11 and migrations through `0011_record_attribution.sql`; `npm test`, `npm run lint` and `npm run docs:build` pass. The site is not deployed yet |
| F4 | `docs/status.md` says there is no server-side Markdown import/export; `docs/architecture-deep.md` §5 and `docs/product-design.md` §5 say it is available | those files | Checked in code 2026-12-06: both were imprecise. The server has no exchange route, but `brain export`/`brain import` run in server mode through the API for notes, decisions, attempts and handoffs (`cmd/brain/exchange.go:40,101`, `internal/adapters/httpclient/store.go:315-354`). All three docs and the docs site now say so |
| F5 | Export and import run no redaction; redaction happens only at write time and has no PII patterns | `internal/exchange` (no `redact` calls), `internal/redact/redact.go:17-76` | S6 WP1 |
| F6 | Open findings of `docs/audit-2026-11-28.md` (#2, #3, #5–#10, E1, P2 #15/#21/#27/#28) and six P1 items of `docs/audit-2026-11-17.md` have no fix evidence in release notes | those audits | Verified against the code 2026-12-06, see §5.1. Fixing the remaining items is not part of this program's scope |
| F7 | The working checkout is on `feat/0.29-session-attribution`, whose tree equals `main` | `git diff --stat main HEAD` is empty | Done 2026-12-06: checkout is on `main`, the branch is deleted |

### 5.1 F6: earlier audit findings checked against the code (2026-12-06)

Read-only pass at engine `96222bd` (0.29.0) and desktop `304235c`. A verdict rests on the code
path, not on a doc statement. Tests were not re-run.

| Audit | Checked | Fixed | Partial | Open | Cannot tell |
|---|---|---|---|---|---|
| `docs/audit-2026-11-28.md` (#2, #3, #5–#10, E1, #15, #21, #27, #28) | 13 | 10 | 3 | 0 | 0 |
| `docs/audit-2026-11-17.md` (22 P1 items and races R1–R3) | 25 | 12 | 8 | 3 | 2 |

Still open or partial, by weight:

| Item | State | What remains |
|---|---|---|
| 11-17 #11 IMAP key includes UIDVALIDITY | Open | A UIDVALIDITY reset re-ingests the mailbox; no Message-ID dedupe (`internal/adapters/imap/source.go:263-265`) |
| 11-17 #17 git sync conflicts in Desktop | Open | Conflict paths are listed, there is no resolve action (`GitSyncPage.tsx:97-115`) |
| 11-17 #22 no refresh on window focus | Open | Only the capture and notes windows listen for focus |
| 11-17 #9 `publish shared` | Partial | Prints tracked counts, has no `--yes` gate (`cmd/brain/connection.go:521-575`) |
| 11-17 #13 hook liveness | Partial | Agent hooks log to `hooks.log`; the git post-commit hook still discards output (`cmd/brain/hooks.go:262`). Covered by S1 |
| 11-17 #3 prompts | Partial | Import is opt-in; prompts are not in the exchange bundle. Covered by S1 capture levels and S6 |
| 11-17 #2 exchange idempotency | Partial | Whole-second normalisation only for idea and memo kinds |
| 11-17 #1, #10, #15, #18 | Partial | Trash resurrection on engram re-import not traced; `ConnectionCodeUnavailable` still maps to 500; Codex hooks need manual re-approval after a trust-hash change; project rail not inspected |
| 11-17 #8, #19 | Cannot tell | Needs `git ls-files` of the data repository; needs a look at the state draft reset in the UI |
| 11-28 #28 unsigned installer | Partial | No SmartScreen or Gatekeeper guidance in the en, ru, zh user docs |
| 11-28 #9, #8 Desktop 1.8.0 release | Partial | The 1.7.2 to 1.8.0 upgrade check is still listed as pending; the published 1.8.0 release body was not checked |

## 6. Phases

Version numbers are proposals. Each phase is one engine release with its docs (README, `docs/*`,
the docs site in en/ru/zh, release notes) in the same cycle.

| Phase | Release | Content | Depends on | Size |
|---|---|---|---|---|
| P0 | 0.29.x | F1–F4, F7; audit verification pass F6 | — | S |
| P1 | 0.30 | S1: session record, machine identity, event log, new hook events, more harnesses | P0 | L |
| P2 | 0.31 | S2: takeaway kind, `brain_reflect`, review flow, injection into context | P1 | L |
| P3 | 0.32 | S3: memory importers, embedding sidecar, hybrid search behind the eval gate, graph export, local graph route | P0 | XL |
| P4 | 0.33 | S4: super-admin, visibility, machines, sessions/takeaways/relations/proposals in Postgres, settings, read audit, client outbox | P1 for sessions; P2 for takeaways | XL |
| P5 | 0.34 | S5: console SPA, graph page, admin pages, logs, one Docker image | P4 API frozen | XL |
| P6 | 0.35 | S6: dataset recipes, PII pass, consent, CLI and server job, console page | P2; P4 for the server half | L |
| P7 | later | S7 picks | per item | — |
| P8 | 0.32.x for the engine half; operations per store | S8: verify and bulk promotion, parity eval on a real corpus, missing sources by inventory, staged migration of each store with recorded numbers, cutover of the old MCP servers | P3 released and installed; server vectors need P4 | L |

Tracks that can run side by side once P0 is done:

- Track A (engine, local and git): P1 → P2 → local half of P6.
- Track B (server): S4 WP1–WP3 (roles, visibility, machines) need nothing from P1 and can start
  with it; S4 WP4–WP6 wait for the S1 and S2 domain types.
- Track C (unify): P3 touches the connector and index packages only and is independent of A and B.
- Track D (console): scaffold against a mocked OpenAPI as soon as S4 §6 is approved; wire to the
  real API when P4 lands.
- Track E (consolidation): the S8 engine packages WP1, WP2 and WP5 touch `cmd/brain`, the unify
  use case and `eval`; the per-store migration is operations work on the owner's machines and
  starts only after 0.32 is released and installed.

Shared-file hot spots, one owner per wave: `internal/mcpserver/{profile,catalog,tools}.go`,
`cmd/brain/main.go`, `internal/adapters/localapi/openapi.json`, `internal/adapters/httpapi/api.go`,
`internal/adapters/postgres/postgres.go` (`SchemaVersion`), `internal/adapters/sqliteindex/schema.go`.

Postgres migration numbers reserved in landing order (renumber at integration if a wave lands out
of order; never edit an applied migration):

| Number | Adds | Spec |
|---|---|---|
| 0012 | `superadmin` role | S4 |
| 0013 | record `visibility` | S4 |
| 0014 | `machines`, token to machine link | S4 |
| 0015 | `work_sessions`, `session_events` | S4 |
| 0016 | `server_settings`, `access_audit` | S4 |
| 0017 | `relations` | S4 |
| 0018 | `takeaways` | S4 |
| 0019 | `proposals` | S4 |
| 0020 | `dataset_jobs`, user dataset consent | S6 |
| 0021 | vectors (only if S3 §8 is approved for the server) | S3 |

### Progress table (update after every wave)

The versions planned as 0.29.1, 0.30, 0.31 and 0.32 were published as one release, 0.32.0
([release notes](../../release-0.32.0.md)). The versions planned as 0.33 and 0.34 (S4, S5, S6
and S9) are released as one release, 0.34.0 ([release notes](../../release-0.34.0.md)).

| Phase | Status | Details |
|---|---|---|
| P0 fixes | 🔄 86% | 6 of 7 findings closed (F1–F4, F6, F7); F5 moves to S6 WP1 by plan. Open before the phase closes: review follow-ups of F1 (status wording, MCP notice, two documented limits), commit, release, install, docs site deploy |
| P1 S1 sessions and capture | 🔄 97% | 7 of 7 work packages committed on `feat/0.30-sessions`: WP1 `f247fdf`, WP2 `05efbf3`, WP3 `4f4c661`, WP6 `91169c2`, WP4 `7558573`, WP5 `6034a84` (hook installers for 3 harnesses, `--hooks-events`, safe `brain update --rollback`, `docs/hooks.md`), WP7 `cdf9bac` (client outbox, `Idempotency-Key` on 4 record creates, `brain sync --outbox`, doctor check; Postgres schema stays 11). Measured: tool hook p50 31–32 ms, p95 44–50 ms; Stop hook p50 60–68 ms, p95 75–80 ms. Full run on the integrated branch 2026-12-06: `go build` and `go vet` clean, `go test ./...` 58 of 58 packages ok, Postgres integration packages (`postgres`, `serverstore`, `server`) 3 of 3 ok against a local PostgreSQL 16 container, OpenCode plugin 36 of 36 tests. Open before the phase closes: a live run in Claude Code, Codex and OpenCode (acceptance 1–3 are covered by tests only); OpenCode payload fields that its documentation does not describe; Codex `SessionEnd` timeout (documented maximum 3 s, brain writes 10 s); server-mode Codex Stop writes nothing (`checkpointDir` needs a data directory); Desktop is not updated for sessions, hooks and outbox. Shipped in release 0.32.0 on 2026-12-07: docs site (en/ru/zh) updated, the engine and the hooks installed on one workstation |
| P2 S2 reflection | 🔄 97% | 6 of 6 work packages committed on `feat/0.31-reflection`: WP1 (`ec39cf5`, `93912b5`), port contract `0117e85`, WP2 (`31fceeb`, `34bd9e4`, `181d5ae`), WP3 (`76b5fc5` submit with dedup, reinforce, auto-accept and feedback; `61c9d85` reflection pack, due check, status changes, promotion, lessons selection and four review finding kinds; `520a551` decisions in the spec; one session resolver for the four use cases). WP4 `cbce964` (MCP `brain_reflect` with 4 actions, 21 MCP tools; CLI `brain reflect prepare|submit|feedback` and `brain takeaway list|show|accept|reject|retire|promote`; local API `GET /v1/takeaways`, `POST /v1/takeaways/{id}/status`, `POST /v1/takeaways/{id}/feedback`; MCP `brain_judge` refuses takeaway ids), WP5 `f2c5be1` (stop-hook ask for Claude Code and Codex, at most once per session, fail open; `## Lessons` block at session start with a 2500-rune budget; `lessons` layer in `brain context`; one vote per session per takeaway). WP6 (`3ada7c3` and `2128e02` port `ports.TextGenerator` with 5 error kinds; `f6f71e5` adapters `openai-compatible` and `anthropic` in `internal/adapters/llm`, no redirects, loopback dial guard, import guard over the whole module; `f9e0b54` worker in `internal/reflectworker`, a pass in `brain agent` every 15 minutes, `brain reflect worker`, marker `reflection_failed`, daily call budget, 14-day candidate window, backoff from 1 h to 24 h for refused requests, `already_reflected` for origin worker). Measured: the ask adds 18–21 ms p50 and 19–24 ms p95 to the stop hook (in-process, 1500-event log, 30 runs; a real Codex stop was not timed). Reviews: WP2 and WP3 39 findings with 0 blockers, WP4 and WP5 21 findings with 2 blockers, WP6 22 findings with 0 blockers, all closed. Full run on the integrated branch 2026-12-06: `go build` and `go vet` clean, `go test ./...` 63 of 63 packages ok; Postgres integration packages (`postgres`, `serverstore`, `server`, `dbschema`) ok against a throwaway `postgres:16-alpine`. Acceptance 1–8 covered by tests. Shipped in release 0.32.0 on 2026-12-07: the binary and the hooks are installed on one workstation, the docs site (en, ru, zh) is updated. Open (owner): a live run in a harness and a worker pass against a real provider (neither was done); the three reflection lines are in `templates/AGENTS.md` only, the shared block of the private data repo is not updated; confirm that MCP cannot accept takeaways; Desktop not updated |
| P3 S3 unify | ✅ 100% | 8 of 8 work packages committed on `feat/0.32-unify`: contracts `00d0725` (vector space, `VectorSource`) and `b70ce0f` (embedder port), WP2 `2afce3b` (identity map: `external_ids` list, index schema 14, merge union, show output), WP1 `b8d0131` (item kind `memory`, `memory-jsonl` source, memory digest with dedup counts, import provenance), conformance kit `468e899`/`fee08b9`, WP7 `1ad157e` (`brain graph export` in four formats, `GET /v1/graph`, `brain_graph action=knowledge`), WP5 `f14eac5` (sidecar `index/vectors.db`, embedder adapter, `brain index --vectors`, foreign vector intake, agent loop), WP3 `3144de8` (sources `chroma`, `sqlite-vec`, `claude-memory`, `engram`), WP4 `5c53fe5` (sources `qdrant`, `pgvector`, `mem0`; kit capability `Overlap`), WP8 `48cea96` (`brain unify report`, cosine dedup signal at 0.92 with a 2,000-lookup and 20 s budget, `mem0` over Chroma, already-imported check through the identity map, docs and the 0.32 notes draft), WP6 `8afed09` and `56dcd73` (`search.hybrid` off by default, `brain search --hybrid|--lexical`, five fallback reasons, `brain eval --hybrid` with the gate, a fix of a panic in relation candidates for stub writes). 8 memory sources, 23 connector providers. Reviews: WP1 10 findings, WP2 10, WP5 8 with 1 blocker (sidecar deleted on a transient error), WP7 12, WP3 9, WP4 8, WP8 9, WP6 7 plus one fix round after the gate; all blockers and important findings fixed. Full run on the integrated branch 2026-12-07: `go vet` clean, `go test ./...` 78 of 78 packages ok; Postgres packages (`postgres`, `serverstore`, `server`, `dbschema`, `pgread`, `memsource/pgvector`) 6 of 6 ok against a throwaway `postgres:16-alpine`, where the four live pgvector tests skip (the image has no `vector` extension). Gate with a real embedding model (`all-minilm`, 384 dimensions, local llama.cpp server), lexical against hybrid: recall@5 0.968 and 0.968, MRR 0.948 and 0.948, superseded leak 0 of 13 tasks, 0 fallback tasks, search p95 7.0 and 10.7 ms; synthetic 10,000 records p95 14.7 and 56.2 ms; verdict pass with one check not exercised (no fixture task expects an empty answer). The first fusion formula failed the gate (recall@5 0.905, MRR 0.782) and was replaced, see S3 §6. Acceptance 1–9 covered by tests; GraphML is checked as well-formed XML only. Open (owner): push and release 0.32; installing the new binary; Qdrant, PostgreSQL with pgvector and mem0 were read through in-test fakes only, no live store; hybrid is shown not to harm on the fixtures and is not shown to help (same top 5), the real-query set is not measured, so the default stays `off`; server mode has no sidecar; docs site (en, ru, zh) and Desktop not updated; Q-S3-1..3. Real-query set measured 2026-12-07 on a copy of the data directory (5,165 indexed records, 30 questions, `all-minilm`): lexical and hybrid both recall@5 0.967 and MRR 0.933, search p95 48.8 and 78.4 ms; hybrid finds nothing more, so it stays off. Found by that run: `brain index --vectors` sends up to 2,000 runes per record, llama.cpp with a 512-token model answers HTTP 500 to a longer input, and the run stops at the first long record (3,321 of 5,152 record texts were above 600 runes; the measurement cut them with a proxy). Fixed in `7797254`: a text the server rejects is sent again at half length down to 250 runes, a batch that fails with HTTP 500 goes one by one, the accepted length is used for the rest of the run from the second such text on, new counter `shortened`; review 5 findings, none blocking, 1 important (one transient error lowered the limit for the whole run) fixed. Repeated without the proxy against the same server: the run completes, 5,128 records embedded, 8 rejected requests, recall@5 0.967 and MRR 0.933 for both, search p95 45.4 and 50.0 ms. Released in 0.32.0 on 2026-12-07. Q-S3-1..3 are closed (S3 §12). The multilingual measurement for Q-S3-2 ran on 2026-12-07 on a copy of the data directory (5,186 indexed records, 30 questions) with two models through a loopback Ollama server: `bge-m3` (1024 dimensions) and `paraphrase-multilingual` (768). recall@5 0.967 and MRR 0.933 for lexical and for hybrid with both models; `bge-m3` fell back to lexical on 20 of 30 questions (the query vector took longer than the 300 ms timeout); search p95 without the query vector 195 and 173 ms against 77 and 83 ms lexical, on a machine that ran other work, above the 100 ms bound. No model finds more than lexical, so hybrid stays off |
| P4 S4 corporate server | ✅ 100% | 9 of 9 work packages committed on `feat/0.33-server`; WP9b `208fe93` closes it (a test keeps OpenAPI equal to the registered routes and found 113 missing responses; capability, settings and environment tables in the docs are compared with the code; draft release notes); WP7 and WP8 in one commit `6274b9d` (graph route, server log ring with redaction, hook health, deploy examples; LvEF export and import over the API; 55 files; Postgres integration 391 pass, 0 skipped); WP9a hardening `67eb8f5` (log redaction, atomic admin revokes, reinforcement bound to the user, backup check; 27 files; Postgres 219 pass, 0 skipped); WP5 `9abadef` with follow-up `7b9bd45` (relations, takeaways, proposals, migrations 0017–0019, schema 19, 21 routes, promotion claim; 72 files; Postgres integration 355 pass, 0 skipped), WP6 `97fc291` (settings, policy, read audit, migration 0016; 57 files); WP4 `a148ce7` (work sessions, events, transcripts, client outbox PUT, migration 0015; 39 files), WP3 `9a8d05f` (machines, machine-bound tokens, device flow, `brain login --server`, migration 0014; 66 files); what is left is in [the 0.33 handoff](2026-12-08-0.33-remaining-work-handoff.md). Earlier: WP1 `69664ba` (role `superadmin`, capability table with a token scope per capability, last-superadmin guard, bootstrap promotion, token scope `superadmin`, OIDC never maps to it, migration 0012; review 13 findings, 2 important, all fixed; Postgres integration 143 passed, 0 skipped), WP2 `d388291` (record visibility `private`, `project`, `org`; the filter in the store layer on get, lists, search, revision trail and event replay, live events in the HTTP layer; share route; private-read hook on every read path; migration 0013, schema 13; first review found no leak, 1 important and 7 minor findings, all fixed; with PostgreSQL 2,500 tests passed, 8 skipped (none of them database tests), 0 failed). Left: WP5 to WP9. Known and not closed: revoking other users' sessions and tokens is check-then-act without a lock |
| P5 S5 console | ✅ 100% | 9 of 9 work packages committed on `feat/0.34-console` (cut from `feat/0.33-server`), 22 commits `8fd6085`…`ae3706a`: the console in `web/console` is embedded in `brain-server` and served at `/` under a strict CSP with cookie sign-in; member pages (home, knowledge, records, graph, sessions, takeaways, proposals, machines, tokens, account, who looked at my data) and admin pages (users, machines, projects, sessions, audit, access audit, logs, capture health, server health, settings, datasets, export and import) in en, ru and zh with light and dark themes and phone layouts; five server packages for it (migrations 0021–0023, schema 23: account disable, setting versions, retention run state; list paging, log cursors with a per-process epoch, single-use download links for datasets, export and audit CSV, import bound to its dry run); guide [console.md](../../console.md). Measured on the final tree `ae3706a`: `go test ./...` 84 packages on Windows and 84 in the local `golang:1.27` container without network; Postgres integration `-p 1` 678 top-level tests, 0 skipped; `npm run check` 114 files and 1,202 tests; end-to-end suite 27 tests on two local stands with the installed Chrome. Not verified: single sign-on in a browser, the graph frame rate at 5,000 nodes, Firefox and Safari, touch devices. Open for the owner: a read-only settings page for admins, a Node build step in the release workflow so that released binaries embed the console, the docs site pages (prepared on the site’s local branch `feat/console-0.34`, published with the 0.34 release) |
| P6 S6 datasets | ✅ 100% | 5 of 6 work packages plus the server half of WP6 committed on `feat/0.33-server`: `f7b2429` (dataset jobs on the server, migration 0020, single-use download links, `brain dataset build` in server mode; 44 files; Postgres integration on the final tree 230 pass, 0 skipped); the console page of WP6 is committed with S5 on `feat/0.34-console` (`ee1dfe2`, recipes from the server in `4910efe`); WP5 `c11a3dc` (`brain dataset` CLI, project consent, docs; 21 files), WP3 `6ecad5e` (four recipes) and WP4 `418320b` (three session recipes, preference pairs c and d; two review rounds, 2 blockers closed; 13 files); WP6 needs S4 and S5. Earlier: WP1 `6807dfd` (package `internal/scrub` with 11 detectors, `brain export --scrub [--strict]`, record ids renamed across the bundle; review 18 findings, 1 blocker and 6 important, all fixed), WP2 `d64d7d0` (dataset core `internal/app/dataset`: snapshot with consent that fails closed, recipe checks, split by connected groups, five formats, manifest, card, inspect; directory writer `internal/adapters/datasetdir` with a staging directory; review 21 findings, 6 important, all fixed; 50 and 7 top-level tests, 4,000 records build in about 0.4 s). |
| P8 S8 consolidation | 🔄 engine 100%, owner steps open | Both rehearsal follow-ups are committed on `feat/0.33-server`: F1 `13361b1` (identity across projects, promote-time check, self-relation repair; 51 files, two review rounds) and F2 `5e1a8a2` (pending-relation scan, bulk promotion candidate index, O(R) merge rollback, record show lookup; 12 files). Open: the owner's steps M5 (parallel run), M6 (switching the old memory server off) and M7 (archive). Earlier: Spec approved 2026-12-07 with the recommended answers to Q-S8-1..9. 5 of 8 work packages committed on `feat/0.32-unify`: WP1 `b9a79b8` (`brain unify verify`: five checks, optional ports `SourceCounter`, `SourceFingerprinter`, `SourceLookup`; all 8 memory sources count, the file stores fingerprint; read-only), WP2 `2712250` (`brain promote --source` and `brain record review --source`, memory connections only, skip rules decided under the proposal lock, exit 130 on interrupt, no MCP tool and no local API route), rehearsal test T3 `9ccbc34` over a JSON Lines store and an Engram SQLite store, WP5 `d2a7796` (`brain eval --corpus --tasks`: a JSON question set against a data directory opened read-only, index and sidecar in a temporary directory, parity verdict against a recorded reference), WP3 `d4a9681` (`brain unify relations --source`: optional port `RelationSource`, Engram only, one SQL reader and verb table shared with `brain migrate`, judged relations accepted with the store's judge, `supersedes` always pending, an accepted import replaces an unjudged `relates_to` candidate, protected projects refused, only values valid since engine 0.18.0 and pinned by a test), WP7 `31eae65` (runbook `docs/migrate-rag.md`, 1,035 lines, stages M0 to M7 with an Engram store as the worked example; the command blocks of M1 to M4 and M7 were executed against throwaway directories, M0, M5 and M6 are owner steps). Reviews: WP1 13 findings with 3 important, WP2 13 with 3 important, WP5 12 with 2 important (the index held curated kinds only and gave rosier numbers than live search; a failed cleanup was swallowed), WP3 2 blockers (a new `verdict_by` value and a changed `openapi.json` that engines before this change cannot read) plus 4 design decisions, WP7 13 findings with 1 blocker (the digest reads 500 items by default, so a larger store migrated in part while every gate passed) and 5 important (`brain sync` without `--push`, rehearsal safety, incomplete rollback, a wrong figure, side files of a SQLite snapshot); all fixed. Two engine defects found by the runbook were fixed after WP7: `27d839c` (`brain digest --source --all` without `--limit` scans the whole store; `digest_reconciles` reports `not_proposed` and `pending`; opt-in `brain unify verify --expect-stage proposed|promoted` fails an unfinished migration; review 11 findings, 2 important, both in the docs) and `b97fa3a` (`brain promote <id> --reopen` and bulk `--source --reopen` with `--trashed-since` put a promoted proposal back to pending when its record is not live, so a rolled-back import can be promoted again; `brain record restore` and merge rollback refuse, under the proposal lock, a record whose proposal another live record holds; two reviews, 13 and 9 findings, 3 important: bulk reopen brought back records curated away, the restore guard ran without a lock, an unreadable consolidation manifest was skipped silently; one finding of the parent: a 1,000-event journal cap refused exactly the large rollback, replaced by paging with `JournalQuery.Until`). Full run 2026-12-07 on `b97fa3a`: `go vet` clean, `go test ./...` 78 of 78 packages ok. The runbook is 1,148 lines after these fixes. Measured: bulk promotion 9.6 records/s at 300 proposals and 5.7 records/s at 2,000 (5 min 50 s), time per record grows with the project and is not fixed; the real-query set on a copy of the data directory (5,165 indexed records, 30 questions): recall@5 0.967 and MRR 0.933, 29 of 30 answers in the top 5, p95 48.8 ms. Left: the docs site pages for the runbook (release cycle); WP4, WP6 and WP8 are conditional with no trigger today. 0 of 1 stores migrated: the Engram rehearsal on a copy waits for the release and install of 0.32. Not run: the counters against a live Qdrant or PostgreSQL; the relation import against the real Engram store (fixtures only). Known and not fixed: bulk reopen recognises a consolidation archive only through a manifest on the same machine (`backups/` is not synced), so `--trashed-since` is the guard; a reopen costs about 22 ms per proposal (lock and file write); the new runbook commands for the redo were executed on a JSON Lines store, not on Engram; fixture eval numbers move slightly between runs (records without `UpdatedAt` take the wall clock); `brain migrate --from engram` reads both relation lists of an export that carries both. Inventory of one workstation: one Engram database, one empty note-style store, no vector database with data, code indexes in several repositories; the counts are kept in a private inventory outside this repository. Rehearsal on a copy of the data directory with engine 0.32.0 (2026-12-07): the brain already holds the memories of the Engram store from the earlier one-shot import (live records, trashed records left by deliberate merges, and session summaries merged into one note per project and title), 2 were missing. The runbook path would have written nearly every memory again as a new record in one project, because a connection maps to one project and the already-imported lookup is per project. Decision: the store is not imported again; the 2 missing memories were added by hand as notes. Measured on the copy: bulk promotion in batches of 1,000 took 711 s, 993 s and 1,307 s (1.4 down to 0.77 records/s). Fixed after it on `feat/0.33-server`: `811746b` one promoted-record index per bulk run (the write path still lists its own kind per record). Open engine and runbook defects from the rehearsal: identity lookup across projects, absorbed external ids kept on merge, a project map for the Engram source, the M1 count by distinct sync id, a snapshot method for a store in use, an index build before the digest, the measured speed figures. Left for the owner: parallel run (M5), switching off the Engram MCP server (M6), archive (M7) |
| S9 backlog in the agent loop | ✅ engine 100% | 4 of 4 engine packages committed on `feat/0.33-server`: [design](2026-12-11-s9-backlog-in-agent-loop-design.md) `597fe98`; WP1 `2b7a991` (claim, completion and deferred keys, `match`, `start`, `release`, `defer`, `done --commit`, `confirm`, `accept`, `brain plan`, idea merge driver; 42 files), WP2 `19ac235` (project-scoped backlog block at session start, related backlog on the first prompt, still-in-work line in the handoff; 13 files), WP3 `ae18fbe` (contract, CLI, MCP, runbook, agent rules; 17 files), WP4a `7039d77` (local API routes for the owner; 16 files). Open: WP4b (Desktop screen, its own repository); the owner applies [the new rules text](../../agents-backlog-rules.md) to the shared instructions once 0.33 is on every machine; docs site pages ship with the release |
| Release 0.34.0 | ✅ published and deployed | [One release](../../release-0.34.0.md) for P4, P5, P6 and S9. [CI](https://github.com/LevapVeeskela/lv24-brain/actions/runs/49141793502) passed 4 of 4 jobs on `85fa341`. GitHub, npm, PyPI, GHCR and the English, Russian and Chinese docs are live at 0.34.0. Console checks passed 1,214 unit tests and 28 end-to-end tests. The first server installation passed health, readiness, schema 23 and backup restore checks. |
| Specs | 🔄 9 of 10 approved | 10 files: 8 approved 2026-12-06, S8 approved 2026-12-07, S9 drafted 2026-12-11 (its recommended answers are in use until the owner overrules) |

## 7. Decisions for the owner

Each has a recommended default; implementation follows the default unless the owner says otherwise.

| # | Question | Recommended | Alternative |
|---|---|---|---|
| Q1 | Approve the four direction changes in §4? | Yes, all four | Approve one by one |
| Q2 | Default visibility of agent-written knowledge on a corporate server | `private` for sessions and takeaways, `project` for notes/decisions/attempts/handoffs; one server setting switches the second group to `private` | Everything `private` until the author shares it |
| Q3 | May admins read private sessions silently? | No: every read of another user's private data writes an `access_audit` row that the owner of the data can see | Silent admin access |
| Q4 | Where does the console code live? | `web/console` inside this repository, embedded in `brain-server`, one image | Separate repository and image `lv24-brain-console` |
| Q5 | Embedding provider | OpenAI-compatible `/v1/embeddings` endpoint (Ollama, LM Studio, a corporate gateway); nothing bundled | Bundle a local model runtime in the binary |
| Q6 | Transcript capture default | `off` (metadata and counters only) | `excerpt` by default |
| Q7 | Background reflection worker (engine calls an LLM) | Build it in P2 as opt-in, after the agent-side path | Agent-side only |
| Q8 | Dataset export of other users' data on a server | Needs per-user consent plus a super-admin setting | Super-admin decision alone |
| Q9 | Order of phases | As in §6 | Server and console first (P4, P5 before P2, P3) |
| Q10 | Which S7 items enter the program now | K-01, K-02, K-03, K-05 | Owner picks |

## 8. How agents execute this

- One work package (WP) is one implementer with its own file zone, listed in each spec. Parents
  integrate, review and commit; implementers do not commit.
- Before each implementation wave the orchestrator asks the owner how many sub-agents to start
  (default 2) and shows the split, as the shared agent instructions require.
- Every implementer brief contains: this file §4 and §6, the exact spec sections, the WP text
  verbatim, the invariants of `AGENTS.md`, and the DoD below.
- DoD for every WP: `gofmt -l .` empty, `go vet ./...`, `go test ./...`; Postgres packages also
  with `BRAIN_TEST_DATABASE_URL`; new behaviour, boundaries and access rules covered by tests;
  contract files updated together (`openapi.json`, pinned operations, route tables); no new
  dependency without a line of justification in the report.
- Facts about third-party products in these specs (hook payloads of each harness, storage layouts
  of other memory tools, graph libraries) were not checked against current documentation. Each WP
  that depends on one must check the vendor documentation first and report differences.
- Cloud CI stays inside the free tier already verified; no workflow, matrix or schedule is added
  without proof of zero extra cost.
