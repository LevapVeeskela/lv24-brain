# LV24 Exchange Format (LvEF v1)

Curated records can be moved between brain instances with `brain export` and
`brain import`.

## Export

```powershell
brain export --out <dir-or-zip> [--project <id>] [--since <RFC3339>]
             [--include-ideas] [--include-memos] [--include-sessions]
             [--scrub [--strict]] [--json]
```

Writes `manifest.json`, `records.jsonl`, `projects.jsonl` and
`tombstones.jsonl` (empty in v1). Records are state, note, decision, attempt
and handoff by default. Ideas and memos are opt-in kinds: `--include-ideas`
adds live ideas and `--include-memos` adds live (not trashed) memos, which are
personal notes and stay out otherwise (see [memos.md](memos.md)).
`--include-sessions` adds session records (metadata, counters, the reflection
`outcome` and `outcomeNote` when set, and summary); the machine-local event
logs and harness transcripts are never exported.
Ordering is deterministic and LF-terminated.

## Scrubbed export

`--scrub` writes a bundle for giving away rather than for backup: credentials
and personal data in every exported text are replaced with typed placeholders,
record ids lose the slug that repeats their title, and a scrub report is
printed and stored in `manifest.json` under `scrub`. Without the flag the
export is unchanged and round-trips; a scrubbed bundle does not (the original
values are gone), so keep the default for backups.

Replaced (package `internal/scrub`, shared with the training datasets of S6):

| Detector | Matches | Placeholder |
|---|---|---|
| `secret` | the credential patterns of the write-time redactor: private keys, provider tokens (GitHub, GitLab, OpenAI, Anthropic, Slack, AWS, Google, npm, Stripe), JWTs, `password=`-style assignments, the password of URL user-info, bearer and `Authorization` values, token query parameters | `<SECRET_n>` |
| `email` | ASCII e-mail addresses, also with the `@` encoded as `%40` | `<EMAIL_n>` |
| `phone` | numbers with a leading `+` or `00`, a parenthesised area code, the trunk forms `8 912 345-67-89` and `8-029-123-45-67`, or `123-456-7890`; 9 to 15 digits | `<PHONE_n>` |
| `ipv4`, `ipv6` | addresses; kept: loopback, unspecified, netmasks, dotted values after `v`, `version`, `release`, and hex-letter values with fewer than three groups (`Abc::Def`) | `<IPV4_n>`, `<IPV6_n>` |
| `home_path` | the user name in `C:\Users\<name>`, `C:\Documents and Settings\<name>`, `/mnt/c/Users/<name>`, `/c/Users/<name>`, `\\host\share\Users\<name>`, `/home/<name>`, `/var/home/<name>`, `/Users/<name>`, `/users/<name>`. A Windows profile name may contain spaces when the path continues after it; Unix names stop at whitespace | `<USER_n>` |
| `host` | known host names: the machine labels of exported session records and this machine's host name (full and short); the host of a UNC path `\\host\share` | `<HOST_n>` |
| `user` | known user names: session users, this account's user and display name, every name found in a home path of the bundle; the user of URL user-info (`https://alice@host`, `ssh://alice:…@host`) | `<USER_n>` |
| `url_query` | the query string of a URL and the fragment after it; without a query, a fragment is dropped only when it carries `key=value` pairs (an OAuth `#state=…&code=…`), and a plain anchor such as `#installation` stays. Dropped, not replaced | — |

Placeholders are numbered per line: the same value gets the same placeholder
in every field of one record, and different values get different numbers;
placeholders already present anywhere in the line are reserved first.
Generic and service account names are never treated as known names and are
left inside paths: `root`, `admin`, `administrator`, `user`, `test`, `guest`,
`node`, `ubuntu`, `debian`, `pi`, `vscode`, `ec2-user`, `app`, `git`,
`postgres`, `mysql`, `redis`, `nginx`, `www-data`, `runner`, `builder`,
`docker`, `dev`, `server`, `desktop`, `laptop`, `home`, `work`, `localhost`,
`Public`, `Default`. Known names shorter than three characters are ignored.
Text the brain already redacted at write time (`[redacted]`) is left as it is
and does not count as a credential. Scrubbing a scrubbed bundle changes
nothing.

Every string field of a record or project line goes through the detectors,
including source external ids (a web page stores its full URL there), item
keys, connection ids, provenance and harness session ids, topic keys,
subtypes, session models, project aliases and default branches. What stays as
it is, on purpose:

- project ids (`projectId`, project `id`, `scope.projects` in the manifest):
  every record references them and they are names the owner chose; rename a
  project before exporting if its id is sensitive;
- kinds, statuses and other enum values, dates and times, git commit hashes,
  machine ids (opaque ULIDs), external system names and proposal ids (their
  shape is validated on import, and they embed the connection id);
- `key` and `contentHash`, which are recomputed for the scrubbed line.

Record ids are remapped, because their slug is the title. One rule is applied
to every id-bearing field (the record id, relation targets, `supersedes` and
`supersededBy`, merge info, memo links, idea sources, ids quoted in text), so
references stay consistent, and references to records outside the bundle are
remapped the same way:

- `<kind>-<date>-<slug>-<ULID>` becomes `<kind>-<date>-scrubbed-<ULID>`;
- session ids (`ses-…`, a hash without a title) stay;
- any other (legacy) id becomes `<kind>-scrubbed-<first 16 hex digits of
  SHA-256 of the old id>` (`record-…` for an unknown prefix).

