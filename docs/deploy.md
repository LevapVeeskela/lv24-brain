# Deploy a brain server

Documentation site: https://brain.lv24.by.

The v1 server is single-node: one `brain-server` container plus Postgres,
managed by Docker Compose. There is no cloud dependency and no paid service.

## Files

| File | Purpose |
|---|---|
| `deploy/Dockerfile` | Multi-stage build of `brain-server`: a Node stage builds the web console, the Go stage embeds it; non-root Alpine runtime. Release images are published from it to `ghcr.io/levapveeskela/lv24-brain-server`. |
| `deploy/docker-compose.yml` | `brain-server` + Postgres, healthchecks, volumes. |
| `deploy/.env.example` | Environment template. Copy to `deploy/.env`; never commit it. |
| `deploy/nginx.conf.example` | Reverse-proxy example: TLS, server-sent events, transcript upload size, forwarded headers. |
| `deploy/backup.sh` | Backup example: `pg_dump` with a restore check into a scratch database, for cron or a systemd timer. |
| `deploy/goreleaser.yaml` | Release binaries used by the CLI updater. |

## Requirements

- Docker Engine 24+ with Compose v2.
- For shared access, an HTTPS origin served through a reverse proxy you control.
- A backup location outside the Docker volumes.

Postgres is published only on the internal Compose network. Do not add a
`ports:` mapping for `5432`; there is no public database access in v1.

## Quick start

```sh
cd deploy
cp .env.example .env
# Fill every required value in .env.
docker compose --env-file .env -f docker-compose.yml up -d --build
docker compose --env-file .env -f docker-compose.yml ps
```

PowerShell uses the same commands.

### Prebuilt image

Every release publishes `ghcr.io/levapveeskela/lv24-brain-server` for
`linux/amd64` and `linux/arm64` with tags `X.Y.Z`, `X.Y` and `latest` (stable
releases only). To skip the local build, pin a release in `.env`:

```sh
BRAIN_SERVER_IMAGE=ghcr.io/levapveeskela/lv24-brain-server:0.34.0
```

then pull and start without `--build`:

```sh
docker compose --env-file .env -f docker-compose.yml pull brain-server
docker compose --env-file .env -f docker-compose.yml up -d --wait --no-build
```

For a reproducible installation, record the release image digest and use
`repository@sha256:<digest>` as `BRAIN_SERVER_IMAGE`. For single-operator access,
keep the default loopback binding and use an SSH tunnel to port 8080. Open the
console at the same origin as `BRAIN_PUBLIC_URL` if you set it. Use the HTTPS
reverse proxy below when other users or machines need access.

Generate local secrets (never reuse these examples):

```sh
openssl rand -base64 48
```

```powershell
$bytes = New-Object byte[] 48
[Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
[Convert]::ToBase64String($bytes)
```

`BRAIN_DB_PASSWORD` and `BRAIN_DATABASE_URL` are separate values on purpose.
Keep the password in the URL in sync with `BRAIN_DB_PASSWORD`, and
percent-encode URL-special characters in the URL form. `BRAIN_JWT_SECRET` must
be at least 32 bytes.

Check health:

```sh
curl -fsS http://127.0.0.1:8080/health
curl -fsS http://127.0.0.1:8080/ready
curl -fsS http://127.0.0.1:8080/version
```

The container is read-only apart from `/tmp` and the `brain_data` volume. It
runs as UID/GID `10001` and drops new privileges.

## Environment

