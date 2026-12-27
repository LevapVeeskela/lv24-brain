# Console e2e: the local stand

The stand is a seeded `brain-server` for building and testing the web console's pages. It runs on
`127.0.0.1` against its own Postgres container and holds synthetic data only. The e2e suite will
run against it later; today it serves page work by hand.

Requirements: Node 22 or later (built-ins only, nothing to install), Go, Docker, and the image
`postgres:16-alpine` already present locally. The stand never pulls images.

## Commands

Run them from the repository root.

```sh
node web/console/e2e/stand/stand.mjs up              # build, start Postgres and the server
node web/console/e2e/stand/stand.mjs seed            # write the data set (idempotent)
node web/console/e2e/stand/stand.mjs status          # what runs, version, counts
node web/console/e2e/stand/stand.mjs status --json   # one JSON line: up, url, version, ...
node web/console/e2e/stand/stand.mjs creds carol     # path of carol's password file
node web/console/e2e/stand/stand.mjs creds --dir     # the credentials directory
node web/console/e2e/stand/stand.mjs down            # stop, remove the container and the state
```

| Option | Command | Meaning |
|---|---|---|
| `--port <n>` | up | Server port; default `18451`. A port in use is refused. |
| `--placeholder-ok` | up | Start without a console build (the server shows its placeholder page). |
| `--login-rate-limit <n>` | up | Sign-in attempts per minute per address and per account; off by default. |
| `--dev-port <port>` | up | The browser opens the console through `vite dev` on this port, which proxies the API to the stand: `BRAIN_CONSOLE_API=http://127.0.0.1:<stand port> npx vite --port <port> --strictPort` in `web/console`. Sets the server's public address to the dev server, so sign-in works there and not on the stand's own port. |
| `--access-token-ttl <s>` | up | Access-token lifetime in seconds, 10 to 86400, through the server's `BRAIN_ACCESS_TTL`; default the server's 15 minutes. A running stand keeps its lifetime until `down` and `up`. Shown by `status --json` as `accessTokenTtl` (0 = default). |
| `--require-reason` | up | Turns `access.require_reason` on as alice; a plain `up` turns it off, so every `up` starts from a known state. Also applied when the stand is already up. |
| `--json` | status | One JSON object on one line: `name`, `up` (the stand's own binary runs and `/ready` answers), `url`, `version`, `commit`, `pid`, `container`, `containerState`, `stateDir`, `loginRateLimit`, `accessTokenTtl`, `requireReason` (read from the server; `null` when it cannot be read). No secret. |
| `--dir` | creds | Print the credentials directory (one `<login>.txt` per user) instead of one user's file. |
| `--graph-nodes <n>` | seed | Graph fixture size, 50 to 5000; default 300. `5000` is the spec §6 fixture. |
| `--keep-data` | down | Remove the container but keep the state directory. |
| `--name <suffix>` | all | A second stand (see below). |

`up` embeds the console build from `internal/adapters/webconsole/dist`. Without `index.html` there
it stops and tells you to run `npm run build` in `web/console`; it never builds the web part itself.
After a new console build, run `down` and `up` again: the binary embeds the files at build time.

The sign-in rate limit is off by default because the seed signs in every user. To show the sign-in
page's rate-limited state, start with a low limit (`up --login-rate-limit 3`) and fail a few sign-ins
in the browser. `seed` and `status` sign in five users; under a low limit they wait out the server's
`Retry-After`, so they get slower but still finish. `status` shows the limit in force.

`up` is idempotent: when the stand is already up it prints the address again. `down` is safe to
run twice. It stops the server only by its recorded PID, after checking that the process runs the
stand's own binary, and removes the container by its exact name.

Run the unit tests (no Docker, no network):

```sh
node --test web/console/e2e/stand/*.test.mjs
```

## Signing in

The stand prints the URL, the logins with their roles, and the path of the credentials directory.
It never prints a password. To sign in as a user, open that user's file and copy the password:

```sh
node web/console/e2e/stand/stand.mjs creds bob   # prints .../creds/bob.txt
```

| Login | Role | Notes |
|---|---|---|
| alice | superadmin | Bootstrap admin; owns the graph fixture and the hostile note |
| bob | admin | Read erin's private note with a reason; revoked machine `laptop-3` |
| carol | member | Most of the data: sessions, records, takeaways, proposals, tokens, dataset job, export |
| dave | viewer | Viewer member of the restricted project `cassini`; writes nothing |
| erin | member | Private records carol cannot see; maintainer of `cassini` |

Only alice exists after `up`; the other users and their password files appear on the first `seed`.

## What the seed holds

Every timestamp is relative to an anchor fixed at the first seed (kept in `state.json`), so later
runs address the same sessions and takeaways. Records use `Idempotency-Key`, so a second run finds
them instead of adding copies. A second `seed`, and every `status`, adds only sign-in rows to the
audit log and nothing to the access audit. The summary table counts each user's own items with that
user's token (`/v1/graph?scope=me`), so it never reads another user's private data. The admin reads
shown on `/access` and `/admin/access-audit` are a fixed set, written once.

Projects: `apollo`, `borealis` (open), `cassini` (restricted; members erin and dave, carol is not one)
and `graph-fixture`. Hosts are named `laptop-1`, `desktop-1`, `laptop-2`, `tablet-1`, `laptop-3`.

| Page (spec §5) | What to look at | Login |
|---|---|---|
| `/login` | Password sign-in; wrong password | any |
| `/` | Own sessions, takeaways, records | carol |
| `/sessions`, `/sessions/:id` | 3 sessions on 2 machines, 2 harnesses; open, success, failed with a failing tool | carol |
| `/knowledge`, `/knowledge/:kind/:id` | Notes, decisions, attempts, handoffs; private, project, org; one shared after create | carol |
| `/knowledge/note/<id>` "Hostile markdown sample" | `<script>`, `<img onerror>`, `[x](/..//evil.example.test)`, a 300 kB line of `[` must render as text | carol or alice |
| Relations on "Use one queue per tenant" | `supersedes` the superseded decision "Use one shared queue"; pending `relates_to` and `conflicts_with` | erin, carol |
| `/takeaways` | proposed, accepted, rejected (private), retired; helpful and not-helpful votes | carol, erin |
| `/inbox` | 2 pending proposals, 1 promoted to "Parallel test shards", 1 dismissed with a reason | carol |
| `/graph` | Own graph | carol |
| `/machines` | `laptop-1`, `desktop-1` (carol); `laptop-2`, idle `tablet-1` (erin) | carol, erin |
| `/tokens` | `ci-reader` active, `old-script` revoked | carol |
| `/access` | bob's and alice's reads of erin's private records, and bob's list read of `apollo` notes, with reasons | erin |
| `/account` | Profile, password change | any |
| `/admin/users`, `/admin/users/:id` | 5 users, every role | bob or alice |
| `/admin/machines` | 5 machines; `laptop-3` revoked by alice | bob |
| `/admin/projects`, `/admin/projects/:id` | 4 projects; `cassini` restricted with 2 members | bob |
| `/admin/sessions` | 5 sessions of carol and erin; failed, partial, abandoned | bob |
| `/admin/graph` | Org graph; 300 nodes by default, 5,000 with `--graph-nodes 5000` | alice |
| `/admin/audit` | Creates, visibility change, token revoke, machine revoke, settings changed, export, dataset | bob |
| `/admin/access-audit` | 2 read rows and 1 list row, each with a reason | bob |
| `/admin/logs` | Server log of the stand | bob |
| `/admin/capture`, `/admin/health` | Hook health per machine; `tablet-1` stale (never reported) | bob |
| `/admin/settings` | All defaults except `retention.audit_days` (365) and `datasets.enabled` (on) | alice |
| `/admin/datasets` | One `takeaways-sft` job of carol | alice |
| `/admin/exchange` | Export and import; carol's LvEF export is in the state directory | alice |

## API gaps for page implementers

The stand writes only through the public API and adds no routes, so some page states cannot come from
the seed. Build them with mocked responses in component tests instead.

| Gap | Effect on the seed | Page states the seed cannot show |
|---|---|---|
| No route reports a hook error; hook health is derived from machines and session reports | No machine has an error | `/admin/capture`, `/admin/health`: a machine in the error state. `tablet-1` shows "stale" instead |
| A machine's `lastSeen` is set by the server from token use and cannot be backdated | Every enrolled machine was seen during the seed | `/machines`, `/admin/machines`: a machine idle for days or weeks; "never reported" is the closest (`tablet-1`) |
| The schema version is not in `/ready` or `/version` | `status` reports it as not exposed | `/admin/health`: a schema version or pending-migration row |
| Record ids and timestamps are set by the server (`note_<hex>`, `createdAt` = time of the write); takeaway and session times are server-checked | All records are created "now", within seconds of each other | Age-based states: an old record, a timeline spread over months, a stale handoff, retention about to expire |

## Ports and state

| Item | Default stand | `--name two` |
|---|---|---|
| Server | `127.0.0.1:18451` (`--port`) | its own `--port` |
| Postgres | `127.0.0.1:<random>` | `127.0.0.1:<random>` |
| Container | `brain-console-stand-pg` | `brain-console-stand-pg-two` |
| State directory | `<os temp>/lv24-brain-console-stand/` | `<os temp>/lv24-brain-console-stand-two/` |

The state directory (mode 0700 where the platform supports it) holds:

- `state.json`: URL, PID, binary path, container, seed anchor; no secrets.
- `secrets.json`: generated Postgres password, JWT secret, user passwords, machine tokens.
- `creds/<login>.txt`: one password per file.
- `brain-server(.exe)`, `server.log`, `data/` (server data dir) and `exports/carol-lvef.zip`.

## Safety rules

- **Loopback only.** The server and Postgres listen on `127.0.0.1`; nothing is published elsewhere.
- **Insecure cookies only here.** The stand sets `BRAIN_CONSOLE_INSECURE_COOKIES=1` because it
  serves plain HTTP on loopback. Never copy that setting to a real deployment.
- **Synthetic data only.** Logins, hosts, projects and text are made up. Do not add real names,
  hosts, emails or product data to the seed.
- **Never a real database.** The stand refuses to start when `BRAIN_DATABASE_URL` or `DATABASE_URL`
  is set, and always uses its own container. It drops every inherited `BRAIN_*` variable from the
  server's environment.
- **No secret on the screen.** Output goes through a scrubber that removes the generated secrets and
  anything that looks like a DSN, bearer token, JWT or API token, including child-process output.
- **The state directory stays outside the repository**; the stand refuses a path inside it.

## Two stands at once

```sh
node web/console/e2e/stand/stand.mjs up --name two --port 18452
node web/console/e2e/stand/stand.mjs seed --name two
node web/console/e2e/stand/stand.mjs down --name two
```

Each name has its own state directory, container and port; commands without `--name` address the
default stand.

## End-to-end suite

Playwright tests in `e2e/tests/` run against the **production build embedded in `brain-server`**,
not against `vite dev`. They are local only: not part of `npm run check` and not run in CI.

Requirements: everything the stand needs (above), `npm ci --ignore-scripts` in `web/console`, and
**Google Chrome installed** where Playwright looks for its `chrome` channel by default.
The suite never downloads a browser and stops if the selected browser cannot start.

**Headless macOS over SSH.** In a session without an active display, system Chrome can report
`CVDisplayLink` errors and exit before the 44-second expiry wait ends. If the matching
Playwright Chromium headless shell is already installed, run
`E2E_HEADLESS_SHELL=1 npm run e2e`. Both projects and the startup check use that browser.
Leave `E2E_HEADED` unset. There is no automatic browser switch or installation.

```sh
cd web/console
npm run e2e                      # build, two stands up and seeded, playwright test, both stands down
npm run e2e -- --skip-build      # reuse the current console build
npm run e2e -- -- --grep graph   # options after a second -- go to Playwright
npm run e2e:typecheck            # type-check the tests (their own tsconfig)
```

**What it builds.** `npm run e2e` builds the console **into this checkout's
`internal/adapters/webconsole/dist`** (overwriting what is there), and the stand builds
`brain-server` **from the working tree as it is**: uncommitted Go changes are included. What you
test is your tree, not a commit.

`npm run e2e` (`e2e/tests/run.mjs`, Node only, no shell syntax):

1. refuses to start when `status --json` shows anything of a stand named `e2e` or `e2e-strict`
   (a server, a container or a state file), and refuses `--reporter`, `--trace` and `--video`
   after the second `--` (they would put typed passwords and tokens on disk);
2. runs `npm run build` (into the checkout's `dist`, see above);
3. starts two stands, each on a free port (once more on another port if that one was taken in the
   meantime), and seeds them:
   - `e2e`: `up` with no options, so `access.require_reason` is off and access tokens keep the
     server's lifetime; `seed --graph-nodes 2000`;
   - `e2e-strict`: `up --access-token-ttl 10 --require-reason`; `seed --graph-nodes 50`;
   then checks both with `status --json` (up, and the options in effect) and reads their
   credentials directories with `creds --dir`;
4. `playwright test` with `E2E_BASE_URL`/`E2E_CREDS_DIR` (main stand) and
   `E2E_STRICT_URL`/`E2E_STRICT_CREDS_DIR` (strict stand);
5. always `stand.mjs down` for every stand it started, also after a failure. The first Ctrl+C stops
   the running child by its PID and skips to this step; further Ctrl+C are ignored while the stands
   go down. If `down` fails, the runner prints the command to take it down by hand.

**Two stands.** The Playwright project `chrome` runs every spec outside `e2e/tests/strict/` on the
main stand; the project `strict` runs `e2e/tests/strict/` on the second one. A 10-second token
lifetime on the main stand would make every other test's console errors depend on when a token
expires, and switching `--require-reason` on the main stand inside a spec would leave it in reason
mode for the other specs if the run crashed in between. The second stand has neither problem: it is
started with both options and taken down at the end, and the main stand's plain `up` always turns
the setting off (the runner also checks `requireReason: false`).

**When someone else builds from the same tree** (another agent, an editor's build on save), run
the suite from an exported copy instead, so neither the checkout's `dist` nor its server build is
touched and nobody's uncommitted changes end up in the run: `git archive HEAD` into a temporary
directory, `npm ci --ignore-scripts` in its `web/console`, then `npm run e2e` there. The script
finds every path from its own location, so it works the same in the copy.

| Spec | Scenario |
|---|---|
| `auth.spec.ts` | Menu per role (viewer, member, admin, super-admin), a forbidden admin URL, sign-out, wrong password |
| `visibility.spec.ts` | S4 acceptance 2: a private note hidden from another member (list, search, URL, API 404) until shared, then found by the same search; an admin's audited read shown on the owner's access page; `cassini` hidden from a non-member (UI, search, API 404) while its member finds it |
| `graph.spec.ts` | 2,000-node fixture: load, the WebGL layer drew (labels hidden for the check), frame time while zooming, search; the list at 375 px |
| `settings.spec.ts` | Serial (both tests use one key). An admin is refused (menu, page, forced API write); a super-admin changes `capture.level`, the audit row shows both values, then resets it |
| `accounts.spec.ts` | Disable signs an open member page out on its next call; sign-in then answers like a wrong password; enable restores it |
| `inbox.spec.ts` | Promote a proposal, open the record; a replay from a second tab says "already promoted" |
| `downloads.spec.ts` | Audit CSV (BOM, CRLF, header columns, rows), exchange zip (central directory with `manifest.json`), graph PNG (IHDR size, size floor) and JSON (node and edge counts of the canvas): a real download each |
| `preferences.spec.ts` | ru and zh load only their chunk, `lang` follows, the theme is set before first paint, reload keeps both, storage holds only those two keys |
| `adaptive.spec.ts` | 375 px: six pages without horizontal scroll, tables as cards, full-screen dialogs |
| `strict/expiry.spec.ts` | Strict stand. A real expiry: the page's clock is paused (Playwright's clock) so the proactive refresh does not run, real time passes beyond the lifetime and the server's 30-second leeway, then the next call gets the server's 401, one silent refresh and a successful retry; a second page without the refresh cookie ends on the sign-in page |
| `strict/reason.spec.ts` | Strict stand. For a private record, a private session and an account's counts of a user created for the test: the admin is asked for a reason, a reason under 10 characters cannot be sent, cancel sends nothing and records nothing, a reason lets the read through, and the owner's access audit holds exactly the rows of that read with the reason |

Every test runs under a shared guard (`support/fixtures.ts`): it fails on any
`securitypolicyviolation` event and on any console or page error, except the 401 of the first
session probe of each loaded document and the errors a test declares. A declaration names the exact
route, the text and a maximum count (`{ url, text, max }`); one more match fails the test, and so
does a declaration that never matched.

Rules the tests follow: `data-testid` and roles, never interface text (the suite runs in en; only
`preferences.spec.ts` switches language); no fixed sleeps, except the one wait for real time to pass
in `strict/expiry.spec.ts` (the server's clock cannot be moved); tests that write create their own data
with a unique suffix (the stand is seeded once per run, not per test). Data the console cannot
create (a note, a proposal, a disposable user) is written through the API with that user's own
session (`support/api.ts`).

Secrets: passwords are read at run time from the stand's `creds/<login>.txt` and are never written
to the repository, test titles or reports. **Traces and videos are off** for the whole suite: a
trace records typed values, request headers (bearer token) and cookies (refresh token). Failure
screenshots stay on; the password field is a masked input. A failed locator assertion also writes
`error-context.md` with the page's accessibility snapshot, which would list the typed password;
`support/redact-reporter.ts` removes every text-box value from it when the test ends. Output goes to
`<os temp>/lv24-brain-console-e2e-output/`, outside the repository.

`E2E_WORKERS` (default 2) sets the parallel workers; `E2E_HEADED=1` shows the browser.
