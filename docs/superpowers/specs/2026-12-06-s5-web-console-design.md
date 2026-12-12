# S5 — Web console for the server: user pages, admin pages, logs, graph — design

- Date: 2026-12-06
- Status: **approved by the owner 2026-12-06** (program decisions Q1–Q10, recommended answers); the open questions at the end of this file proceed on their recommended defaults until the owner says otherwise
- Scope: server 0.34
- Program: `2026-12-06-program-overview-and-audit.md`
- Needs the API of S4. Reuses the graph JSON of S3 §7.

## 1. Intent

The server has no interface. An operator works through `curl`, and a user cannot look at what the
server holds about them. The owner wants an interface that comes up with the Docker deployment:
admins and super-admins configure the server and read logs and graphs, for everyone and per user;
ordinary users browse their own knowledge and see their own graph on a page of its own.

## 2. Goals, non-goals, anti-goals

Goals

- G1. One `docker compose up` brings the API and the console; no second service to operate.
- G2. Sign-in with a local account or OIDC; the page set depends on the role.
- G3. User pages: dashboard, sessions, knowledge, takeaways, graph, machines, tokens, "who looked
  at my data".
- G4. Admin pages: users, machines, projects and access, audit, logs, capture health, graph for
  everyone and per user. Super-admin pages: settings, datasets (S6).
- G5. The graph page stays usable at 5,000 nodes.
- G6. English, Russian and Chinese; desktop, tablet and phone layouts; stable `data-testid`s.

Non-goals

- Replacing the desktop app, or serving the local API to a browser.
- Editing records in the console in this release, apart from review actions (accept, reject,
  share, retire).
- A public sign-up page.

Anti-goals

- Any page that shows data the API would refuse to the same user: the console has no access
  logic of its own.
- Record text rendered as HTML without sanitising.
- Tokens in `localStorage`.

## 3. Current state (evidence)

| Topic | Today |
|---|---|
| Server | No embedded frontend: `go:embed` is used only for `openapi.json` and the code-index WASM (`internal/adapters/httpapi/openapi.go:8`) |
| Desktop | React 19, MobX 7, react-router 7 (hash router), openapi-fetch, Vite 8, TypeScript 5.9, Vitest 5; feature-sliced layout; plain CSS tokens in `src/app/styles/global.css`, dark only; i18n en/ru/zh in `src/shared/i18n` (`lv24-brain-desktop/package.json:20-37`) |
| Desktop transport | All calls go through Tauri `invoke`; 9 files import `@tauri-apps/*`; the token never reaches the web view (`src/shared/api/transport.ts:27-51`) |
| Desktop pages | Dashboard, ideas, memory, inbox, quarantine, search, connections, activity, projects, sync, settings. No graph view, no login, no admin or audit views |
| Shared UI | `src/shared/ui/`: Badge, Button, Card, EmptyState, Field, Input, InlineError, Loading, Select, Table, Tabs, Tooltip, markdown renderer |

Verdict: the desktop's stack, layout rules, tokens, i18n module and UI primitives carry over. Its
API client and stores do not: they speak `localapi-v1`, which is a different contract from the
server API and has no accounts.

## 4. Architecture

- Code lives in `web/console/` (decision Q4 of the program file), a Vite project with the
  desktop's stack and feature-sliced layers: `app`, `pages`, `widgets`, `features`, `entities`,
  `shared`.
- Build output goes to `internal/adapters/webconsole/dist/`, embedded with `go:embed` and served
  by `brain-server` at `/` with an `index.html` fallback for client routes. `/v1/*`, `/health`,
  `/ready`, `/version`, `/openapi.json` keep precedence. A committed placeholder `index.html`
  ("console not built") keeps `go build ./...` working without Node.
- `deploy/Dockerfile` gains a Node build stage before the Go stage. The release workflow builds
  the console before GoReleaser; this adds a Node step to an existing job and must be checked
  against the zero-cost CI rule before it is merged.
