# S6 — Training datasets from a personal or corporate brain — design

- Date: 2026-12-06
- Status: **approved by the owner 2026-12-06** (program decisions Q1–Q10, recommended answers); the open questions at the end of this file proceed on their recommended defaults until the owner says otherwise
- Scope: engine 0.35 (local and git) and server 0.35
- Program: `2026-12-06-program-overview-and-audit.md`
- Uses S1 (sessions, event logs, transcripts) and S2 (takeaways, outcomes). The server half
  needs S4.

## 1. Intent

The brain holds labelled material that is rare elsewhere: decisions with their alternatives,
failed attempts with reasons, takeaways with a polarity, review verdicts on agent output, and
session outcomes. The owner wants to turn that into datasets for training or tuning models, from
a personal brain and from a corporate one. Today the only export is the exchange bundle, which is
a backup format, runs no redaction and has no notion of consent.

## 2. Goals, non-goals, anti-goals

Goals

- G1. `brain dataset build` produces a dataset directory from a named recipe, deterministic for
  the same inputs.
- G2. Recipes for instruction tuning, preference pairs, retrieval training and session
  trajectories.
- G3. Output in the common formats, with a manifest and a dataset card.
- G4. A scrub pass for secrets and personal data on everything exported, with a report.
- G5. Consent: per project locally; per user and per server on a corporate server.
- G6. Default filters keep unreviewed, quarantined and private material out.

Non-goals

- Training, evaluation of trained models, uploading datasets anywhere.
- An MCP tool: agents do not get a dataset export surface.
- Synthetic augmentation by an LLM in this release.

Anti-goals

- A dataset line that contains a secret the scrubber knows how to detect.
- The same session or topic on both sides of the train/validation split.
- A corporate export that includes a user who did not consent, when consent is required.

## 3. Current state (evidence)

- LvEF writes `manifest.json`, `records.jsonl`, `projects.jsonl`, `tombstones.jsonl`; record line
  fields in `internal/exchange/models.go:71-118`. No chat, instruction or preference format.
- `internal/exchange` calls no redaction. `internal/redact/redact.go:17-76` detects credentials
  (private keys, provider tokens, JWTs, URL user-info, `password=`-style pairs) and nothing
  personal.
- Labels available today: decision status (proposed, accepted, rejected, superseded), supersede
  chains, attempt `result`/`reason`, `reviewed`, `trust`, relation verdicts with confidence,
  proposal confidence. After S1 and S2: session outcome, takeaway polarity, status, `seen` and
  helpfulness counters.

## 4. Recipes

A recipe is a pure function from a filtered, scrubbed snapshot to examples. Each example has a
stable `id` (hash of its sources) and a `group` key used for splitting.

| Recipe | Example | Sources and labels | Needs |
|---|---|---|---|
| `takeaways-sft` | Input: the trigger plus project context line. Output: the recommendation, phrased "do" for positive and "avoid … instead …" for negative | Accepted takeaways; weight from `seen` and helpfulness | S2 |
| `decision-rationale` | Input: decision context and the alternatives. Output: the choice with its reasons and consequences | Accepted decisions with non-empty context | — |
| `preference-pairs` | `prompt`, `chosen`, `rejected` | (a) superseded decision → its replacement; (b) failed attempt → the accepted decision or positive takeaway on the same topic; (c) rejected proposal or takeaway vs an accepted one from the same session; (d) negative vs positive takeaway with the same trigger | S2 for (c), (d) |
| `retrieval-triplets` | `query`, `positive`, `negatives[]` | Real queries with their accepted hits (`eval/realqueries.json` shape), context requests that were followed by a record read, hard negatives from same-project lexical neighbours | — |
| `handoff-summarisation` | Input: the session digest (counters, records, commits, event excerpt). Output: the handoff a person kept | Sessions with a non-auto handoff or a reviewed one | S1 |
| `session-trajectories` | The redacted transcript as chat turns, with the outcome and the takeaways as metadata | Sessions at capture level `full` with outcome `success` or `partial`; failed ones go to a separate file | S1 `full` |
| `attempt-diagnosis` | Input: hypothesis and what was tried. Output: result and reason | Attempts with both fields | — |

Recipes are registered in one table; adding one is a file plus a test, not a change to the core.

## 5. Output

