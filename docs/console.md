# Web console

Available since engine 0.34.0. This guide covers the browser interface of `brain-server`: what it is, how
to sign in, what each page does, and what the console keeps in the browser. It is written for two
readers: a **member** who uses the console for their own data, and an **administrator or
super-administrator** who runs the server. Deployment settings are in
[deploy.md](deploy.md#web-console); the security model is in
[security.md](security.md#web-console-sign-in-034).

## What it is and where it is served

- The console is a single-page application built from `web/console` and embedded into the
  `brain-server` binary. There is no second service and no second port: the console is served
  at `/` on the same origin as the HTTP API.
- The API keeps precedence. Everything under `/v1/`, the probes (`/health`, `/ready`,
  `/version`), `/openapi.json` and a few probe-like names never answer the console page; the
  full list is in [deploy.md](deploy.md#web-console). Any other extension-less `GET` path
  answers the console's `index.html`, and the console's router shows the page or "Page not found".
- At start the server logs `web console enabled` with `built=true` or `built=false`:
  - `built=true`: the binary embeds a console build.
  - `built=false`: the binary was built without one (a plain `go build`). `/` then answers a
    placeholder page that says how to build the console. The release image, the
    `brain-server` binaries of the GitHub release and `docker build -f deploy/Dockerfile` build
    and embed it; `--build-arg CONSOLE=off` builds an
    API-only image with the placeholder.
- `BRAIN_CONSOLE=off` removes the console: `/` answers `404`.
- The console has no access logic of its own. The menu and the page gate follow the
  capabilities the server returns for the signed-in user, and the server refuses anything the
  role may not do. A page you cannot open shows "Not available for your role" in place of the
  page; no data of that page is requested.

## Signing in

- **Password.** Enter your login and password on the sign-in page and press **Sign in**. A
  wrong login and a wrong password give the same message, "The login or password is not
  correct.", and the password field is cleared. After too many attempts the page counts down
  until the next try is allowed.
- **Single sign-on (OIDC).** When the server has an OIDC provider configured
  ([deploy.md](deploy.md#environment), `BRAIN_OIDC_*`), the page shows **Sign in with
  &lt;provider&gt;** next to the password form.
- **Where you land.** After a sign-in you return to the page you came from when your session
  ended or when you opened a link while signed out. After a deliberate sign-out the next sign-in
  starts on the home page, so on a shared computer the next person does not land on your page.
- **The session.** The refresh token is kept by the browser in a cookie the page cannot read;
  the access token is kept in memory only. A reload gets a new access token through the cookie.
  The token is renewed shortly before it expires while the tab is visible. Signing out in one
  tab signs out the other tabs of the same browser.

### What the deployment must provide

The cookie is `__Host-brain_rt`: `HttpOnly`, `Secure`, `SameSite=Strict`, `Path=/`, no
`Domain` (on a plain-HTTP loopback test stand it is named `brain_rt` and is not `Secure`). That name and those attributes are what the code requires, and they follow from it:

- **HTTPS.** Browsers keep `Secure` cookies only over HTTPS (and on `localhost`). Serve the
  console through a TLS proxy. A plain-HTTP loopback test stand needs
  `BRAIN_CONSOLE_INSECURE_COOKIES=1` with a loopback `BRAIN_PUBLIC_URL`
  ([deploy.md](deploy.md#web-console)).
- **One origin.** Sign-in, refresh and sign-out require an `Origin` equal to the server's own
  origin (`BRAIN_PUBLIC_URL` when set). Behind a proxy set `BRAIN_PUBLIC_URL` to the address
  users type, and pass `Origin`, `Cookie`, `Set-Cookie` and `X-Brain-Console` unchanged. The
  console makes no cross-origin calls and the server enables no CORS.
- **No path prefix.** The console is built for `/` and the cookie is scoped to `Path=/`. Serving
  it under a sub-path such as `/brain/` is not supported: give it its own host name.

## The menu by role

The roles are viewer, member, administrator and super-administrator
([security.md](security.md#roles-and-capabilities-034)). The menu has three sections: "My
brain", "Administration" and "Super-administration".

| Page | Who sees it | What it is for |
|---|---|---|
| My brain | everyone | Your counters, last sessions, last handoffs and capture on your machines |
| Sessions | everyone | Your work sessions and their event timelines |
| Knowledge | everyone | Records you can read: list, search, record page, visibility |
| Takeaways | everyone | Review lessons drawn from sessions; viewers read and vote only |
| Proposals | everyone | Promote or dismiss items waiting to become records |
| My graph | everyone | The knowledge graph of what you can read |
| My machines | everyone | Rename or revoke the machines enrolled under your account |
| API tokens | everyone | Create and revoke your API tokens |
| Who looked at my data | everyone | Administrators' reads of your private records and sessions |
| Account | everyone | Profile, language, password, sign out everywhere |
| Users | administrator, super-administrator | Accounts: create, role, disable, end sign-ins |
| Machines | administrator, super-administrator | Every user's machines; revoke |
| Projects and access | administrator, super-administrator | Restricted projects and their members |
| All sessions | administrator, super-administrator | Other users' sessions, through the audited-read gate |
| Organisation graph | administrator, super-administrator | The graph of the organisation, a project or a user |
| Audit log | administrator, super-administrator | Changes and security events; CSV export |
| Read audit | administrator, super-administrator | Every recorded administrator read of another user's private data |
| Server logs | administrator, super-administrator | Recent, redacted server log lines; live tail |
| Capture health | administrator, super-administrator | Session-hook reporting per machine |
| Server | administrator, super-administrator | Build, database, schema and readiness |
| Settings | super-administrator | Typed server settings |
| Datasets | super-administrator | Training-dataset jobs |
| Export and import | super-administrator | LvEF export and import |

A viewer has no private space: the member pages are visible, but a viewer writes nothing, so
actions that write (promote, share, accept a takeaway, create a token with write scope) are
refused by the server or not offered.

## Member pages

### My brain

Three counters (your sessions in the last 7 days, your records by kind, your proposed
takeaways) and three blocks: last sessions, your last handoff per project, and capture on your
machines (reporting or stale, last seen, engine version, harnesses). Each block loads and fails
on its own, so one failing block does not blank the page. It shows only your own data.

The handoff block shows the first 12 projects you can read. The count includes the total
only when the server supplies it. Expand **Other projects** with Enter or Space and follow
a link to open that project's handoffs in Knowledge. Use Back to return to the overview.

### Knowledge and records

- The list filters by search text, project and kind; filters are kept in the address, so a
  link reproduces the view. Users who may read others' private records also get "Whose
  records" (Mine, or Everyone I can read).
- A text search covers all records you can read in the selected projects and kinds. It has
  no author filter. Clear the search to restore your previous browsing scope.
- **Visibility.** A record is Private (the owner, and administrators; their reads are recorded
  while the server setting `access.audit_admin_reads` is on, as it is by default), Project
  (members of its project) or Organisation (every signed-in user). **Change visibility** opens a
  confirmation that says whether more or fewer people will be able to read it. The owner may
  change it, and administrators may change it on records they do not own; Organisation needs an
  administrator (`projects.manage`); a record without an owner cannot be made private.
- **Unreviewed notice.** Records written by an agent, a connector or an import stay out of
  lists, search and agent context until someone reviews them (`brain record review`); the record
  page says so. A record of unknown origin needs a manual edit; a review does not clear it.
- The record page also shows provenance (owner, writer, trust, reviewed, session, source, dates)
  and relations in both directions.

### Sessions

- Your work sessions, filtered by project, harness, machine, state, dates and outcome.
- The session page shows its facts (machine, harness and model, start, end, branch, commits,
  outcome, summary), counters (prompts, tool calls, errors, files, compactions, subagents,
  records written) and an **event timeline**, 200 events per page, with **Check for new
  events**. It is not a full transcript. Captured text, such as a prompt, is shown as the engine
  stored it: recognised secrets redacted, long text cut.
- **Share with the project** and **Make private** change who can see the session. A session
  without a project can only be private.
- The records and takeaways a session produced are listed on its page.

### Takeaways

Tabs Proposed, Accepted, Rejected and Retired, with search and a project filter. **Accept**,
**Reject**, **Retire** and **Edit text** each ask for confirmation and an optional reason.
Rejecting and retiring cannot be undone, and an accepted takeaway does not go back to proposed.
**Helpful** and **Not helpful** record one vote per takeaway, which cannot be changed. See
[reflection.md](reflection.md) for how takeaways are made.

### Proposals

- One project at a time; the state filter shows waiting, promoted, dismissed or all items.
- **Promote** writes a record owned by you. You choose who can read it (the server default,
  Project out of the box) and, for a decision, its status. A proposal whose source changed asks
  for **Promote anyway**; a near-duplicate asks for **Create anyway**. A promoted memory import is
  written unreviewed, and the page says so.
- **Dismiss** is final and takes an optional reason; a later digest does not bring the item back.
- Promoting a proposal that was already promoted (another tab, a repeated click) writes nothing
  new: the page says "was promoted earlier; nothing new was written" and links the existing
  record.

### My graph

- The knowledge graph of what you can read, drawn with WebGL 2. Filters: kinds, project, dates,
  neighbours of the selected node, search, and colour by community.
- **List view** shows the same graph as text. Phones (under 768 px wide) get the list by
  default, with **Show graph anyway**; a browser without WebGL, or a lost WebGL context, gets
  the list with a retry.
- **Export PNG** saves the canvas; **Export JSON** saves the server's answer as received.
- The graph is cut at 5,000 nodes; above that the page says how many of how many are shown and
  points to the filters.

### My machines

The machines enrolled under your account: name, state, last seen (updated at most once a
minute), engine version and platform. **Rename** changes the name. **Revoke** stops the machine
and all its tokens at once; the sessions and records it already sent stay.

### API tokens

**Create token** takes a name, an expiry (7, 30, 90 or 365 days, or never), scopes (read,
write, administration; none means everything your role allows) and up to 100 projects. The
token is shown once: copy it before you press **I have saved it**; the console does not keep
it. **Revoke** cannot be undone. A machine token is revoked by revoking its machine.

### Who looked at my data

Every recorded administrator read of your private data: records, sessions, and the counts, graph
and capture health of your account. Each row says when, who, how (opened, seen in a list,
received live, changed), what, the reason they gave, and the request. Reads close in time are
grouped. List reads carry no reason; the server does not ask for one there. Reads are recorded
while the server setting `access.audit_admin_reads` is on, as it is by default. The console does
not show members whether it is on: only a super-administrator sees it, on the Settings page
(administrators can read it through the API).

### Account

Your login, display name and role (read only), the language, and **Change password** for a
local account (10 to 1024 bytes; it signs out your other sessions). An account that signs in
through single sign-on sees a notice instead of the password form. **Sign out everywhere** ends
every sign-in session, this browser included; API tokens keep working. The theme switch is in
the top bar.

## Administration pages

### Users

- Search by login or name; filter by role and state (enabled, disabled).
- **Create a user**: login, display name, role and source (local or OIDC). A local account needs
  a password; the dialog can generate one and asks you to hand it over yourself. An
  administrator can grant member and viewer; a super-administrator grants every role.
- **Change role**, **End sign-ins** and **Disable** / **Enable**, each behind a confirmation.
  Accounts with the administrator or super-administrator role are changed by a
  super-administrator only. Nobody disables or enables their own account, and the last enabled
  administrator or super-administrator cannot be disabled; the page explains each refusal.
- **What disabling does** ([security.md](security.md#disabled-accounts-034)): every
  sign-in session of the account ends at once, and every credential of the account (password,
  single sign-on, refresh, access, API and machine tokens, event-stream tickets) is refused. The
  user sees the answer to a wrong password on the sign-in page; a single sign-on attempt ends on
  the server error `oidc_rejected`, the same answer as when the provider refuses the login, so
  the account is not revealed as disabled. An open console of that user is signed out at its next call; open
  event or log streams end within one heartbeat (15 s by default). Dataset download links of
  the user stop working. The account keeps its records, sessions, machines, tokens,
  memberships and audit trail; nothing is deleted. **Enable** restores sign-in and the tokens
  that were not revoked; the ended sessions stay ended.
- The console has no delete-user action and cannot mint a token for another user.
- The user page shows the account's facts and machines and, with the right to read others'
  private data, links to their sessions and graph and a **Show counts** button; these reads
  pass the audited-read gate below.

### Machines

Every user's machines, filtered by user, with owner and state. **Revoke** is final: a machine
revoked by someone other than its owner cannot be enrolled again.

### Projects and access

- An open project is readable according to each record's visibility; a restricted project is
  readable only by its members. **Restrict to members** and **Open to everyone** each explain
  the consequence before they apply. A project with members cannot be opened again until the
  members are removed.
- Members have a project role (viewer, member, maintainer); administrators always have full
  access, so they cannot be added. Adding the first member to an open project restricts it, and
  the page warns before it does.

### All sessions and the audited-read gate

- Other users' private data is opened only on purpose. On **All sessions**, the list of another
  user or of everyone stays empty until you press **Show sessions** under a warning; the
  confirmation lasts for that target in this tab only.
- Opening another user's private session or record shows a warning first. When the server
  setting `access.require_reason` is on, the server refuses the read until you give a reason:
  **Give a reason** opens "Reason for access". The console asks for 10 to 200 characters; the
  server needs a non-empty reason and keeps at most 200.
  The reason travels in a header, not in the address.
- Whether reads are recorded follows the server setting `access.audit_admin_reads`. A recorded
  read is visible to the owner on their **Who looked at my data** page with your name and
  reason, and to administrators on **Read audit**. Your own data and project or organisation
  data are never audited.
- The organisation graph, a user's graph and capture health use the same gate.

### Audit log

The server's audit log of changes and security events, filtered by actor, action, entity and
dates. Each action is shown with a translated label and its raw id (for example
`settings.changed`); the **Action** filter takes the raw id.

**Export CSV** asks the server for a single-use link for the current filters and hands it to the
browser's download manager. The link works once and for 15 minutes; **Export CSV** again makes a
new one and voids your previous unused one. The server builds the file: at most 5,000 events, newest first, and when more match the
last row is `# truncated`, so narrow the filters to get the rest. The file is UTF-8 with a
byte-order mark and CRLF line ends, and cells that a spreadsheet would read as formulas are
protected. Each download is itself recorded in the audit log (`audit.csv_exported`); when that
record cannot be written the server answers `503` and serves no file: the browser's download
then fails or holds only that short error answer instead of the CSV. Try again later. See [security.md](security.md#download-links-audit-csv-plan-binding-and-setting-versions-034).

### Read audit

Every recorded administrator read of another user's private data: when, reader, owner, action, what and
reason. Opening this page is not itself audited, and its rows are not links, so reading the audit
causes no new audited reads.

### Server logs

The newest log lines of this server process, already redacted by the server, filtered by lowest
level and text, newest at the bottom. **Show older lines** loads the page before the oldest one
shown. **Follow live** tails the log as it is written; **Pause** holds the view while new lines
are counted, and **Resume** shows them. **Copy as text** copies what is shown.

- **What the view holds.** At most 2,000 lines are on the page; older ones drop off the top and
  a notice counts them. While paused, at most 1,000 new lines are held; lines beyond that are not
  kept, and a marker in the list says how many are missing. When the page is full, **Show older
  lines** is disabled: narrow the filter to read further back.
- **Resume without duplicates.** After a network drop, or when a hidden tab becomes visible
  again, the live stream resumes after the last line it received. Lines it could not get are
  never hidden: a marker counts lines the ring dropped, and a notice counts lines the server
  skipped because the page fell behind.
- **Lines the server no longer keeps.** The server keeps recent lines in a ring in memory (lost
  on restart). When the ring dropped lines before the view received them, a marker in the list
  says how many.
- **Server restart.** When the server process changes, the view starts over with the new
  process's log and shows a notice; lines of two processes are never mixed.

See [deploy.md](deploy.md#server-logs-and-hook-health).

### Capture health

Session-hook reporting per machine: user, reporting or stale (threshold 1, 6, 24, 72 or 168 hours),
last event, last seen, engine version and harnesses with session counts. Nothing is read until
you press **Show capture health**. Clients do not report hook errors or the outbox size, so the
page cannot show them.

### Server

Version, commit, build date, Go version, whether the database answers, the schema version
against the one this build supports, and readiness with its reason. It is read once and again on
**Refresh**; it does not poll. A schema that does not match the build is shown as a warning.

- **Retention.** Whether this process runs the retention job (and how often, or that
  `BRAIN_RETENTION_DISABLED` turned it off), the next run, and the last run: none recorded yet,
  completed with the rows it deleted per table, or failed with its message (redacted by the server)
  and the rows deleted before the error. A run skipped because another replica held the retention
  lock records nothing. In memory mode, or when the database did not answer, the card says that
  retention is not reported.
- **Record counts.** Rows per table, counted up to 100,000 per table; "+" means the table holds
  more. Counts are cached for about 20 seconds and show their age. When the latest pass could not
  count a table, its earlier count is shown with an "Earlier count" badge; a table this process has
  not counted yet shows "not counted by this process yet".

## Super-administration pages

### Settings

The typed server settings, grouped by area (visibility, capture, reflection, retention,
datasets, access). Each setting has **Save** and **Use the default**; a confirmation shows the
old and new value, and settings that weaken a protection carry a warning. Every change is
written to the audit log.

Each write carries the version of the setting the page saw when you proposed the change. If
someone else changed the setting in the meantime, nothing is saved: the dialog names who changed
it and shows the value on the server next to yours, with **Reload: keep the server's value** and
**Overwrite with my value**.

The page is for super-administrators only; an administrator gets "Not available for your role".
The keys are listed in [deploy.md](deploy.md#server-settings).

### Datasets

Training-dataset jobs on the server: your own consent, a new job (scope, recipe, format,
validation share, dry run), the job list (yours or everyone's; everyone's is audited), and per
job **Download**, cancel and delete. The recipes offered are the server's list
(`GET /v1/datasets/recipes`), and a scope the server does not allow you is disabled; when
neither is allowed, the page says which capability is missing. **Download** uses a single-use
link of the server (15 minutes, one download) that only the account that started the job can
use. See [datasets.md](datasets.md).

### Export and import

**Export** writes an LvEF archive of your data, the organisation's or one user's, optionally one
project, a start date and sessions. The page asks the server for a single-use link (15 minutes,
one download) and hands it to the browser's download manager; the link is never shown or kept.
When the export holds other users' private records and the server requires a reason, the reason
is asked before the link is made. For an export that reaches beyond your own data, the archive
limits are also checked before the link is made: one over them is refused with a hint to narrow
it (one user, one project or a later start day). An export of only your own data is checked when
it is downloaded: if it is too large, the browser's download fails or holds only the short error
answer instead of the archive, and the page shows no hint. **Export again** makes a new link and
voids your previous unused one.

**Import** is two steps. **Check the archive** is a dry run: the server reads the archive and
answers what it would write, and nothing is written. **Import** then writes it after a
confirmation, with a result report. The import is bound to that check: if the server's data
changed since, nothing is written, the page checks the archive again and asks you to confirm
the new plan. Choosing another file or changing an option drops the check, so it must be run
again. The rare case where data changes during the import itself is reported with a warning,
and the summary shows what was applied. See [exchange.md](exchange.md).

## What the browser keeps

- **Web storage** holds two keys only: the language and the theme. No token, principal or API
  data is ever written to `localStorage` or `sessionStorage`.
- **Tokens.** The refresh token is an `HttpOnly` cookie the page cannot read; the access token
  lives in memory and is gone on reload. API tokens are shown once at creation and not kept.
- **Content Security Policy.** Every console response carries
  `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'`:
  no inline scripts or styles, no remote fonts, images or scripts, no framing. The console calls
  only its own origin.

- **Downloads.** Dataset results, export archives and the audit CSV are downloaded through
  single-use links of the server (15 minutes, one download, kept in the server's memory, so a
  restart voids unused ones); the page never shows or stores them. The graph's PNG and JSON are
  built in the page and saved from memory through a temporary link that is released after the
  download. Nothing is opened in a new window.
- **Filters** that survive a reload live in the address, not in storage.

## Languages, themes, accessibility and phones

- Languages: English, Русский and 中文, switched in the top bar or on the account page. Russian
  and Chinese are downloaded only when chosen. Themes: System, Dark and Light. A small same-origin script sets the saved theme
  before the page is drawn, so a reload does not flash; without JavaScript the system theme is
  used.
- Accessibility: pages use landmarks, labelled controls, and dialogs that return focus when they
  close. The test suite runs axe-core (WCAG 2.x A and AA rules) over every page and every opened
  dialog; colour contrast is checked from the theme tokens instead, because it needs rendered
  colours.
- Phones: below 768 px tables become cards, dialogs open full-screen and the graph opens as a
  list. The browser suite checks key pages for horizontal scrolling at 375 px.

## Troubleshooting

| What you see | What it means and what to do |
|---|---|
| A blank page or "Could not load the page" after a server update | The open tab asks for files of the previous build. Reload the page. |
| "The server cannot be reached" | The browser got no answer: the server is down or the proxy cannot reach it. Check `/health` and the proxy. |
| "The server failed to answer" | The server answered with an error (`5xx`). Read the server log. |
| "This address does not match the server setting" on the sign-in page | `BRAIN_PUBLIC_URL` differs from the address in the address bar; sign-in is refused with `403 console_check_failed`. Set it to the exact origin users type. |
| You sign in and are back on the sign-in page after a reload | The refresh cookie does not come back: the site is served over plain HTTP, under a path prefix, or through a proxy that drops `Cookie` or `Set-Cookie` or changes the origin. See [What the deployment must provide](#what-the-deployment-must-provide). |
| Two tabs signed out at the same moment | Two refreshes with one cookie look like a replay to the server, which ends the session. The console serialises refresh across tabs; a browser without the Web Locks API can still hit this. Sign in again. |
| "Your session ended. Sign in again." after an administrator disabled the account | Every call of a disabled account answers `401`; password sign-in answers like a wrong password, single sign-on ends on `oidc_rejected`. Ask an administrator to enable it. |
| "Not available for your role" | Your role lacks the capability for that page. Ask an administrator. |

## Limits and known gaps

- Single sign-on is not covered by the end-to-end suite; it is tested at the API level only.
- The frame rate of the graph at its 5,000-node limit is not verified.
- Capture health cannot show the last hook error or the outbox size: clients do not send them.
- The settings page is for super-administrators only; administrators can read settings through
  the API but have no read-only page.
- The console has no delete-user action, cannot mint a token for another user, and shows no
  full session transcript.
- The server-side gaps are listed in [status.md](status.md#known-gaps).

## For developers

- Layout: `web/console` is a Vite and React application in feature-sliced layers
  (`app → pages → widgets → features → entities → shared`). Routes and the menu come from one
  table, `src/shared/config/routes.ts`. Strings live in `src/shared/i18n` in three languages.
  The layout rules, the session client and the build output contract are in
  [web/console/README.md](../web/console/README.md).
- `npm run check` in `web/console` runs the API type check, the TypeScript check, the unit and
  DOM tests, the build and the scan of the built output. No CI job runs it: the image build
  (`deploy/Dockerfile`) runs only `npm run build`, which is the type check and the Vite build.
- A local stand (`brain-server` plus Postgres with seeded users) and the end-to-end suite
  (`npm run e2e`, Playwright on the embedded production build) are described in
  [web/console/e2e/README.md](../web/console/e2e/README.md). The suite is local only; it runs two
  stands, a plain one and one with a 10-second token lifetime and required reasons.