- `BRAIN_CONSOLE=off` disables the static handler for API-only deployments.
- The primitives and tokens are copied from the desktop for now (second use). When a third
  consumer appears they move to a shared package.
- Typed client: `openapi-fetch` over types generated from the server's `openapi.json`; the
  generation script fails the build when the committed types are stale.

### 4.1 Sign-in from a browser

The API authenticates with a bearer access token; that stays. For the console:

- `POST /v1/auth/login` and the OIDC callback accept `client=web`. In that mode the rotating
  refresh token is set as a cookie `__Host-brain_rt` (`HttpOnly`, `Secure`, `SameSite=Strict`,
  `Path=/`) and is not returned in the body. The access token is returned in JSON and held in
  memory only.
- `POST /v1/auth/refresh` and `POST /v1/auth/logout` read the cookie when no body token is
  given. Both require the header `X-Brain-Console: 1` and an `Origin` equal to the server's own
  origin; cookies authenticate nothing else, so no other route needs CSRF handling.
- The server sends `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src
  'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'`,
  `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer` on console responses.
  No CORS is enabled: the console is same-origin by construction.
- `Secure` cookies need HTTPS. `BRAIN_CONSOLE_INSECURE_COOKIES=1` drops the `Secure` flag and the
  `__Host-` prefix for a loopback test stand and logs a warning at start.
- SSE uses the existing single-use ticket (`POST /v1/events/ticket`).

## 5. Pages

Routes use the history API. Every page has a `data-testid` root named `<area>-<page>-page-root`.

### 5.1 Everyone

| Route | Page | Content |
|---|---|---|
| `/login` | Sign-in | Local form; OIDC button when configured |
| `/` | My brain | Counters (sessions this week, records, proposed takeaways), last sessions, last handoff per project, capture health of own machines |
| `/sessions`, `/sessions/:id` | Sessions | Filterable list; detail with header (machine, harness, time, git range, outcome), counters, event timeline, records written, takeaways produced |
| `/knowledge`, `/knowledge/:kind/:id` | Knowledge | Browse by project and kind, search with support tiers, record detail with provenance, relations and visibility; action: share (own records) |
| `/takeaways` | Takeaways | Tabs proposed / accepted / rejected / retired; accept, reject, retire, feedback |
| `/inbox` | Proposals | Promote or reject own proposals |
| `/graph` | My graph | §6, scope `me` |
| `/machines` | My machines | Name, last seen, engine version; rename, revoke |
| `/tokens` | API tokens | Create (shown once), list, revoke |
| `/access` | Who looked at my data | Rows of `/v1/access-audit/mine` |
| `/account` | Account | Password change, language, sessions sign-out |

### 5.2 Admin

| Route | Page | Content |
|---|---|---|
| `/admin/users`, `/admin/users/:id` | Users | List, create, disable, role (member/viewer; admin roles only for a super-admin), revoke sessions; user detail: machines, sessions, knowledge counts, link to their graph |
| `/admin/machines` | Machines | All machines, filter by user, revoke |
| `/admin/projects`, `/admin/projects/:id` | Projects and access | Restriction, members and project roles |
| `/admin/sessions` | All sessions | Same list as `/sessions` with a user filter; opening another user's session shows the reason prompt when the server requires one |
| `/admin/graph` | Organisation graph | §6, scopes `org`, `project:<id>`, `user:<id>` |
| `/admin/audit` | Audit log | Filters: actor, action, entity, time; export CSV |
| `/admin/access-audit` | Read audit | All admin reads of private data |
| `/admin/logs` | Server logs | Level and text filter, live tail over SSE, pause, copy |
| `/admin/capture` | Capture health | Per machine: last hook event, last error, engine version, outbox reported by the client |
| `/admin/health` | Server | `/ready`, version, schema, retention job state, counts |

### 5.3 Super-admin