| Variable | Required | Meaning |
|---|---|---|
| `BRAIN_JWT_SECRET` | yes | JWT signing key, at least 32 bytes. |
| `BRAIN_ISSUER` | no | JWT issuer, default `lv24-brain`. Change it only when another service validates the tokens. |
| `BRAIN_AUDIENCE` | no | JWT audience, default `lv24-brain-api`. |
| `BRAIN_ACCESS_TTL` | no | Access-token lifetime as a Go duration, default `15m`. |
| `BRAIN_REFRESH_TTL` | no | Refresh-token lifetime as a Go duration, default `720h`; must be longer than `BRAIN_ACCESS_TTL`. |
| `BRAIN_DATABASE_URL` | yes | Postgres URL for server persistence. `DATABASE_URL` is accepted as a fallback when set directly. |
| `BRAIN_DB_PASSWORD` | yes | Postgres password; keep in sync with the URL. |
| `BRAIN_DATABASE_BACKUP_CONFIRMED` | conditional | Set to `1` to allow pending migrations on an existing schema after a backup. |
| `BRAIN_DATABASE_TIMEOUT` | no | Database health/migration timeout, default `30s`. |
| `BRAIN_DATABASE_MAX_CONNS` | no | pgx pool size per replica, default `10` (1-200). Keep the total across replicas under Postgres `max_connections`. |
| `BRAIN_DATABASE_STATEMENT_TIMEOUT` | no | `statement_timeout` for every connection, default `30s`; `0` disables. Applies to startup migrations too. |
| `BRAIN_METRICS_ENABLED` | no | Set to `1` to serve Prometheus metrics on `BRAIN_METRICS_ADDR`. Off by default. |
| `BRAIN_METRICS_ADDR` | no | Metrics listener, default `127.0.0.1:9090`. Separate from the API port; the endpoint has no authentication. |
| `BRAIN_RETENTION_DISABLED` | no | Set to `1` to stop the in-process retention job. |
| `BRAIN_AUDIT_RETENTION` | no | Audit event retention, default `180d` (`Nd` or a Go duration). |
| `BRAIN_REVISION_RETENTION` | no | Retention for revisions no audit event or entity still references, default `90d`. |
| `BRAIN_RETENTION_INTERVAL` | no | Time between retention runs, default `6h`. |
| `BRAIN_BOOTSTRAP_ADMIN_LOGIN` | no | First local administrator login. |
| `BRAIN_BOOTSTRAP_ADMIN_PASSWORD` | no | First administrator password; set with the login. |
| `BRAIN_OIDC_ISSUER` | no | OIDC issuer URL; empty disables OIDC. |
| `BRAIN_OIDC_CLIENT_ID` | with OIDC | OIDC client id. |
| `BRAIN_OIDC_CLIENT_SECRET` | no | OIDC client secret for confidential clients. |
| `BRAIN_OIDC_REDIRECT_URL` | with OIDC | Public callback URL. |
| `BRAIN_OIDC_GROUPS_CLAIM` | no | ID-token claim with group names, default `groups`. |
| `BRAIN_OIDC_SCOPES` | no | Comma-separated OIDC scopes, default `openid,profile,email`. |
| `BRAIN_OIDC_DEFAULT_ROLE` | no | Role when no group mapping matches: `viewer`, `member` or `admin`; default `viewer`. |
| `BRAIN_OIDC_GROUP_ROLES` | no | Comma-separated `group=role` mappings; empty maps no groups. |
| `BRAIN_OIDC_ALLOW_SIGNUP` | no | `false` refuses the first OIDC login of a user unknown locally; default `true`. |
| `BRAIN_OIDC_DISPLAY_NAME` | no | Name of the identity provider on the web console's sign-in button (`GET /v1/auth/methods`); default `Single sign-on`. |
| `BRAIN_CONSOLE` | no | `off` disables the embedded web console: `/` answers `404` and the API is unchanged. Default on. See [Web console](#web-console). |
| `BRAIN_CONSOLE_INSECURE_COOKIES` | no | `1` sends the console's refresh cookie without `Secure` and under the name `brain_rt` instead of `__Host-brain_rt`, for a loopback test stand over plain HTTP; logs a warning at start. Needs `BRAIN_PUBLIC_URL` set to an `http` URL on `localhost`, `127.0.0.0/8` or `[::1]`; startup is refused when it is empty, `https` or another host. |
| `BRAIN_LOGIN_RATE_LIMIT` | no | Login attempts per minute, applied per client address and per account; default `20`, `0` disables. |
| `BRAIN_TRUSTED_PROXIES` | no | Comma-separated IPs/CIDRs of reverse proxies whose `X-Forwarded-For` is trusted for rate limiting. Under Compose the peer is the Docker network gateway (for example `172.16.0.0/12`). Empty ignores the header. |
| `BRAIN_PUBLIC_URL` | no | External origin (`https://host[:port]`, no path) for links the server hands out, such as the device verification link. Set it behind a reverse proxy; empty derives the origin from the request (forwarded headers only from trusted proxies). |
| `BRAIN_MACHINE_IDLE_EXPIRY` | no | Refuse a machine token whose machine was not seen for longer (`401 machine_expired`); Go duration, default `2160h` (90 days), `0` disables, otherwise at least `1h`. |
| `BRAIN_DATA_DIR` | no | Server file storage. Work-session transcripts go to its `transcripts/` subdirectory, dataset job files to `datasets/` (S6). Compose sets `/var/lib/lv24-brain` on the `brain_data` volume; empty disables transcript uploads and dataset jobs (`503`). |
| `BRAIN_MAX_BODY_BYTES` | no | Limit of a JSON request body in bytes, default `1048576` (1 MiB), range 1024 to 16777216. Transcript uploads have their own 20 MiB limit. |
| `BRAIN_SSE_HEARTBEAT` | no | Heartbeat of the event and log streams, default `15s` (1s to 5m). A proxy read timeout must be longer. |
| `BRAIN_SSE_RETRY` | no | Reconnect delay the streams suggest to clients, default `3s` (100ms to 1m). |
| `BRAIN_SHUTDOWN_TIMEOUT` | no | How long a stop waits for open requests, default `10s` (1s to 2m). Compose gives the container `stop_grace_period: 30s`. |
| `BRAIN_CONNECTOR_TIMEOUT` | no | Timeout of one server-side connector run, default `5m` (10s to 1h). |
| `BRAIN_GITHUB_BASE_URL`, `BRAIN_GITHUB_REPOS` | no | GitHub connector runs on the server: API base URL (empty is github.com) and comma-separated `owner/repo` targets. See [Connectors on the server](#connectors-on-the-server). |
| `BRAIN_GITLAB_BASE_URL`, `BRAIN_GITLAB_PROJECTS` | no | GitLab connector runs: API base URL and comma-separated project paths. |
| `BRAIN_IMAP_ACCOUNT`, `BRAIN_IMAP_ADDRESS`, `BRAIN_IMAP_USERNAME`, `BRAIN_IMAP_FOLDERS`, `BRAIN_IMAP_PASSWORD_KEY` | no | IMAP connector runs: account name, `host:port`, login, comma-separated folders and the secret key of the password (default `imap/<account>/password`). |
| `BRAIN_ADDR` | no | In-container listen address; Compose sets `0.0.0.0:8080`. |
| `BRAIN_BIND_ADDR` | no | Host bind address, default `127.0.0.1`. |
| `BRAIN_PORT` | no | Host port, default `8080`. |

Every variable above is passed to the server by `deploy/docker-compose.yml`
and listed in `deploy/.env.example` (optional ones commented out), and the
example lists nothing the server or Compose does not read;
`TestDeployComposeAndEnvExampleMatchTheServer` in `internal/server` checks
both files against the variables the server code reads. Server auto-update is
not implemented and has no variable.

Keep `deploy/.env` out of Git. The repository `.gitignore` already ignores
`.env` while allowing `.env.example`.

The Compose file always supplies `BRAIN_DATABASE_URL`, so the stack uses
Postgres. Running `brain-server` without that URL (or `DATABASE_URL`) uses the
in-memory store, which is development-only and loses data on restart. See
[quickstart.md](quickstart.md) for the standalone server path.

## Web console

Since 0.34.0. `brain-server` serves a browser console at `/` from the
same port and origin as the API: sign-in, the user pages and, by role, the
admin pages. It is built from `web/console` and embedded into the binary, so
there is no second service. Every API and probe route (`/v1/...`, `/health`,
`/ready`, `/version`, `/openapi.json`) keeps precedence. An unknown route
now answers the JSON `404` envelope (`{"error":{"code":"not_found",...}}`);
before 0.34 it answered Go's plain-text `404`. A binary built without the
console (plain `go build`) serves a placeholder page at `/` that says how to
build it. A source build gets the console only after
`sh deploy/console-build.sh` (Node 22 or newer); the release image, the
`brain-server` binaries of the GitHub release and `brain serve` in the release
`brain` binaries embed it.

- **Off switch.** `BRAIN_CONSOLE=off` removes the console; `/` answers `404`.
- **Paths that never fall back to the console.** These answer their real
  route or the JSON `404`, never the console page: anything under `/v1/`,
  `/api/`, `/.well-known/`, `/health/`, `/ready/` and `/version/`; anything
  starting with `/openapi`; and exactly `/health`, `/ready`, `/version`,
  `/healthz`, `/readyz`, `/livez`, `/metrics`, `/status` and `/ping` (case
  is ignored). Every other extension-less `GET` path answers the console's
  `index.html` with `200`, so a probe on a mistyped path looks healthy:
  point liveness and readiness probes at `/health` and `/ready` only. A
  method other than `GET` or `HEAD` on a path that is no route answers the
  JSON `404`; a real route with the wrong method answers `405`.
- **HTTPS.** The console keeps its refresh token in an `HttpOnly`, `Secure`,
  `SameSite=Strict` cookie named `__Host-brain_rt`. Browsers store `Secure`
  cookies only over HTTPS (and on `localhost`), so serve the console through
  the TLS proxy. For a loopback test stand over plain HTTP set
  `BRAIN_CONSOLE_INSECURE_COOKIES=1` together with
  `BRAIN_PUBLIC_URL=http://localhost:<port>` (or `127.0.0.1`, `[::1]`). The
  server refuses the switch when `BRAIN_PUBLIC_URL` is empty, `https` or any
  other host. It does not look at `BRAIN_ADDR`: inside the container that is
  `0.0.0.0` by design, so keep `BRAIN_BIND_ADDR=127.0.0.1` on such a stand.
- **Behind a proxy, set `BRAIN_PUBLIC_URL`.** Cookie requests must carry an
  `Origin` equal to the server's own origin. The server uses
  `BRAIN_PUBLIC_URL` when it is set, otherwise the request's scheme and
  `Host` (forwarded headers only from `BRAIN_TRUSTED_PROXIES`). Set it to the
  origin users type in the browser, for example `https://brain.example.com`.
  The proxy must pass `Origin`, `Cookie`, `X-Brain-Console` and `Set-Cookie`
  unchanged and add no CORS headers: the console is same-origin.
- **API-only image.** `docker build -f deploy/Dockerfile --build-arg CONSOLE=off
  -t lv24-brain-server:api .` skips the Node build and embeds the
  placeholder; run it with `BRAIN_CONSOLE=off` to answer `404` at `/`.
  `CONSOLE` takes only `on` or `off`. Only BuildKit (the default builder)
  skips the unused stage; the legacy builder (`DOCKER_BUILDKIT=0`) builds the
  Node stage even with `CONSOLE=off`.

The security model of the cookie (the two required headers, the CSP, what is
never stored in the browser) is in
[security.md](security.md#web-console-sign-in-034).

How to use the console, page by page and by role, and what to check when sign-in
fails behind a proxy: [console.md](console.md).

### API changes for the console (0.34)

All are additive except the search keys, the JSON `404`, `user.authSource`
and the `visibility_not_allowed` code; `openapi.json` documents each.

- **Search hits use the documented keys.** `GET /v1/search` items now carry
  `id`, `projectId`, `kind`, `title`, `snippet`, `score` and the optional
  keys of the `SearchHit` schema in camelCase; before 0.34 they used Go field
  names (`ID`, `ProjectID`, ...). The CLI of every release decodes both,
  because Go matches JSON keys without regard to case. A script reading the
  raw answer must switch to the new keys. Zero times are left out instead of
  `0001-01-01T00:00:00Z`.
- **Pages count what the caller gets.** Quarantined records (left out unless
  `include_unreviewed=true`) and sessions in projects the caller may not read
  are dropped in the query, before `limit` and `offset`, on the record lists
  and `GET /v1/sessions`. A short page now means the end of the list.
- **`createdBy=me|<user id>`** on `GET /v1/projects/{id}/{notes,decisions,
  attempts,handoffs}`, `GET /v1/sessions`, `GET /v1/takeaways` and
  `GET /v1/proposals`, and on `GET /v1/search` (applied before ranking and
  `limit`). Another user's id without the right to read other users' private
  data is `403 forbidden`. On sessions and proposals a `createdBy` that names
  another user than `user` is `400`; `user=me` names the caller as well, so
  `user=me&createdBy=me` agree.
- **`GET /v1/hooks/health?userId=me`** reads only the caller's own machines,
  without an access reason or audit row. Without `userId` an admin still gets
  every user's machines, audited.
- **Unreadable project on the record lists.** The per-kind lists answer
  `404 not_found` when the project does not exist or the caller may not read
  it; the two cases look the same.
- **Record list bounds.** The per-kind record lists document `limit` (default
  50, at most 500; larger values are capped), `offset` and
  `include_unreviewed` (a boolean, else `400`).
- **Relations of an `org` record.** `GET /v1/relations?project=&source=` (or
  `target=`) works for a caller who can read that `org` record without
  project access; only relations to other `org` records are listed.
- **`X-Access-Reason-Encoded`.** The access reason percent-encoded as UTF-8
  (`encodeURIComponent`); it wins over `X-Access-Reason`; bad encoding, a
  value that decodes to empty or blank text, or a line or paragraph separator
  (U+2028, U+2029) is `400 invalid_argument` on any route. Both headers are
  declared on every operation whose handler reads them; a drift test keeps
  that list equal to the code.
- **`GET /v1/stats/mine`.** Counts of the caller's own notes, decisions,
  attempts and handoffs (quarantined ones included), takeaways in every status
  (`proposed`, `accepted`, `rejected`, `retired`; `takeawaysProposed` counts
  the `proposed` ones) and work sessions of the last 7 days, including
  sessions without a project; no audit row.
- **Disable and enable accounts.** `POST /v1/users/{id}/disable` and
  `/enable` (optional body or query `revision`; the answer is the `User`).
  `User` gains `disabledAt`, omitted while the account is enabled. A
  disabled account's every credential answers `401`; see
  [security.md](security.md#disabled-accounts-034). Codes:
  `403 cannot_disable_self`, `409 last_admin`, `409 last_superadmin`,
  `409 conflict`; `POST /v1/tokens` for a disabled account is
  `409 user_disabled`.
- **User and project directories.** `GET /v1/users` takes `q` (login or
  display name), `role`, `state` (`enabled`, `disabled`), `limit` (1 to
  500, larger values capped) and `offset`; `GET /v1/projects` takes `q` (id
  or name), `limit` and `offset`. Both answers add `total`, the number of
  rows the filters match before paging; it is the first list with a total,
  carried in the `{items, total}` envelope. Without `limit` both answer the
  whole filtered list, as before, so older clients see everything. A bad
  value is `400`.
- **`GET /v1/users/{id}/stats`** (`users.manage`; for another user also
  `records.read_others_private`): the counts of `GET /v1/stats/mine` for
  that user plus `machines` (active machines). Another user's counts are an
  audited read with the access-reason rules
  ([security.md](security.md#settings-client-policy-and-the-audit-of-reads-034)).
- **Documented request and response bodies.** `PATCH /v1/users/{id}`,
  `PATCH /v1/projects/{id}`, `PUT /v1/projects/{id}/state`, the `PATCH` of
  notes, decisions and attempts, `POST /v1/projects/{id}/handoffs` and both
  review routes document their request body; `GET /v1/projects/{id}/members`,
  `PUT /v1/projects/{id}/members/{user}` and `PUT /v1/projects/{id}/access`
  their answer (`ProjectAccess`, `ProjectMember`). A drift test fails when a
  handler that decodes a JSON body has no documented request schema.
- **`GET /v1/admin/status`** (`audit.read`): build, readiness and the
  database schema version (`schemaVersion`, `supportedSchemaVersion`); with
  PostgreSQL also `retention` (whether this process schedules runs, the
  interval, this process's next run, and the last run of any replica with
  its outcome and the rows removed per table) and `counts` (row counts of
  17 main tables, each capped at 100000 with `atLeast`, so a count reads at
  most 100001 rows per table). Counts are cached per process for 20
  seconds (`countedAt`, `ageSeconds`), each table's count has a 500 ms
  statement timeout and a pass has 3 s (a client that goes away does not
  cut it). A table one pass cannot count keeps the previous pass's value,
  marked `stale: true` with its own `ageSeconds`; with no earlier value it
  is reported `unknown: true` (rows 0) while the others are still
  counted. The public
  `/health`, `/ready` and `/version` are unchanged.
- **Setting versions.** `GET /v1/settings` items carry `version`; `PUT
  /v1/settings/{key}` accepts `expectedVersion` and answers `409 conflict`
  with the current setting when it is stale.
- **Log paging and resume.** `GET /v1/logs` takes `before=<seq>` (older
  page) and `after=<seq>` (newer page) and answers `epoch` (the ring's name
  for this process start), `oldestSeq`, `latestSeq`, `missed` and `reset`
  next to `items`; a cursor sent with another `epoch=` is reset. `GET
  /v1/logs/stream` starts with an `epoch` event, gives every record the id
  `<epoch>:<seq>`, takes `after=<seq>&epoch=` (or `Last-Event-ID`) and sends
  `gap` or `reset` events when the position is no longer in the ring or
  comes from an earlier process. On both, `after=0` means "from the oldest
  record the ring keeps" (a client that listed an empty ring opens the
  stream with it and loses nothing in between); without `after=` the list
  is the newest records and the stream sends new records only.
- **Links, CSV, recipes, filters.** `POST /v1/export/link` with
  `GET /v1/export/download?link=`, `POST /v1/audit/csv-link` with
  `GET /v1/audit/csv?link=`, `GET /v1/datasets/recipes`,
  `GET /v1/projects?access=restricted|open` and the import `planHash`
  ([security.md](security.md#download-links-audit-csv-plan-binding-and-setting-versions-034)).
- **`user.authSource` is the account's source.** `GET /v1/auth/me` now
  reports `local` or `oidc` for the account, like the login and refresh
  answers already did; before 0.34 it reported `jwt` for a login session
  and `api_token` for an API token there. How the request authenticated stays in the
  top-level `authSource` of `GET /v1/auth/me` (`jwt` or `api_token`), which
  the CLI reads; nothing in the server or the CLI compared `user.authSource`.
- **Work session answers are fully documented.** The `WorkSession` schema
  lists `git`, `counters`, `endReason`, `model`, `outcome`, `outcomeNote`,
  `summary` and `user`, which the server always returned, and marks every
  field the server always sends as required.
- **`GET /v1/sessions`** takes `until` (RFC 3339, started at or before) and
  `outcome` (`success`, `partial`, `failed`, `abandoned`).
- **`GET /v1/takeaways`** takes `session`, the first producing session
  (sessions that only reinforced a takeaway do not match), and with it
  `harness` (compared case-insensitively). A takeaway stores that session as
  the work-session id when the engine knew it, else as the native id; one
  request matches both forms: a work-session id (`ses-...`) also matches the
  native id of that session with its harness, and a native id with
  `harness` also matches the work-session ids of the sessions with that
  native id and harness (at most the 50 newest such sessions; older ones of
  the same native id are not matched). Only sessions the caller may read add their other
  form (an unreadable session answers like an unknown one); reading another
  user's private session writes its access-audit row. Both are applied
  before `limit` and combine with `createdBy`.
- **Access-audit rows name people.** `GET /v1/access-audit/mine` and
  `GET /v1/access-audit` add `actorLogin`, `actorDisplayName`,
  `subjectLogin` and `subjectDisplayName`, resolved when listed; a deleted
  account keeps its id and has no name.
- **One-call proposal promotion.** `POST /v1/proposals/{id}/promotion`
  (body `projectId`, optional `as`, `status`, `visibility`, `force`,
  `allowDuplicate`, `claim`) builds the record on the server from the stored
  proposal with the mapping and provenance of `brain promote` and, in one
  transaction under the proposal's lock, writes the record, marks the
  proposal promoted and writes the audit row. A repeat answers 200 with the
  same record. Refusals: `409 proposal_dismissed`, `proposal_stale` (pass
  `force`), `proposal_claimed`, `proposal_changed` (retry),
  `duplicate_record` and `proposal_imported_elsewhere` (pass
  `allowDuplicate`), `422 proposal_kind_unsupported` (ideas). For
  `duplicate_record` and `proposal_imported_elsewhere`, `error.details.record`
  (`{kind, id, projectId}`) names the existing record when the caller may
  read it; the error envelope's `details` object is new and additive. The
  answer's `record` carries `reviewed` (false for a promoted memory import,
  which stays quarantined) and `visibility`. The four-call
  flow (claim, record create, `.../promote`, release) keeps working;
  `brain promote` in server mode uses the new route and falls back to the
  four calls against an older server, which it recognises by the router's
  plain 404 or 405 (no JSON error code); a JSON error from a server that has
  the route is reported, never retried another way. Replaying an already
  promoted proposal answers its record even while another client holds a
  claim on it, and a promotion ends the proposal's claim.
- **`visibility_not_allowed`.** A visibility wider than the caller's role
  may give is still `403`, now with the code `visibility_not_allowed`
  instead of `forbidden`, on the record creates, the promotion route, the
  takeaway create, the three share routes and `POST /v1/import`
  ([security.md](security.md#visibility-034) lists them). Other `403`s keep
  `forbidden`; clients that map by status are unaffected.
- **Record create bodies are documented.** `NoteCreate`, `DecisionCreate`
  and `AttemptCreate` describe the bodies of the three create routes, and the
  takeaway `PUT` documents its `takeaway` object (`Takeaway`).
- **Graph answers are typed.** `GET /v1/graph` documents its node, edge and
  stats objects. For `scope=user:<id>` the order is 403 (no admin right,
  whether or not the user exists), then 404, then `access_reason_required`.

## Work sessions

Clients in server mode upload their harness work sessions to
`/v1/sessions` (schema 15). Writes need a machine-bound token
(`brain login --server` enrols the machine); a plain API token or
`BRAIN_TOKEN` gets `403 machine_token_required`, and the client keeps the
session and its events locally.

- Sessions are private to their owner by default; an admin read of another
  user's private session is recorded like other private reads. A session with
  `visibility: project` is readable by project readers.
- Events are uploaded at the level of the server policy (`capture.level`,
  default metadata: no prompt text or tool targets); see Server settings.
  Limits: 100 events and 2 MiB per batch, 2000 events and 2 MiB per session
  (later events are dropped and counted), 600 events per minute per machine
  (`429` with `Retry-After`). Events that cannot be delivered (network error,
  `5xx`, `429`, `401`) wait in the client outbox; replay them with
  `brain sync --outbox`.
- Transcripts are off: uploads answer `403 transcript_upload_disabled` unless
  `capture.transcript_upload` is true and `capture.level` is `full`. When
  allowed, each session's gzip transcript is stored as one file in
  `$BRAIN_DATA_DIR/transcripts/`, at most 20 MiB compressed and 200 MiB
  decompressed. The owning machine may replace it; there is no read or delete
  route. Include the `brain_data` volume in host backups if transcripts are
  enabled; they can hold prompt text and tool output.

## Connectors on the server

`POST /v1/connectors/run` (admin) runs a GitHub, GitLab or IMAP connector in
the server process. Targets come from the `BRAIN_GITHUB_*`, `BRAIN_GITLAB_*`
and `BRAIN_IMAP_*` variables (or the request's project filter when the target
list is empty); tokens and the IMAP password come from `BRAIN_SECRET_<KEY>`
variables, for example `BRAIN_SECRET_GITHUB_TOKEN`. Compose does not pass any
`BRAIN_SECRET_*` variable: add the ones you need to the `brain-server`
`environment:` block yourself, reading them from `deploy/.env`, so a stock
deployment carries no connector credential.

## Server logs and hook health

The server keeps its recent log records in memory (5000 records or 8 MiB,
whichever is reached first; lost on restart) next to the stderr output that
`docker compose logs` shows. Admins read them with `GET /v1/logs`
(`level`, `since`, `q`, `limit`, and from 0.34 the `before`/`after` cursors with `epoch`, see
[API changes for the console](#api-changes-for-the-console-034)) or follow them with `GET /v1/logs/stream`
(server-sent events, through the proxy rules above). Both the ring and stderr
are redacted: token-shaped values (including the server's own `brain_`
tokens, event tickets, device codes, cookies and `password=`-style values) in
messages and attributes, and every attribute named like a secret (`token`,
`password`, `authorization`, `ticket`, ...), are replaced by `[redacted]`.
At most 8 log streams are open at once.

`GET /v1/hooks/health` reports, per enrolled machine, when its hooks last
reported a work session, per harness, and flags active machines that stayed
silent longer than `staleAfter` (default `24h`). Members see their own
machines; admins see all of them, and those reads are written to the access
audit. See [runbook.md](runbook.md#server-logs-and-hook-health).

## Server settings

Schema 16 (migration `0016_settings_access_audit`) adds `server_settings`
and `access_audit`. Settings are read by admins (`GET /v1/settings`) and
changed by a superadmin (`PUT /v1/settings/{key}` with `{"value": ...}`;
`null` clears). A key that is not set uses its default; for the two
retention keys with a consumer the default is the environment value.

| Key | Type | Default | Applied by |
|---|---|---|---|
| `visibility.sessions` | `private`, `project` | `private` | new work sessions without a visibility |
| `visibility.takeaways` | `private`, `project`, `org` | `private` | new takeaways without a visibility |
| `visibility.knowledge` | `private`, `project`, `org` | `project` | new records without a visibility |
| `capture.level` | `off`, `metadata`, `prompts`, `excerpt`, `full` | `metadata` | client upload level; server limit when enforced |
| `capture.enforce` | bool | `true` | server refuses events above `capture.level` |
| `capture.transcript_upload` | bool | `false` | transcripts, only with level `full` |
| `reflection.mode` | `off`, `agent`, `worker`, `both` | `agent` | published in `/v1/policy`; on create the server refuses a takeaway whose declared origin the mode excludes (`off`: agent and worker, `agent`: worker, `worker`: agent) |
| `reflection.worker` | bool | `false` | stored only (the server runs no reflection worker) |
| `retention.audit_days` | int 30..3650 (the environment value may be lower) | `BRAIN_AUDIT_RETENTION`, else 180 | retention of `audit_events` and `access_audit` |
| `retention.revisions_days` | int 1..3650 | `BRAIN_REVISION_RETENTION`, else 90 | retention of `revisions` |
| `retention.session_events_days` | int 1..3650 | 90 | stored only (no sweep yet) |
| `retention.transcripts_days` | int 1..3650 | 30 | stored only (no sweep yet) |
| `datasets.enabled` | bool | `false` | dataset jobs (`/v1/datasets`); off refuses creating a job and minting a download link with `403 datasets_disabled` and every download with `404`; listing and reading jobs, cancel, delete and the consent routes keep working |
| `datasets.require_user_consent` | bool | `true` | `scope=org` dataset jobs: only users with consent `org` (false: every user) |
| `datasets.retention_days` | int 1..3650 | 7 | expiry of a new dataset job; an hourly sweep deletes expired jobs and their files |
| `access.audit_admin_reads` | bool | `true` | audit of admin reads of private data |
| `access.require_reason` | bool | `false` | `X-Access-Reason` required on those detail reads |

Clients fetch `GET /v1/policy` (capture and reflection values only) at
session start and cache it for 24 hours; see `docs/security.md`.

The migration creates two empty tables and three indexes, with
`lock_timeout = 5s`; it locks no existing table. Take a backup and set
`BRAIN_DATABASE_BACKUP_CONFIRMED=1` as for every schema change; an older
`brain-server` refuses a schema-16 database.

Schema 19 adds the reflection program (S4 §8): `0017_relations` (typed
relations between records, one row per source, target and verb),
`0018_takeaways` (takeaways with a visibility, `takeaway_votes`, one per user
and takeaway, and `takeaway_status_log`) and `0019_proposals` (proposals,
keyed by owner and id). All three create new empty tables and indexes with
`lock_timeout = 5s` and lock no existing table; they are forward-only. Take a
backup and set `BRAIN_DATABASE_BACKUP_CONFIRMED=1`; an older `brain-server`
refuses a schema-19 database. Records, takeaways and proposals of a local or
git store are not copied by the migration; they reach the server through the
export/import path.

Schema 20 (`0020_dataset_jobs`, S6 §8) adds `users.dataset_consent`
(`none`, `own`, `org`; every existing user gets `none`) and the
`dataset_jobs` table with three indexes. The column is added with a constant
default, so PostgreSQL does not rewrite `users`; the lock on `users` is
short and bounded by `lock_timeout = 5s`. Forward-only: take a backup and set
`BRAIN_DATABASE_BACKUP_CONFIRMED=1`; an older `brain-server` refuses a
schema-20 database.

Schema 21 (`0021_dataset_consent_check`) adds the `users.dataset_consent`
check constraint where 0020 left it out: 0020 looked the constraint up by
name in the whole database, so a schema migrated while another schema of
the same database already had it got no check. 0021 adds it to the `users`
table of the current schema when that table lacks it, and does nothing
otherwise. Forward-only, like every migration.

Schema 22 (`0022_user_disabled`, 0.34) adds the nullable
`users.disabled_at`; every existing account stays enabled. A column without
a default changes only the catalog, under a short lock bounded by
`lock_timeout = 5s`. Forward-only: take a backup and set
`BRAIN_DATABASE_BACKUP_CONFIRMED=1`; an older `brain-server` refuses a
schema-22 database.

Schema 23 (`0023_settings_versions_retention_runs`, 0.34) adds two
new, empty tables: `server_setting_versions` (every existing setting starts
at version 0) and `retention_runs` (filled by the next retention run). No
existing table is rewritten. Forward-only, as above.

Dataset jobs (0.34). `brain-server` runs one dataset job at a time, in its
own process, writing into `$BRAIN_DATA_DIR/datasets/<job id>/`; with
`BRAIN_DATA_DIR` empty the dataset routes answer `503 datasets_unavailable`.
A job is limited to 30 minutes, 1,000,000 examples, 512 MiB of example text
and 1 GiB of files; a user may have 3 open jobs and the server 50. On
restart a job that was running is marked `failed` (`interrupted`) and its
partial files are removed; queued jobs keep their place. Job files are not
part of the database backup and need none: a finished dataset can be built
again. Deleting an account deletes its jobs; the hourly sweep then removes
their files. Size memory for the largest org job: it reads its snapshot of
the organisation's records into memory before the 512 MiB example text limit
applies, so allow the size of the records the job covers on top of the
server's normal use. Download links carry a bearer secret in the query string
(`/v1/datasets/<id>/download?link=dsl_...`); the reverse proxy must not log
it. In nginx turn the access log off for that location, or log `$uri` rather
than `$request`:

```nginx
location ~ ^/v1/datasets/[^/]+/download$ {
    access_log off;
    proxy_buffering off;
    proxy_pass http://127.0.0.1:8080;
    proxy_read_timeout 10m;
}
```

[deploy/nginx.conf.example](../deploy/nginx.conf.example) has this location.
The export and audit CSV links of 0.34 (`/v1/export/download?link=xpl_...`,
`/v1/audit/csv?link=acl_...`) carry the same kind of secret; give them the
same treatment:

```nginx
location ~ ^/v1/(export/download|audit/csv)$ {
    access_log off;
    proxy_buffering off;
    proxy_pass http://127.0.0.1:8080;
    proxy_read_timeout 30m;
}
```

The example has this location too. With the access log off nothing logs the
query string; a custom `log_format` used elsewhere must log `$uri`, never
`$request`, `$request_uri` or `$args`. An upstream error in the nginx error
log still quotes the request line: the links are single-use and expire after
15 minutes, and the server's own log redacts them.

Turn the feature on with `PUT /v1/settings/datasets.enabled`
(`{"value": true}`). See
[datasets.md](datasets.md#server-dataset-jobs) and
[security.md](security.md#dataset-jobs-on-the-server-034).

Reflection on a server (0.34). The client runs reflection over the server
ports; there are no `/v1/reflect` routes and no server-side reflection worker
yet, so `reflection.worker` is stored only. `reflection.mode` is enforced on
the *declared* origin of a new takeaway (`human`, `agent`, `worker`): it
holds for honest clients and is advisory against a client that declares a
false origin, since the server cannot tell who wrote the text. A takeaway
search (`GET /v1/takeaways?query=`) uses the same PostgreSQL full-text
configuration as record search.

Deleting a project deletes its takeaways (with their votes and status log),
proposals and relations in the same transaction; a project id used again
later starts empty.

Differences from local mode a server user will notice:

- **Votes.** One helpful vote per user per takeaway (`409 already_voted`);
  locally the limit is one per session.
- **Takeaway writes by others.** The text: the owner or an admin. A status
  change: the owner, a maintainer of the project or an admin. Reinforcement
  by any other project writer is one step per request: one new session in
  `reinforcedBy`, `seen` up by exactly one, evidence only added (the bound of
  the local `ReinforceTakeaway` path); the owner and an admin may set these
  fields freely, as the owner can edit the file locally. A vote: anyone who
  can see the takeaway.
- **Server times and actors.** `createdAt` and `updatedAt` of a takeaway, the
  reviewer of a status change, the judge of a relation (on `/judge` and on a
  relation list write) and the voter are set from the authenticated caller
  and the server clock; client values are ignored (a client may only mark
  its own review as `auto` or its verdict as `agent`).
- **Promotion.** `brain promote` claims the proposal on the server first
  (compare-and-set, a two-minute lease), so two concurrent promotions create
  one record and the other gets a conflict. A promoter slower than the lease
  whose claim another process took is refused when it marks the proposal and
  removes the record it created. It prints the id the server gave
  the record (`note_<hex>`), usable from any process. A proposal is checked
  against this machine's connections: one from a connection not configured
  here is orphaned and local-only, and needs `--force --yes`.

## Export and import (LvEF)

`brain export --out <file>.zip` and `brain import --from <file>.zip` work in
server mode through `POST /v1/export` and `POST /v1/import` (S4 §10):

- **Export** writes what the caller may read. `--scope me` (default) holds the
  caller's own records; `--scope org` and `--scope user:<id>` need a
  superadmin, and exporting other users' private records writes the audit of
  reads first (pass `--reason` when `access.require_reason` is on). Kinds:
  project state (`--scope org` only), notes, decisions, attempts, handoffs
  and, with `--include-sessions`, session metadata.
  Relations, takeaways and proposals are not carried yet; the manifest lists
  them under `scope.omittedKinds`. `--include-ideas`, `--include-memos` and
  `--scrub` are local-only and refused. The download is written to a
  temporary file and moved into place only when the archive verifies: a
  complete zip, `manifest.json` (written last) present, every listed file
  present with its size and SHA-256, and record counts equal to the manifest.
  Any stream cut short fails that check. The completion trailer
  (`X-Brain-Export-Status`) is optional: when it arrives and is not
  `complete` the download is refused; when a proxy drops it the archive
  check alone decides.
- **Import** is a superadmin action. `--dry-run` prints the plan;
  `--create-projects` creates missing projects; `--visibility` sets the
  visibility of new records (default `private`). Existing ids are unchanged
  or conflicts, never overwritten, so the same archive imported twice creates
  nothing. Created dates come from the archive; owner and update time are the
  importer's and now. Each record is its own transaction: if the server stops
  on a storage error (`500 import_incomplete`) run the same import again.
- **Limits** (one set for both directions, so every export the server
  completes imports): 200,000 records, 256 MiB decompressed in total and
  4 MiB per record line. An export that would pass them is refused with
  `413 export_too_large` before the first byte when the server can tell up
  front (exports of other users' records are walked once first), otherwise
  the stream is cut; narrow it with `--project` or `--since`. One export may
  run 30 minutes, then the stream is cut. One upload: 64 MiB compressed,
  received within 10 minutes; it is spooled to a temporary file and then
  parsed in memory, so an import needs up to its decompressed size (at most
  256 MiB) of server memory. An export streams page by page (500 records)
  and holds one page at a time.
- **Reverse proxy** for these two routes: no response buffering
  (`proxy_buffering off`; the server also sends `X-Accel-Buffering: no`), a
  request body of up to 64 MiB passed without a smaller disk-buffer limit
  (`client_max_body_size 64m`), and a read timeout of 30 minutes
  (`proxy_read_timeout 30m`, `proxy_send_timeout 30m`). Response trailers
  need not be passed.

## Reverse proxy and TLS

Terminate TLS at a reverse proxy and forward to `127.0.0.1:8080`. Set
`BRAIN_OIDC_REDIRECT_URL` to the public HTTPS callback URL. Do not expose
Postgres through the proxy. If the server is reachable directly from another
host, set `BRAIN_BIND_ADDR=0.0.0.0` deliberately and firewall all ports except
HTTPS.

`deploy/nginx.conf.example` is a commented starting point. Whatever proxy you
use, it has to:

- **Stream server-sent events.** `GET /v1/events` and `GET /v1/logs/stream`
  must not be buffered (nginx: `proxy_buffering off`; the server also sends
  `X-Accel-Buffering: no`) and need a read timeout well above
  `BRAIN_SSE_HEARTBEAT` (15s by default). Clients reconnect with
  `Last-Event-ID` when a stream is cut.
- **Allow transcript uploads.** `POST /v1/sessions/{id}/transcript` takes a
  gzip body of up to 20 MiB; every other body is capped by
  `BRAIN_MAX_BODY_BYTES` (1 MiB by default), so a small proxy limit elsewhere
  is fine.
- **Set the forwarded headers.** Overwrite (do not append to) `X-Forwarded-For`,
  `X-Forwarded-Proto` and `X-Forwarded-Host`. The server trusts them only from
  the addresses in `BRAIN_TRUSTED_PROXIES` (rate limiting, secure cookies,
  device-flow links); under Compose that is the Docker network gateway the
  proxy connects through, not `127.0.0.1`. Set `BRAIN_PUBLIC_URL` to the public
  origin.
- Never proxy the metrics listener (`BRAIN_METRICS_ADDR`) or Postgres.

## Backup

Back up Postgres with `pg_dump` while the server is running; the custom format
is restorable and compresses well:

```sh
cd deploy
docker compose --env-file .env -f docker-compose.yml exec -T postgres \
  pg_dump -U brain -d brain -Fc -f /tmp/brain.dump
docker compose --env-file .env -f docker-compose.yml cp \
  postgres:/tmp/brain.dump ./brain-$(date +%F).dump
```

`docker compose cp` works the same on Windows and avoids binary redirection
problems in Windows PowerShell. Store backups outside the host or encrypt
them; they contain private brain data.

`deploy/backup.sh` does this on a schedule (cron or a systemd timer, run from
`deploy/`): it dumps with `pg_dump -Fc`, copies the dump to the directory you
pass, checks it by restoring into a scratch database inside the Postgres
container and comparing the table count with the live database, drops the
scratch database and removes dumps older than `KEEP_DAYS` (14). It never
touches the live database; a failed restore check exits non-zero so the
scheduler reports it. Run a full restore drill (below) into a separate stack
from time to time as well.

Markdown export/import is the portability path and is preferred for migration
between servers. Backups are never committed to the private data repository
either; `backups/` is excluded.

## Restore

Restoring over an existing database replaces data. Stop the server, take a
fresh backup first, and perform a restore only after an explicit decision:

```sh
cd deploy
docker compose --env-file .env -f docker-compose.yml stop brain-server
docker compose --env-file .env -f docker-compose.yml cp \
  ./brain-2026-11-05.dump postgres:/tmp/brain.dump
docker compose --env-file .env -f docker-compose.yml exec -T postgres \
  pg_restore -U brain -d brain --clean --if-exists /tmp/brain.dump
docker compose --env-file .env -f docker-compose.yml start brain-server
```

`--clean --if-exists` is destructive. Prefer restoring into a fresh database
and validating before switching the server to it.

A volume snapshot is an alternative when the stack is stopped:

```sh
docker compose --env-file .env -f docker-compose.yml stop
docker run --rm -v lv24-brain_brain_pgdata:/data -v "$PWD":/backup \
  alpine tar czf /backup/brain-pgdata.tgz -C /data .
docker compose --env-file .env -f docker-compose.yml start
```

## Upgrade and rollback

Server auto-update is not implemented and has no variable. For containers,
pin the image tag or digest and roll back by starting the previous one. With a published image, change the tag in
`BRAIN_SERVER_IMAGE` (back to the previous tag to roll back), then:

```sh
docker compose --env-file .env -f docker-compose.yml pull brain-server
docker compose --env-file .env -f docker-compose.yml up -d brain-server
```

With the local build:

```sh
docker compose --env-file .env -f docker-compose.yml build brain-server
docker compose --env-file .env -f docker-compose.yml up -d brain-server
```

Before an upgrade, take a backup. The server applies embedded migrations on
startup; an existing schema with pending migrations refuses to start until
`BRAIN_DATABASE_BACKUP_CONFIRMED=1` is set in the server environment. Upgrading
a 0.32 server (schema 11) to 0.34 (schema 23: migrations `0012_superadmin_role.sql`
through `0023_settings_versions_retention_runs.sql`) is such a migration: back up first
(`deploy/backup.sh`, which also checks the dump), set the confirmation variable for the upgrade start, and unset
it afterwards if you prefer to keep the gate explicit for the next migration.
An update must not run while migrations or active jobs are in progress. Roll
back by restoring the previous image digest (and the matching database backup
if a migration ran).
Data directories and Postgres volumes are never deleted by an update.

## Updating pinned images

The base images in `deploy/Dockerfile` and `deploy/docker-compose.yml` are
pinned by the digest of the multi-arch index (amd64 and arm64), written next to
the readable tag, for example `alpine:3.22@sha256:<digest>`. To refresh a
digest, read the top-level `Digest:` line of the index:

```sh
docker buildx imagetools inspect alpine:3.22
docker buildx imagetools inspect golang:1.27-alpine
docker buildx imagetools inspect postgres:17-alpine
```

Replace the digest in the matching `FROM` or `image:` line, keeping the tag.
Dependabot and Renovate are not configured, because they require paid or
extra hosted services; digests are refreshed manually. After bumping a digest,
re-run the build and compose validation before deploying:

```sh
docker build -f deploy/Dockerfile -t lv24-brain-server:digest-check .
docker compose --env-file deploy/.env -f deploy/docker-compose.yml config >/dev/null
```

## Healthchecks

- Postgres: `pg_isready -U brain -d brain`.
- Server: `GET /health` every 15 seconds.
- Compose waits for Postgres health before starting `brain-server`.
- `GET /ready` and `GET /version` are available for external monitoring.

## Current status

Postgres persistence is wired. With `BRAIN_DATABASE_URL` set, `brain-server`
opens Postgres, checks schema health, applies embedded migrations, and stores
users, projects, knowledge records, revisions, API tokens, refresh-token
families, and audit events there. Compose always sets that URL, so this stack is
durable.

The server schema is version 23 (migrations `0001_init.sql` through
`0023_settings_versions_retention_runs.sql`; 0.34 adds `0012` to `0023`:
superadmin role, record visibility, machines, work sessions, settings and
access audit, relations, takeaways, proposals, dataset jobs, the dataset
consent check repair, disabled accounts, setting versions and the retention
run record, each described in its section above).
Migration `0007_search_fulltext.sql` adds
PostgreSQL full-text search columns for `GET /v1/search`. Migration
`0008_project_access.sql` adds per-project access control (restricted projects
and their members) and API token scopes and project allow-lists; tokens minted
before it stay unscoped. Migration `0002_auth_tokens.sql` adds the
`api_tokens` and `refresh_tokens` tables, so API tokens and refresh sessions
survive a restart; refresh rotation still revokes the whole family when a used
token is presented again. Migration `0003_auth_revocations.sql` adds durable
family/session revocation tombstones that are never pruned, so an expired or
pruned token row cannot resurrect a revoked family or session. Connector runs
are persisted server-side in the `connector_runs` table (migration `0001`).
Server connector runs use the native item-level path: with PostgreSQL they
store raw items and checkpoints in `connector_items`/`connector_checkpoints`
(migration `0009`) and export each run record on demand through
`GET /v1/connectors/runs/{id}/markdown`. Raw items are stored only for an
explicitly shared run (`publish: shared` in `POST /v1/connectors/run`, or
`brain connector run --publish shared`); a local-only connection is refused
with 403 and an audit event unless the request carries the admin opt-in
`allowLocalOnly`, in which case the run stores no items. Server search returns
raw items only to admins. The in-memory development store has no raw zone and
rejects connector runs as unsupported.

The record creates `POST /v1/projects/{id}/notes`, `/decisions`, `/attempts`
and `/handoffs` accept an optional `Idempotency-Key` header (1 to 128 characters
of `A-Z a-z 0-9 . _ : -`; `400 invalid_idempotency_key` otherwise). The record id
is derived from the caller, the project, the kind and the key, so the first
request answers `201` and a repeat answers `200` with the stored record and
`Idempotent-Replay: true` without writing anything. It needs no migration and
works the same on Postgres and the in-memory store. Project access is checked
before the lookup. The server-mode client sends it on session-hook record
creates and their outbox replays, never on other requests; a reverse proxy must
pass the header through unchanged. Known limits: a repeat is not compared with
the stored body (the client always resends the same bytes); a record deleted on
the server is created again by a later request with its key; and two
simultaneous first requests can leave a gap in the revision numbers.

Current limits:

- Pending migrations on an existing schema require a backup and
  `BRAIN_DATABASE_BACKUP_CONFIRMED=1`; migrations are forward-only. Upgrading a
  0.32 server to schema 23 therefore needs a backup first, and an older image
  refuses a newer schema, so a rollback restores that backup.
- Multi-replica deployment is not supported: the SSE broker and login rate
  limiter are per-process, so events and throttling are not shared between
  instances. Durable tokens do not change that. Dataset jobs are not
  replica-safe either: download links live in one process, job files are
  local to the replica that built them, and the restart recovery of one
  replica marks another replica's running job `interrupted`.
- Server auto-update is not implemented; upgrade by replacing the image.
- The browser cookie session of the web console (0.34) is read
  only by `POST /v1/auth/refresh` and `POST /v1/auth/logout` and needs HTTPS
  unless `BRAIN_CONSOLE_INSECURE_COOKIES=1` on a loopback stand; see
  [Web console](#web-console).
- The exact-duplicate check of `POST /v1/proposals/{id}/promotion` (0.34)
  runs before the promotion's transaction and outside the proposal's
  lock, so two different proposals with identical text promoted at the same
  instant can both pass it and create two identical records. One proposal
  promoted twice still creates one record. `brain record merge` removes such a
  duplicate.

## Client login

Point the CLI at the deployed server and sign in with a local account:

```sh
brain init --mode server --server-url https://brain.example.com \
  --config ~/brain-server.yaml
printf '%s\n' '<password>' | brain login --config ~/brain-server.yaml \
  --login admin --password-stdin
brain status --config ~/brain-server.yaml
brain logout --config ~/brain-server.yaml
```

`brain login` is server-mode only and stores one JSON credential bundle under
the OS secret-store key `server-session` (`serverUrl`, `accessToken`,
`refreshToken`) in a single atomic write, bound to the configured `server_url`.
The HTTP client refreshes once on `401` and retries; the bundle is never sent to
a different server URL, and a mismatched binding is refused with both URLs
named. `brain logout` inspects `GET /v1/auth/me` before rotating anything,
revokes the JWT session and its refresh family, and clears the bundle. The
refresh family and every access JWT of that session are revoked immediately:
the server checks the session tombstone on each request. Use `BRAIN_TOKEN` for automation when you do not
want stored credentials; it takes precedence: while it is set, `brain login` is
refused and `brain logout` leaves a stored session untouched and exits
non-zero. `server-token` remains an explicit static API-token fallback with no
refresh token and no binding; `server-refresh-token` and `server-auth-url` are
no longer read, so a legacy unbound JWT pair requires `brain login` again. A
static API token cannot be revoked by logout: it clears local credentials,
warns, and exits non-zero.

Manage API tokens with `brain token list|create|revoke` (server mode); see
[runbook: API tokens](runbook.md) for scopes, project allow-lists and expiry.