The report counts the remapped ids.

`--strict` (only with `--scrub`) drops every record in which a credential
pattern matched instead of replacing the value. Project lines are never
dropped, because records depend on them; their credentials are replaced.

The report has counts only, never matched text: replacements per detector in
the kept lines, per record kind or `project` (`examples`, `changed`,
`dropped`) and per field; the matches found in dropped lines are counted
apart (`droppedMatches`, `droppedDetectors`), and `remappedIds` counts the
remapped record ids. Each record line and each project line is one example
("lines" in the text report).

```text
exported 3 records, 1 projects to D:\share\bundle
scrub (strict): 8 replacements in 4 of 5 lines; 1 dropped (2 matches); 4 ids remapped
  email      2
  phone      1
  ipv4       1
  home_path  2
  user       1
  url_query  1
  attempt: 1 of 1 changed, 0 dropped (hypothesis 2)
  decision: 1 of 1 changed, 0 dropped (context 1)
  note: 1 of 2 changed, 1 dropped (body 3, title 1)
  project: 1 of 1 changed, 0 dropped (paths 1)
```

With `--json` the output is `{"created":true,"records":N,"scrub":{...}}`.
`--strict` without `--scrub` is a usage error (exit 2).

A scrubbed bundle is for giving away, not for re-import into the brain it
came from: its remapped ids are new ids there, so `brain import` creates the
records again next to the originals (nothing is overwritten and nothing
conflicts, but every record is duplicated). Into an empty brain it imports
cleanly.

Limits: the detectors are regular expressions, so a pass is a best effort, not
a guarantee. They miss:

- personal names in free text, and host names the brain does not know;
- non-ASCII e-mail addresses and addresses split by Markdown
  (`**alice**@example.com`);
- phone numbers written as bare digit runs, and domestic shapes other than
  the ones in the table (for example `912 345 67 89` without a prefix, or
  `030 1234567`);
- secrets with no known shape;
- `user@host` without a top-level domain outside a URL (it is not an e-mail).

A four-part version without a version word before it (`Go 1.27.0.1`) is
replaced as an IPv4 address. Not built yet from spec S6 §6: there is no
machine registry to read host names from, journal users and server accounts
are not fed in as known names, and `datasets.deny_terms` /
`datasets.allow_terms` have no configuration surface (the scrubber supports
deny and allow lists, but `brain export` passes none). Read a scrubbed bundle
before you share it.

## Import

```powershell
brain import --from <dir-or-zip> [--dry-run] [--json] [--create-projects]
```

Import is idempotent by content hash. Existing records with identical content
are reported as `unchanged`; differing content is reported as `conflict` and
never overwritten. Missing projects are created only with `--create-projects`.
Idea and memo lines in a bundle are imported with the same create-only rule on
a local or git store: an id already stored with the same content is
`unchanged`, other content under that id is a `conflict`, and a line the store
cannot hold (server mode, an invalid record) is skipped and reported.
Session lines follow the same rule, compared without `updated_at` (the store
stamps its own revision on write); the same harness session already stored
under another id is a `conflict`. Engine 0.29.0 and older do not know the
`session` kind: they import the records that sort before the first session line
of a project, then stop with `unknown kind session` and mark the import run
`failed`. Export with `--include-sessions` only for 0.32.0 or newer engines.
Skips, conflicts and quarantined rows are reported but are not treated as
failures (exit 0 unless a real read/write/system error occurs).

0.21.1 parallel-write hardening: imports take a global import lock when the
store can serialize runs, compute a staged plan before publishing, write an
import manifest under `backups/import-*` when a data directory is available, and
report reruns idempotently without leaving ambiguous partial state.

## Round trip

`export -> import -> export` is byte-identical for the same data. Zip
containers use store/deflate only and are guarded against path traversal and
zip bombs.

## Server mode

In server mode `brain export` and `brain import` call `POST /v1/export` and
`POST /v1/import`; the server builds and reads the same zip. Differences from
a local bundle:

- Only `.zip` files; `--include-ideas`, `--include-memos` and `--scrub` are
  refused (ideas and memos never leave the machine that wrote them).
- `--scope me|org|user:<id>` and `--reason` choose and justify what is
  exported; `--visibility` sets the visibility of imported records (default
  `private`, since LvEF carries no visibility).
- The manifest may list `scope.omittedKinds`: kinds the server holds that the
  format does not carry yet (relations, takeaways, proposals). Carrying them
  needs a format change (new record kinds with their own key and hash rules),
  so they are named rather than dropped silently.
- An import writes only state, notes, decisions, attempts and handoffs; it
  keeps created dates but stamps owner and update time, and fields the
  server does not store (for example decision `paths`) are listed per kind in
  the summary's `droppedFields`. A server export is not byte-identical after a
  round trip (update times change); record ids, content and created dates
  are.
- A server archive is written with `manifest.json` last and is complete only
  when it verifies (file sizes, SHA-256 and record counts against the
  manifest); `brain export` checks that before it keeps the file, so a
  stream cut anywhere, or by a proxy that also drops the completion trailer,
  is never kept. Both directions share one set of limits (200,000 records,
  256 MiB decompressed, 4 MiB per line), so every completed export imports.

See [deploy.md](deploy.md#export-and-import-lvef) and
[security.md](security.md#lvef-export-and-import-on-the-server-033).