| Route | Page | Content |
|---|---|---|
| `/admin/settings` | Settings | The typed keys of S4 §7 grouped as Visibility, Capture, Reflection, Retention, Datasets, Access; each change shows the old and new value and is audited |
| `/admin/datasets` | Datasets | S6 §8 |
| `/admin/exchange` | Export and import | LvEF bundle of the organisation |

Menu items a role cannot use are not rendered, and a direct URL to one shows the API's `403` as a
"not available for your role" state.

### 5.4 Promoting a proposal from the console (added 2026-12-12)

`brain promote` in server mode runs four calls from the client: claim, create the record, mark the
proposal promoted, release. A browser tab cannot do that safely: it can close between the calls, the
server keeps no link from a record back to its proposal, so a later promote from another client
creates a second record, and the checks the CLI runs before writing (stale proposal, the same memory
imported elsewhere, an exact duplicate) are skipped. The review of WP6 refused that design.

The server therefore gets one route that does the whole promotion in one transaction, and the
console calls only it:

- It addresses the proposal the way the other proposal routes do and takes the visibility to give
  the record (optional; the server default otherwise), a `force` flag for a stale proposal and an
  `allowDuplicate` flag.
- Under the proposal's lock it re-reads the proposal, refuses a dismissed one, refuses a stale one
  without `force`, and answers an already promoted one with its existing record (the call is
  idempotent).
- It builds the record on the server from the proposal with the same mapping as `brain promote`,
  sets the provenance itself (a client cannot mark an imported memory as reviewed), runs the
  duplicate and imported-elsewhere checks the server has data for, writes the record and marks the
  proposal promoted in the same transaction, and answers with the proposal and the record's kind
  and id.
- Kinds the server has no record type for (ideas) are refused with a stable code; the page explains
  that they are promoted with the CLI.
- A proposal claimed by another client is `409 proposal_claimed`, as on the other routes.

`brain promote` in server mode uses the route when the server offers it and keeps the four-call flow
against an older server. The four separate routes stay (they are part of the published API).

## 6. Graph page

- Data: `GET /v1/graph` (S4 §10), JSON of S3 §7. The page asks for at most 5,000 nodes and shows
  a banner when `truncated` is true, with the filters to narrow down.
- Rendering: a WebGL graph renderer with a force layout computed in a worker. Candidates are
  sigma.js with graphology, and cytoscape.js; the implementer checks both in current
  documentation, measures them on a generated 5,000-node, 15,000-edge graph and picks one.
  Requirement: 30 frames per second while panning at that size on a mid-range laptop; the first
  layout in under 5 seconds.
- Node colour by kind; size by degree; pending relations dashed and dimmed; superseded records
  faded.
- Controls: kind checkboxes, project select, time range slider, text search with focus on the
  hit, "neighbours of selection" depth 1–3, community colouring on/off, layout freeze.
- Click opens a side panel with the record summary, its relations and a link to the detail page.
- Admin scopes add user and machine nodes and a scope switch: organisation, project, user.
  Choosing a user writes the access-audit row (the API does it) and the page says so.
- Export: PNG of the view and the JSON as received.
- Phone layout: the graph is replaced by a searchable neighbour list (a force graph on a phone is
  unusable), with a "show graph anyway" switch.

## 7. Cross-cutting rules

- Text: every string through the i18n module; en is the source, ru and zh are complete before
  release. Dates and numbers through `Intl`.
- Layout: breakpoints from the copied tokens. Tables become cards under the tablet breakpoint;
  filter bars wrap; dialogs go full-screen on phones.
- Theme: dark as in the desktop, plus a light theme through the same tokens
  (`prefers-color-scheme` with a manual switch).
- Markdown: rendered with the desktop's renderer, raw HTML disabled, links `rel="noopener
  noreferrer"`, images only from `data:` (CSP blocks remote ones).
- Errors: the API envelope `{error:{code,message}}` maps to one inline component; `401` triggers
  one silent refresh, then the sign-in page.
- Lists: server pagination, 50 rows, cursor-based where the API gives a cursor.
- Accessibility: keyboard reachable controls, visible focus, labels on inputs, contrast at WCAG
  AA; the graph has the list alternative of §6.