```text
<out>/
  manifest.json        recipe, version, filters, counts per split, engine version, source revision,
                       content hashes of every file, scrub report summary, seed
  DATASET_CARD.md      what it is, how it was built, label meanings, known limits, consent basis
  data/train.jsonl
  data/validation.jsonl
  data/rejected.jsonl  examples dropped by quality rules, with the rule name (optional, --keep-rejected)
  scrub-report.json    counts per detector, never the matched text
```

Formats, chosen with `--format`:

| Format | Line shape | Fits |
|---|---|---|
| `chat` (default) | `{"messages":[{"role":"system"|"user"|"assistant","content":…}], "meta":{…}}` | Instruction recipes, trajectories |
| `alpaca` | `{"instruction":…,"input":…,"output":…}` | Instruction recipes |
| `sharegpt` | `{"conversations":[{"from":"human"|"gpt","value":…}]}` | Instruction recipes, trajectories |
| `dpo` | `{"prompt":…,"chosen":…,"rejected":…}` | `preference-pairs` |
| `triplets` | `{"query":…,"positive":…,"negatives":[…]}` | `retrieval-triplets` |

Determinism: examples are sorted by `id`; the split assigns a `group` to validation when
`hash(seed, group) mod 100 < validation_percent` (default 10). The group is the session for
session-derived examples and the topic key or record id chain otherwise, so related examples
never straddle the split. Two runs over the same data revision with the same flags produce
byte-identical files.

Quality rules, each counted in the manifest: minimum and maximum length per field, exact
duplicate by content hash, near-duplicate by simhash (keep the higher-weight one), language tag
per example (`en`, `ru`, `other`), an approximate token count per example and in total.

