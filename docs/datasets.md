# Training datasets

`brain dataset` turns curated records, takeaways, and hooked sessions from consented projects into deterministic, scrubbed JSONL datasets for fine-tuning, preference optimisation, or retrieval training.

There is no MCP tool: agents do not get a dataset export surface. In `server` mode `brain dataset build` runs as a server job with per-user consent (see [Server dataset jobs](#server-dataset-jobs)) and `brain project set --dataset` is refused; `brain dataset recipes` and `brain dataset inspect` work in every mode.

See also: [cli.md](cli.md), [schema-compat.md](schema-compat.md), [security.md](security.md), [status.md](status.md).

## Quick start

```sh
brain project set my-app --dataset allow
brain dataset recipes
brain dataset build --recipe decision-rationale --dry-run
brain dataset build --recipe decision-rationale --out /path/to/datasets/my-app-decisions
brain dataset inspect /path/to/datasets/my-app-decisions
```

On Windows workstations, place dataset output outside the brain data directory and its git work tree following your heavy-artifact layout (for example `D:\LLMs\_datasets\...`).

## Commands

| Command | Purpose |
|---|---|
| `brain dataset recipes [--json]` | List every built-in recipe, its version, shape, supported formats, labels, and limits. |
| `brain dataset build --recipe <name> --out <dir> [flags]` | Build a dataset directory from consented projects; `--out` may be omitted only with `--dry-run`. |
| `brain dataset inspect <dir> [--samples <n>] [--json]` | Re-read `manifest.json`, verify file sizes and SHA-256 hashes, check line counts and `chat` split groups, and exit non-zero on any finding. |

Selection and build flags on `brain dataset build`:

- Selection: `--project <id>` (repeatable; id or alias), `--since <time|date|window>`, `--until <time|date>`, `--kinds <k,...>`, `--min-trust verified|stated|inferred`, `--harness <h>`, `--model <m>`, `--include-unreviewed`, `--include-proposed`.
- Output and split: `--format chat|alpaca|sharegpt|dpo|triplets`, `--seed <n>` (default `0`), `--validation-percent <0..100>` (default `10`), `--strict`, `--keep-rejected` (off by default: rejected examples are not written unless requested), `--dry-run`, `--json`.
- Budgets: `--max-examples <n>` (default `1000000`), `--max-bytes <n>` (default `1 GiB`).
- Recipe-specific: `--queries <file>` (`retrieval-triplets`, JSON in the `eval/realqueries.json` shape), `--include-failed` (`session-trajectories`, also emit failed sessions with `meta.set=failed`).

## Consent and registry compatibility

In `local` and `git` modes, consent lives on each project entry in `registry.json` as `dataset: allow | deny`.

- **Default deny (fail closed).** A project without a `dataset` key, or with any value other than `allow`, is treated as `deny`.
- **Explicit `--project`:** `brain dataset build` refuses the whole build if any selected project is not `allow`, names the refused project(s), and prints `brain project set <id> --dataset allow`. Nothing is written.
- **No `--project`:** `brain dataset build` builds from all projects whose entry says `dataset: allow` and lists the excluded projects on stderr (`excludedProjects` in `--json`). If zero projects allow datasets, the build is refused.
- **No bypass:** no flag or environment variable bypasses project consent.
- **Older engines:** `registry.json` stays `version: 1`. Older engines read registries with `dataset` unchanged; if an older engine rewrites a project entry it drops the unknown `dataset` key, which reads as `deny` (fail closed). See [schema-compat.md](schema-compat.md#project-registry-consent).
- **Merge driver:** `lv24-registry` preserves `dataset` on merges. When one side changed consent relative to the common base, that change wins (including when an older engine rewrote the entry and dropped the key); with no common base, `allow` against `deny` (or absent) resolves to `deny` and records a merge conflict (`<id>-dataset`).

Default record filters also enforce privacy and quality:

- Quarantined records (`reviewed: false`, unless `--include-unreviewed`), merged tombstones, memos, global takeaways, and raw connector items never enter a dataset.
- Proposed decisions and takeaways are excluded unless `--include-proposed`.
- Rejected and superseded records never appear as primary instruction/trajectory sources; they appear only as the `rejected` side of `preference-pairs`.

## Recipes and their limits

Every recipe registers itself in the built-in table (`brain dataset recipes --json` prints the full runtime metadata).

| Recipe | Shape | Formats | Sources and labels | Needs |
|---|---|---|---|---|
| `decision-rationale` | `instruction` | `chat` (default), `alpaca`, `sharegpt` | Accepted decisions with non-empty context: context + alternatives -> title + consequences (`meta.project`). | — |
| `attempt-diagnosis` | `instruction` | `chat` (default), `alpaca`, `sharegpt` | Attempts with hypothesis and result/reason: what was tried + hypothesis -> result + reason (`meta.project`). | — |
| `takeaways-sft` | `instruction` | `chat` (default), `alpaca`, `sharegpt` | Accepted project takeaways: trigger + project line -> `"Do: ..."` (positive) or `"When: ..."` / `"Do instead: ..."` (negative). | S2 |
| `handoff-summarisation` | `instruction` | `chat` (default), `alpaca`, `sharegpt` | Sessions + kept handoffs: session digest (counters, commits, record titles, event excerpt) -> handoff summary + next action. | S1 |
| `preference-pairs` | `preference` | `dpo` (default) | `(prompt, chosen, rejected)` pairs from superseded decisions (case `a`), failed attempts (case `b`), same-session rejected vs accepted records (case `c`), and negative vs positive takeaways on the same trigger (case `d`). | S2 for `c`, `d` |
| `retrieval-triplets` | `triplet` | `triplets` (default) | `(query, positive, negatives[])` from `--queries` or session-log `brain context`/`brain search` calls followed by a read, with up to 3 same-project lexical neighbours as negatives. | — |
| `session-trajectories` | `conversation` | `chat` (default), `sharegpt` | `capture: full` sessions with outcome `success` or `partial` (plus `failed` when `--include-failed`): prompts as user turns (preceded by `[observation]`) and `[tool]` calls as assistant turns, with `meta.outcome`, `meta.set`, `meta.takeaways`, `meta.truncated`. | S1 `full` |

Limits stated by each recipe in `Info()`:

- **`decision-rationale` (v1):** Uses accepted decisions with non-empty context (proposed ones too with `--include-proposed`); superseded and rejected decisions appear only in `preference-pairs`. A decision has no separate reasons field: reasons live in `context`, so the answer does not restate them. Choice titles require two alphanumeric words, one word of 8+ alphanumeric characters, or 4 characters of a spaceless script. Skips: `pair_only`, `no_context`, `no_choice`.
- **`attempt-diagnosis` (v1):** Uses attempts with a hypothesis and at least one of `result` or `reason`. Skips: `pair_only` (superseded attempt), `no_hypothesis`, `no_outcome`.
- **`takeaways-sft` (v1):** Uses accepted project takeaways (unreviewed ones only with `--include-unreviewed`; global takeaways never). Negative takeaways state the situation and what to do instead, because they hold no separate failed-approach field. Rank weight for near-duplicate selection scales with `seen` and `up - down` (`0.25..5.0`). Skips: `pair_only` (rejected/retired), `not_accepted`, `no_trigger`, `no_recommendation`, `down_voted` (`up - down <= -2`).
- **`handoff-summarisation` (v1):** `[checkpoint]` handoffs are never targets (`checkpoint_handoff`); `[auto]` handoffs are targets only when reviewed and complete, not ending in `…` (`auto_handoff`, `truncated_label`); newest kept handoff wins (`earlier_handoff`). Event excerpt takes the first 5 and last 5 prompt/tool events, cut at a word boundary to 200 runes (never leaving partial tokens or trailing digit runs); failing tool output is never quoted; without an event log, the digest has no excerpt. Memory-writing tool calls (`brain handoff`, `brain reflect`, `brain_*` MCP, `mem_save`, `mem_session_summary`, `mem_session_end`, `mem_session_finalize`) are omitted; examples where the answer leaks into the input are skipped (`answer_in_input`). At most 10 written records (non-superseded, non-rejected) are listed. Sub-agent tool calls are interleaved. Skips: `no_handoff`, `auto_handoff`, `checkpoint_handoff`, `truncated_label`, `earlier_handoff`, `events_unreadable`, `empty_digest`, `answer_in_input`.
- **`preference-pairs` (v1):** Rejected text of 12+ runes never appears in `prompt` or `chosen` (`rejected_text_overlap`); both sides share the same answer form (`Decision: ...` or `Do: ...`) so formatting does not leak the side. Case `a` uses `superseded_by` or unique `supersedes` / accepted `supersedes` relation. Case `b` links failed attempts via explicit accepted relations (`supersedes`, `contradicts`, `conflicts_with`, `evidences`; `relates_to` excluded), takeaway evidence, or matching `topic_key`. Case `c` pairs rejected decisions/takeaways with accepted same-kind records in the same session and topic/trigger (Jaccard `>= 0.6` over `>= 3` content words, or normalized equality). Case `d` pairs an accepted negative takeaway's single cited attempt hypothesis against an accepted positive takeaway with the same normalized trigger. `dpo` format writes `prompt`, `chosen`, and `rejected` only (case and link metadata stay out of data files).
- **`retrieval-triplets` (v1):** Labelled real queries run only with `--queries <file>`; otherwise only session-log `brain context`/`brain search` commands at command position are read (MCP tool calls record no query). Shell lines with substitutions, heredocs, backslash-escaped quotes, cmd `^`, or PowerShell here-strings are skipped (`unparsable_command`), as are unknown flags with values (`unknown_flag`). A read counts only via `Read`/`read_file`/`view`/`open_file`, `brain get <id>`, `brain record show <id>`, or `cat`/`type`/`Get-Content`/`gc`/`less`/`more`/`head`/`tail`/`bat` within the same command line or the next 8 tool events. Negatives exclude the positive, its supersede/merge chain, accepted-relation links, same topic key, other expected hits, superseded records, and identical normalized text; cross-split negatives are dropped at split time. `triplets` writes `query`, `positive`, and `negatives` only. Skips: `query_project_absent`, `positive_absent`, `positive_pair_only`, `no_negative`, `duplicate_query`, `events_unreadable`, `unparsable_command`, `unknown_flag`.
- **`session-trajectories` (v1):** Requires `capture: full` and outcome `success` or `partial` (failed sessions skipped as `outcome_failed` unless `--include-failed`; `sharegpt` omits `meta`). Event logs hold prompts and tool calls, never assistant prose or system prompts. Leading tool calls before the first prompt, trailing prompts after the last tool call, trailing observations, and memory-writing tool calls are dropped; user turns shorter than 3 runes are merged (`empty_transcript` if none remain). Budgets: 256 messages, 100,000 runes total, 8,000 runes per turn, 500 runes per tool target, 300 runes per tool output, cut at word boundaries (`[truncated]`, `meta.truncated="true"`). One session is always one example, never split into windows, so a `--strict` credential refusal drops the whole session. Sub-agent tool calls are interleaved. Skips: `capture_not_full`, `no_outcome`, `outcome_other`, `outcome_failed`, `events_unavailable`, `events_unreadable`, `prompt_text_missing`, `empty_transcript`.

## Output layout and formats

```text
<out>/
  manifest.json        recipe, version, formats, filters, consent basis, counts, SHA-256 of every file
  DATASET_CARD.md      summary, build settings, label meanings, scrub summary, known limits, legal note
  scrub-report.json    counts per detector and recipe (never matched text)
  data/train.jsonl
  data/validation.jsonl
  data/rejected.jsonl  optional (--keep-rejected): dropped examples with rule name
```

Line shapes by `--format`:

- `chat` (default for instruction and conversation): `{"messages":[{"role":"system"|"user"|"assistant","content":...}],"meta":{"id":...,"group":...,"recipe":...,"language":...,"tokens":...}}`
- `alpaca` (instruction): `{"instruction":...,"input":...,"output":...}`
- `sharegpt` (instruction and conversation): `{"conversations":[{"from":"human"|"gpt","value":...}]}`
- `dpo` (preference): `{"prompt":...,"chosen":...,"rejected":...}`
- `triplets` (triplet): `{"query":...,"positive":...,"negatives":[...]}`

Builds refuse to write inside the brain data directory or, in `git` mode, inside the data repository's work tree, and refuse a non-empty `--out` directory. Staging uses a sibling temporary directory renamed atomically on completion.

With `--dry-run`, `brain dataset build` reads the store read-only (no index or lock files are written in the data directory), prints counts (including `counts.skipped` per recipe skip reason) and the scrub report, and writes nothing to disk.

## Scrubbing and quality rules

Every exported string passes through `internal/scrub` after selection and before formatting:

1. Credential patterns from `internal/redact` (private keys, provider tokens, JWTs, bearer headers, URL userinfo, `password=` pairs).
2. Personal data detectors: email addresses, phone numbers, IPv4 and IPv6 addresses, home directory paths (`C:\Users\<name>`, `/home/<name>`, `/Users/<name>`), host names and user/display names known from the local machine, `registry.json` paths, and session records, plus URL query string stripping.
3. Matches are replaced by typed placeholders stable within one example (`<EMAIL_1>`, `<HOST_2>`, `<USER_1>`).

With `--strict`, any example where a credential pattern matched is dropped (`scrub_refused`) instead of masked. The scrubber is pattern-based and will miss personal names or sensitive facts written in free prose; `DATASET_CARD.md` states this limit.

Quality rules applied after scrubbing (counted in `manifest.json` under `counts.rejectedByRule`):

- `too_short`: a required field has fewer than 3 runes after trimming.
- `too_long`: a field exceeds 32,768 runes, an example exceeds 262,144 runes, or a conversation exceeds 1,024 messages.
- `same_text_scrubbed`: a preference pair's `chosen` and `rejected` became identical after scrubbing.
- `duplicate` / `near_duplicate`: exact content hash match, or simhash within 3 bits (texts with at least 6 words); the higher-weight example (or smaller `id` on tie) is kept.
- `pair_only_source` / `scrub_refused`: policy drops (their text is never written even with `--keep-rejected`).

Each kept example is tagged by script (`en`, `ru`, `other`) and assigned an approximate token estimate.

## Determinism, splitting, and inspection

- Examples are sorted by stable `id`.
- Split keys (session id, topic key, trigger, record id, supersede/merge chain) are joined via union-find into connected components so related examples never straddle `train` and `validation`.
- Component assignment is `sha256(seed, group) mod 100 < validation_percent` (default `10`). Group hashes written in `chat` `meta.group` are keyed by `seed` so they link examples only within builds sharing that seed.
- Two builds with identical flags over the same data revision produce byte-identical output files.
- `brain dataset inspect <dir> [--samples <n>] [--json]` verifies `manifest.json`, checks file existence, sizes, SHA-256 digests, unlisted files under `data/`, split line counts, and cross-split group leaks (`chat`), exiting `1` if anything changed or failed verification.

## Server dataset jobs

In `server` mode a build is a job on the server (S6 §8). The server reads only what your account may read, applies user consent and the strict scrub, writes the files under its data directory and keeps them until the job expires (`datasets.retention_days`, default 7 days). A superadmin turns the feature on with the `datasets.enabled` setting; with it off `build` and `download` are refused (`datasets_disabled`), while `jobs`, `status`, `cancel`, `delete` and `consent` keep working so you can clean up and withdraw consent. Creating a job and downloading need a token with the write scope; a read-only token can list and read jobs. Machine-bound tokens (hook and MCP credentials) cannot use dataset jobs.

```sh
brain dataset build --recipe decision-rationale --out ./ds        # queue, wait, download, verify
brain dataset build --recipe decision-rationale --detach --json   # queue only; prints the job
brain dataset jobs [--all]                                         # your jobs (--all: superadmin)
brain dataset status <job>
brain dataset wait <job> [--out <dir>]                             # wait; with --out also download
brain dataset download <job> --out <dir>                           # fetch and verify a finished job
brain dataset cancel <job>
brain dataset delete <job>                                         # the job and its files
brain dataset consent [none|own|org]                               # show or set your consent
```

- **Scope.** `--scope me` (default) builds from your own records in the projects you can read; no consent is needed for your own data, so on a server the consent value `own` has no effect of its own. `--scope org` needs the superadmin role and takes your records plus those of users whose consent is `org`; consent gates every record of another user, shared as well as private, so users with `none` (the default) or `own` are left out entirely, unless a superadmin set `datasets.require_user_consent` to false. `--reason <text>` is sent as the access reason (required for org jobs when `access.require_reason` is on).
- **Project consent.** The registry key `dataset: allow` does not exist on a server: project access and user consent decide. `brain project set --dataset` is refused in server mode.
- **Scrub.** Jobs use the strict scrub unless you pass `--strict=false` to a `scope=me` job; `scope=org` is always strict. Every other user's private record a job reads is written to the audit of reads before any output exists; when the audit cannot be written the job fails (`audit_unavailable`).
- **Download.** `build`, `wait --out` and `download` mint a single-use link (15 minutes), stream the zip, unpack it into a private directory next to `--out`, compare it with the job (total bytes and manifest) and run the same checks as `brain dataset inspect`; only a dataset that passes is moved to `--out`. Any mismatch or integrity finding exits non-zero and leaves nothing; a download larger than the server limit (1 GiB of files) is refused. Each download needs a fresh link, and a new link replaces the job's older one; a used link answers `not found`. A link is a bearer secret: whoever holds an unused one can download once within 15 minutes without signing in.
- **Limits.** One job runs at a time per server; a job stops after 30 minutes, 1,000,000 examples, 512 MiB of example text or 1 GiB of files (`timeout`, `too_large`). A user may have 3 open jobs. `--queries`, `--include-failed`, `--max-examples` and `--max-bytes` are local only. A job that was running when the server restarted fails with `interrupted`; queue it again.
- **Manifest.** `consent.basis` is `server-scope-me`, `server-user-consent` or `server-require-user-consent-off`; `consent.subjects` lists the user ids whose records the job read.

## Legal note

The operator who builds and uses a dataset is responsible for the right to use the material, including employment agreements, client confidentiality, and third-party code or text in records and session transcripts.