- `data-testid`: `<area>-<element>` in kebab case on page roots, tables, filters, action buttons,
  dialogs, inputs and empty states.

## 8. Tests

- Unit (Vitest): stores, formatters, the access-to-menu mapping, the API error mapping.
- Component: each page with a mocked client for loading, empty, error and filled states.
- End to end (Playwright, local Compose stack with a seeded database): sign-in as member, admin
  and super-admin; the visibility scenario of S4 acceptance 2 through the interface; graph page
  loads 2,000 nodes; settings change is refused for an admin. These run locally and in CI only
  if they fit the existing free job.
- Go: static handler precedence, CSP header, cookie mode of login/refresh/logout, `Origin` check.

## 9. Acceptance

1. `docker compose up` on a clean host serves the sign-in page at the published port; `/v1/*`
   still answers as before.
2. A member sees only the pages of §5.1 and only their own sessions and graph.
3. An admin opens another user's session; the read appears on that user's `/access` page.
4. A super-admin changes `capture.level`; the audit log shows the change with both values.
5. The graph page renders the 5,000-node fixture within the limits of §6.
6. No token is present in `localStorage`, `sessionStorage` or a readable cookie.
7. A record whose body contains `<script>` and an `onerror` image renders as text.
8. Every page passes at 375, 768 and 1280 pixels wide without horizontal scroll.
9. With `BRAIN_CONSOLE=off` the server answers `404` on `/` and the API is unchanged.

## 10. Work packages

| WP | Content | File zone | Depends on |
|---|---|---|---|
| WP1 | Scaffold, tokens and primitives copy, i18n, app shell, router, role menu; embed handler, CSP, placeholder, Dockerfile stage | `web/console/src/{app,shared}`, `internal/adapters/webconsole/`, `deploy/Dockerfile` | — |
| WP2 | Cookie mode for login/refresh/logout, `Origin` check, sign-in page, session store, typed client and generation script | `internal/adapters/httpapi/handlers_auth*.go`, `web/console/src/{entities/session,pages/login,shared/api}` | WP1, S4 WP1 |
| WP3 | My brain, knowledge browse, search, record detail, share | `web/console/src/pages/{home,knowledge}`, `entities/record` | WP2, S4 WP2 |
| WP4 | Sessions list and detail, machines, tokens, account, access page | `web/console/src/pages/{sessions,machines,tokens,account,access}` | WP2, S4 WP3–WP4, WP6 |
| WP5 | Graph page, renderer choice and benchmark, list alternative | `web/console/src/pages/graph`, `widgets/graph` | WP2, S4 WP7 |
| WP6 | Takeaways and proposals pages | `web/console/src/pages/{takeaways,inbox}` | WP2, S4 WP5 |
| WP7 | Admin: users, machines, projects and access, all sessions | `web/console/src/pages/admin/{users,machines,projects,sessions}` | WP2 |
| WP8 | Admin: audit, read audit, logs with live tail, capture health, server health, settings, exchange | `web/console/src/pages/admin/{audit,access-audit,logs,capture,health,settings,exchange}` | WP2, S4 WP6–WP8 |
| WP9 | ru and zh dictionaries, adaptive pass, light theme, accessibility pass, Playwright suite, docs (deploy, docs site in three languages) | `web/console/src/shared/i18n`, `web/console/e2e`, `docs/` | WP3–WP8 |

WP1 runs alone, then WP2 alone. WP3–WP8 own separate page directories and can run in parallel;
`app/routing` and the menu are edited by single-line additions.

## 11. Open questions

- Q-S5-1. Repository placement (program Q4): inside this repository is recommended because the
  console is versioned with the server API and ships in the same image.
- Q-S5-2. Should the desktop get the same graph page in this program? Recommended: later, once
  the widget exists and `localapi-v1` has the route from S3 WP7.
- Q-S5-3. An "ask the brain" chat page is S7 K-05, not part of this spec.