Size and placement: datasets are artifacts, not brain content. `--out` is required and must be
outside the data directory; the docs tell Windows workstation users to follow their heavy-artifact
layout (for the owner, `D:\LLMs\_datasets\lv24__brain-<name>\`).

## 6. Scrubbing

A new package `internal/scrub` runs over every exported string, after selection and before
formatting:

1. The existing credential patterns of `internal/redact`.
2. Personal data detectors: email addresses, phone numbers, IPv4 and IPv6 addresses, home
   directory paths with a user name (`C:\Users\<name>`, `/home/<name>`, `/Users/<name>`), host
   names from the machine registry and from session records, user names and display names known
   to the brain (journal users; server accounts), URLs with query strings (query dropped).
3. A project-level deny list `datasets.deny_terms` and allow list `datasets.allow_terms`
   (for example a public product name that looks like a host name).

Matches are replaced by typed placeholders that are stable within one example
(`<EMAIL_1>`, `<HOST_2>`, `<USER_1>`), so the text stays coherent. `--strict` (default on a
server) drops any example in which a credential pattern matched at all, instead of replacing.
The report lists counts per detector and per recipe. The detectors are pattern-based: they will
miss personal names in free text, and the dataset card says so.

`brain export` (LvEF) gains `--scrub` using the same package; its default stays off because a
backup must round-trip.

## 7. Filters and consent

Selection flags: `--project` (repeatable), `--since`, `--until`, `--kinds`, `--min-trust`,
`--harness`, `--model`, `--include-unreviewed`, `--include-proposed`.

Defaults: only reviewed records; only accepted decisions and takeaways (rejected and superseded
ones appear only as the `rejected` side of pairs); quarantined records never; memos never; raw
connector items never; superseded records only inside pairs.

Consent, local and git modes: the registry entry of a project gains `dataset: allow | deny`
(default `deny`). `brain dataset build` refuses projects that are not `allow` and prints the
command to change it. This keeps a corporate project out of a personal dataset by default.

Consent, server:

- `datasets.enabled` (server setting, default `false`) gates the feature.
- Each user has `dataset_consent: none | own | org` (default `none`). `own` lets the user build
  datasets from their own data; `org` also lets a super-admin include it in organisation
  datasets. With `datasets.require_user_consent: false` a super-admin may include every user;
  changing that setting is audited and shown to users on their account page.
- A member can always build from their own data with `scope=me` once `datasets.enabled` is on.
- Private records of other users enter an organisation dataset only under `org` consent (or the
  setting above), and always scrubbed in strict mode.

## 8. Surfaces

- CLI: `brain dataset recipes`, `brain dataset build --recipe <name> --out <dir> [filters]
  [--format] [--seed] [--validation-percent] [--strict] [--keep-rejected] [--dry-run]`,
  `brain dataset inspect <dir>` (re-reads the manifest, verifies hashes, prints counts).
  `--dry-run` prints counts and the scrub report without writing data.
- Server: `POST /v1/datasets` (super-admin, or member with `scope=me`) creates a job;
  `GET /v1/datasets`, `GET /v1/datasets/{id}` (status, manifest), `GET /v1/datasets/{id}/download`
  (a zip, single-use link valid 15 minutes), `DELETE /v1/datasets/{id}`. Jobs run one at a time
  in the server process, write under the `brain_data` volume and expire after
  `datasets.retention_days` (default 7). Migration `0020`: `dataset_jobs` and the user consent
  column. Every create, download and delete is an audit event that names the recipe, the scope
  and the counts.
- Console (`/admin/datasets`, and a "my datasets" section on `/account`): recipe picker, filters,
  dry-run preview with counts and scrub report, job list, download, consent switches.
- No MCP tool.

## 9. Security

- The export surface is CLI and super-admin API only; machine-bound tokens cannot call it.
- Download links are single-use and bound to the requesting account.
- The manifest records the consent basis (which setting and which users by id, not by name).
- Trajectory datasets include tool output only as far as the capture level recorded it, after
  scrubbing; the recipe refuses sessions whose transcript failed the scrub in strict mode.
- Legal note in the dataset card template: the operator is responsible for the right to use the
  material (employment agreements, third-party code in transcripts).

## 10. Acceptance

1. Two builds with the same flags over the same revision are byte-identical.
2. No `group` appears in both `train.jsonl` and `validation.jsonl`.
3. A fixture brain with a planted token, email, phone number, home path and host name yields a
   dataset containing none of them; the report counts each; with `--strict` the example with the
   token is absent.
4. A project with `dataset: deny` is refused; a quarantined record and a memo never appear.
5. `preference-pairs` builds a pair from a superseded decision and its replacement with the
   replacement as `chosen`.
6. `brain dataset inspect` fails when a data file was edited after the build.
7. On a server: a member's job with `scope=me` contains only their data; a super-admin job
   excludes users with consent `none`; each job writes audit events; a second use of a download
   link is `404`.
8. Every format validates against its schema test.

## 11. Work packages

| WP | Content | File zone | Depends on |
|---|---|---|---|
| WP1 | `internal/scrub`: detectors, placeholders, strict mode, report; `brain export --scrub` | `internal/scrub/`, `internal/exchange` (one flag) | — |
| WP2 | Dataset core: snapshot reader with filters, recipe interface and registry, split, quality rules, formats, manifest, card, inspect | `internal/app/dataset/`, `internal/domain/dataset.go` | WP1 |
| WP3 | Recipes `decision-rationale`, `attempt-diagnosis`, `preference-pairs` (a, b), `retrieval-triplets` | `internal/app/dataset/recipes/{decision,attempt,pairs,retrieval}.go` | WP2 |
| WP4 | Recipes `takeaways-sft`, `preference-pairs` (c, d), `handoff-summarisation`, `session-trajectories` | `internal/app/dataset/recipes/{takeaway,handoff,trajectory}.go` | WP2, S1, S2 |
| WP5 | CLI, project consent in the registry, docs `datasets.md` | `cmd/brain/dataset.go`, `internal/domain/project.go`, `docs/` | WP2 |
| WP6 | Server jobs, consent column, routes, audit; console page | `internal/adapters/postgres/datasets.go`, `internal/adapters/httpapi/handlers_datasets.go`, `web/console/src/pages/admin/datasets` | WP2, S4, S5 WP2 |

WP1 runs alone, then WP2. WP3 and WP4 own separate recipe files and run side by side
(`pairs.go` is WP3's; WP4 adds cases c and d in its own file). WP5 and WP6 follow.

## 12. Open questions

- Q-S6-1. Which training target comes first: a small local model for takeaways and handoffs, a
  reranker or embedder for search, or instruction tuning of a larger model? It decides which
  recipes are built first.
- Q-S6-2. Should rejected examples (`data/rejected.jsonl`) be kept by default for analysis?
  Recommended: no.
- Q-S6-3. Retention of server dataset jobs: 7 days by default.
