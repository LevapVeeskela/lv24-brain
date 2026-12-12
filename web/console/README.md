# brain-server web console

The browser interface of `brain-server` (design: `docs/superpowers/specs/2026-12-06-s5-web-console-design.md`).
It is a static single-page app built with Vite and embedded into the Go binary; the server serves it
at `/` with an `index.html` fallback for client routes, and the API keeps precedence on `/v1/*`,
`/health`, `/ready`, `/version` and `/openapi.json`. The console has no access logic of its own:
the menu and the route gate follow the capabilities the server returns, and the server refuses
anything a role may not do.

Stack (same versions as `lv24-brain-desktop`): React 19, MobX 7, react-router 7 (browser history
router), openapi-fetch, TypeScript 5.9, Vite 8, Vitest 5. No UI kit, no CSS framework, no CSS-in-JS.

## Commands

Node 22 or newer, npm.

```sh
npm ci --ignore-scripts   # install from the committed lockfile; no dependency needs its install script
npm run dev               # Vite dev server; proxies the API to http://127.0.0.1:8080
npm run typecheck         # tsc for the app and for vite.config.ts / scripts
npm test                  # vitest run
npm run build             # typecheck, then clean the output (keeps .keep), then vite build
npm run preview           # serve the built output
npm run api:generate      # regenerate src/shared/api/generated/schema.d.ts from the server's openapi.json
npm run api:check         # fail when the committed API types are stale (no git needed)
npm run test:build        # scan the built output (CSP, eval, remote URLs, source maps)
npm run check             # api:check + typecheck + test + build + test:build
npm run clean             # delete the previous build output (index.html, assets/, .vite/), keep .keep
```

## Running against a local server

Start `brain-server` on `127.0.0.1:8080` (see `docs/deploy.md`), then `npm run dev`. The dev server
proxies `/v1`, `/health`, `/ready`, `/version` and `/openapi.json`, so the browser sees one origin,
as in production. Another API address: `BRAIN_CONSOLE_API=http://127.0.0.1:9090 npm run dev`.

The proxy keeps the `Host` header, so the server sees the dev server's origin
(`http://127.0.0.1:5173` by default) in `Host` and `Origin`. Start the server with exactly this
pair of settings:

```sh
BRAIN_PUBLIC_URL=http://127.0.0.1:5173      # the dev server's origin; the Origin check compares with it
BRAIN_CONSOLE_INSECURE_COOKIES=1            # plain http on loopback: drop Secure from the console cookie
```

- `BRAIN_PUBLIC_URL` must not point anywhere else (a production host, the server's own
  `:8080`): sign-in, refresh and sign-out are then refused with `403 console_check_failed`, and
  the sign-in page says that `BRAIN_PUBLIC_URL` must equal the address in the address bar.
- `BRAIN_CONSOLE_INSECURE_COOKIES=1` is accepted only with an explicit loopback http
  `BRAIN_PUBLIC_URL` (`localhost`, `127.0.0.1` or `[::1]` with a port); the server refuses to
  start otherwise, and refuses it with an https URL (secure cookies work there).
- A different dev port: set the same origin in both places (`npm run dev -- --port 5174` and
  `BRAIN_PUBLIC_URL=http://127.0.0.1:5174`).

After sign-in the console returns to the page you came from: the sign-in page receives
`?return_to=<path>`, accepted only for in-app paths (never `/login`, `/v1/` or `/assets/`).
Only an expired session and an anonymous deep link carry `return_to`; after a deliberate
sign-out (in this tab or another) the console opens plain `/login`, so on a shared computer the
next person does not land on the previous user's page.

`vite dev` signs in against the server like the build does. To open pages without a server, add
`?as=member`, `?as=admin` or `?as=superadmin` to the first URL: a development stub principal
replaces the API gateway (the header marks it). Pages still get a client from `useApi()`, but
an unauthenticated one: no token, so every API call answers `401` and pages show their error
state. The stub is for layout and navigation work, not for data. The stub exists only in
`vite dev` (`import.meta.env.DEV`); the production build contains neither the stub nor its
fixtures.

## Sign-in and the session

- `POST /v1/auth/login` with `client: "web"`; the refresh token comes back only as an
  `HttpOnly` cookie the console never sees. The access token lives in memory only, in a private
  holder inside `ApiSessionGateway` (`entities/session`): never in web storage, never on
  `window`, never in a MobX store, never logged. A reload gets a new one through the cookie.
- `X-Brain-Console: 1` goes only on login, refresh and logout. Requests use the default fetch
  mode and `credentials: "same-origin"`: with `mode: "same-origin"` (or a form POST) the browser
  sends `Origin: null` under `Referrer-Policy: no-referrer` and the server refuses it.
- The token and the console header go only to the console's own API: the page's origin and a
  path under `/v1/`. A request anywhere else goes out bare.
- A `401` on any other call triggers one refresh, then one retry of the original request; a
  second `401` or `invalid_refresh` ends the session and the console opens
  `/login?return_to=…` with "Your session ended. Sign in again." (dismissable; gone after a
  sign-in or on leaving the page). The auth calls themselves, `/v1/auth/me` and
  `/v1/auth/methods` included, never trigger a refresh: their `401` is the answer.
- A `401` never reaches a page as a state. When the middleware cannot resolve it (the body
  cannot be replayed, the refresh was abandoned, the session changed meanwhile) the call
  rejects with `SessionRetryError`, which `describeError` maps to the retryable kind
  `session_retry`: "Your session was renewed. Try again." (three languages). The session is
  renewed by then, so the retry works.
- Which bodies are retried, one rule for every type: a request without a body, or a body of at
  most 1 MiB (`MAX_REPLAY_BYTES`; JSON, text, `URLSearchParams`, `FormData`, `Blob`), is copied
  once before sending and replayed after the refresh. A larger or streamed body is not copied
  and not retried: the caller gets `session_retry` and may send it again. Upload code should
  expect that answer.
- Sessions have generations: sign-in, sign-out, a refused refresh and a switch to another user
  start a new one. Every request records the generation it was made in, and the client refuses
  to send (not only to retry) a request whose generation is no longer current; it rejects
  locally with `SessionChangingError` (a `SessionRetryError`). After every await the gateway
  checks that its generation is still current and the session live before it stores a token,
  sets the principal, arms a timer or tells the app. So a refresh that races a sign-out never
  brings the token back, and a sign-in that a sign-out overtook leaves nothing behind.
- Every refresh answer names its user. When the cookie belongs to someone else (another user
  signed in in another tab of this browser), the tab switches as a whole: a new generation
  starts and the app is told `switching` first, so it unmounts the signed-in area at once and
  shows the shared loading state; while switching no API request is sent at all. The new
  user's token stays unpublished until `/v1/auth/me` names that user; then token and principal
  are published together, the app goes to the home page **before** the rebuilt shell (keyed by
  the user id) mounts, so no page for the previous user's URL ever mounts under the new user,
  and a notice says "You are now signed in as <name>". With the BroadcastChannel this happens
  at once; without it, at the tab's next refresh or `401`. A changed role (in the refresh
  answer) or changed capabilities (`/v1/auth/me` is read again on each planned refresh,
  outside the lock) reach the menu without a reload.
- One refresh at a time per browser: the server revokes the whole session when a rotated cookie
  is used twice. Refresh, sign-in and sign-out cookie calls run inside the Web Lock
  `lv24-brain-console:refresh`, one cookie call per lock turn (`/v1/auth/me` always runs
  outside it; the cookie-only logout fallback for an expired bearer is a second, separate
  turn). In a tab one refresh is shared by every caller. Tabs announce `refreshed`,
  `signed-in` and `signed-out` (kind and time only, never a token) on the BroadcastChannel
  `lv24-brain-console:session`: sign-out in one tab shows the sign-in page in the others,
  sign-in in one tab signs in a tab that waits on the sign-in page.
- Every cookie call and `/v1/auth/me` gives up after 15 s (`AUTH_TIMEOUT_MS`), so one lock
  holder keeps the lock at most that long; a tab waits for the lock up to 20 s
  (`LOCK_WAIT_MS`, longer than any holder may take) and then reports a network error
  (`LockTimeoutError` is a `NetworkError`). A hung server never holds the other tabs or leaves
  a page loading for ever.
- Inherent limit: a refresh that timed out on our side may still have been processed by the
  server, which then rotated the cookie; the next refresh presents the old cookie, the server
  sees a replay and ends the session. The user signs in again.
- Browsers without the Web Locks API fall back to an in-tab queue (sign-in, sign-out and
  refresh of one tab never overlap) plus a short random wait between tabs.
  There, two tabs that refresh at the same moment can still sign the user out (the server sees
  a replay); sign in again.
- Browsers without BroadcastChannel: a sign-out in another tab is noticed at this tab's next
  refresh or `401`, so it shows "Your session ended" (not "signed out in another tab") and keeps
  `return_to`. Accepted.
- The token is renewed shortly before it expires (a quarter of its lifetime early, at most a
  minute, plus jitter), only while the tab is visible; a tab that comes back after the token
  expired refreshes first. When the server cannot be reached the planned refresh is tried again
  after 5 s, 15 s and 60 s, then only when the tab becomes visible again or the next call meets
  a `401`; a `429` waits at least its `Retry-After` (seconds or an HTTP date; any larger value,
  however many digits, is capped at 15 min; garbage and negatives are ignored).
- If `/v1/auth/me` fails during startup the tab keeps no token and no timer; the error page's
  retry starts the bootstrap again.
- A failed sign-out still clears the tab; the server session may live on until it expires or
  the user signs out again.

## How a page loads data

Every data page follows this pattern; copy it rather than inventing another. The helpers are
small on purpose: one store per page, no shared query cache.

1. **The client:** `const api = useApi()` (`@/shared/api`). It is the one client of the app:
   it attaches the token, renews it on a `401` and retries once. A page never builds a client,
   never reads a token and never imports `app/`.
2. **A store per page instance:** a MobX class in the page's `model/`, created with
   `usePageStore(create, deps?)` (`@/shared/lib`). The hook creates it once per mounted page,
   calls `load()` on mount and `dispose()` on unmount (which aborts the request in flight and
   clears the store's timers). When `deps` change (a `:id` page showing another id) the store
   is created anew and the old one disposed. StrictMode-safe. Never a module-level store: a new
   page instance, or another signed-in user (the signed-in area is keyed by the user id), gets
   a fresh one, so nothing loaded for one is shown to another.
3. **The call:** `expectData(api.GET(path, { params, signal }))` (`@/shared/api`) resolves the
   data or throws the `ApiError` with the server's envelope and `Retry-After`; a success
   without a body (204) is not cast to data, it throws. For calls that answer 204 use
   `expectNoContent(...)`. Pass the store's `signal`, always. For an operation whose OpenAPI
   entry declares no response schema (`data` typed `never`), `expectBody(...)` resolves the
   parsed JSON as `unknown`: parse it at the boundary (the record pages do, in
   `entities/record/api/parse.ts`).
4. **Lists:** `OffsetListStore<Row>(loader, { pageSize, keyOf })` (`@/shared/lib`):
   - `load()`: a new query (first load, filter change, retry of a failed first page): rows
     cleared, the loading view;
   - `loadMore()`: the next page (`limit` = `PAGE_SIZE` from `@/shared/config`, `offset` = rows
     covered); rows already on screen are skipped by `keyOf`, so a row inserted between pages
     never produces a duplicate React key; a failure keeps the rows and sets `moreError`;
   - `reload()`: refresh in place after something changed elsewhere: the rows stay
     (`refreshing`), as many rows as are loaded are asked for again (at most three pages) and
     replaced at once; a failure keeps the old rows and sets `refreshError`;
   - `replace(key, row)`, `remove(key)`, `prepend(row)`: the result of an action on one row,
     without a reload;
   - rows are held by reference (`observableRef`: no deep proxies, a row stays the object the
     server sent); each request cancels the one before it; aborts are ignored.
5. **One object (detail pages):** `ResourceStore<T>(loader)`: `view` is `loading` | `error` |
   `ready`; `load()`, `reload()` in place (`refreshing`, `refreshError`), `set(value)` with an
   action's answer; aborts on a new load and on dispose.
6. **Four states, shared primitives:** a list's `view` is `loading` → `Loading` / skeleton
   (also before the first load starts: a page never flashes its empty state), `error` →
   `ErrorState` with `onRetry={list.load}`, `empty` → `EmptyState`, `filled` → the table or
   cards plus `LoadMore` (pass `error={list.moreError}`: it shows the mapped message and a
   retry, test ids `<testId>-error` and `<testId>-retry-btn`). Errors in a store are always
   values `describeError` reads (`ApiError`, `NetworkError`, `SessionRetryError`, otherwise
   "unknown"); a raw `Response` thrown by a loader becomes the `ApiError` for its status. A
   real server `403` or `404` is an `ErrorState` with that error (it explains itself); the
   menu hides pages a role cannot use, but the server's answer is the authority. A `401` never
   reaches the page as a state (see the session section: at worst `session_retry`).
7. **Filters:** they live in the page store; changing one calls `list.load()`. A text input
   debounces 300 ms with a timer the store owns and clears in `dispose()`. Filters that should
   survive a reload go into the query string through the router's search params
   (`useSearchParams`), never into web storage.

List page with a debounced filter and an action that changes a row:

```ts
// pages/machines/model/MachinesStore.ts
import { makeAutoObservable } from "mobx";
import { expectData, type ApiClient, type components } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore } from "@/shared/lib";

export type Machine = components["schemas"]["Machine"];
const FILTER_DEBOUNCE_MS = 300;

export class MachinesStore {
  /** A filter: lives here, mirrored into the URL by the page. */
  userId: string;
  readonly list: OffsetListStore<Machine>;
  #api: ApiClient;
  #debounce: ReturnType<typeof setTimeout> | undefined;

  constructor(api: ApiClient, userId: string) {
    this.#api = api;
    this.userId = userId;
    this.list = new OffsetListStore<Machine>(
      ({ limit, offset, signal }) =>
        expectData(api.GET("/v1/machines", { params: { query: { limit, offset, userId: this.userId || undefined } }, signal }))
          .then((data) => ({ items: data.items ?? [] })),
      { pageSize: PAGE_SIZE, keyOf: (machine) => machine.id ?? "" },
    );
    makeAutoObservable(this, { list: false }, { autoBind: true });
  }

  load() { return this.list.load(); }

  /** A text filter: shown at once, loaded 300 ms after the last keystroke. */
  setUserId(userId: string) {
    this.userId = userId;
    clearTimeout(this.#debounce);
    this.#debounce = setTimeout(() => void this.list.load(), FILTER_DEBOUNCE_MS);
  }

  /** An action on one row: the server's answer replaces the row; no reload. */
  async revoke(machine: Machine) {
    const id = machine.id ?? "";
    const revoked = await expectData(this.#api.POST("/v1/machines/{id}/revoke", { params: { path: { id } } }));
    this.list.replace(id, revoked);
  }

  dispose() {
    clearTimeout(this.#debounce);
    this.list.dispose();
  }
}
```

```tsx
// pages/machines/ui/MachinesPage.tsx
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { useI18n } from "@/shared/i18n";
import { usePageStore } from "@/shared/lib";
import { Button, EmptyState, ErrorState, Input, LoadMore, Loading, Notice } from "@/shared/ui";
import { MachinesStore } from "../model/MachinesStore";

export const MachinesPage = observer(function MachinesPage() {
  const api = useApi();
  const [params, setParams] = useSearchParams();
  const store = usePageStore(() => new MachinesStore(api, params.get("user") ?? ""));
  const { list } = store;
  const { t } = useI18n();
  const filter = (userId: string) => {
    store.setUserId(userId);
    setParams(userId ? { user: userId } : {}, { replace: true });
  };
  return (
    <div className="page" data-testid="machines-list-page-root">
      <Input value={store.userId} onChange={(event) => filter(event.target.value)} data-testid="machines-user-filter-input" />
      {list.view === "loading" && <Loading label={t("common.loading")} data-testid="machines-loading" />}
      {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="machines-error" />}
      {list.view === "empty" && <EmptyState title={t("machines.empty")} data-testid="machines-empty" />}
      {list.view === "filled" && (
        <>
          {list.refreshError !== null && <ErrorState error={list.refreshError} onRetry={list.reload} data-testid="machines-refresh-error" />}
          {list.refreshing && <Notice variant="info" data-testid="machines-refreshing">{t("common.loading")}</Notice>}
          <ul data-testid="machines-list">
            {list.items.map((machine) => (
              <li key={machine.id}>
                {machine.name}
                <Button onClick={() => void store.revoke(machine)} data-testid="machines-revoke-btn">{t("machines.revoke")}</Button>
              </li>
            ))}
          </ul>
          <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore}
            error={list.moreError} onLoadMore={list.loadMore} testId="machines-load-more" />
        </>
      )}
    </div>
  );
});
```

Detail page (`:id` route):

```tsx
// pages/sessions/ui/SessionPage.tsx (route /sessions/:id)
import { observer } from "mobx-react-lite";
import { useParams } from "react-router";
import { expectData, useApi, type components } from "@/shared/api";
import { useI18n } from "@/shared/i18n";
import { ResourceStore, usePageStore } from "@/shared/lib";
import { ErrorState, Loading } from "@/shared/ui";

type WorkSession = components["schemas"]["WorkSession"];

export const SessionPage = observer(function SessionPage() {
  const api = useApi();
  const { id = "" } = useParams();
  // `[id]`: another id is another store; nothing of the previous session stays on screen.
  const session = usePageStore(() => new ResourceStore<WorkSession>((signal) =>
    expectData(api.GET("/v1/sessions/{id}", { params: { path: { id } }, signal }))), [id]);
  const { t } = useI18n();
  return (
    <div className="page" data-testid="session-detail-page-root">
      {session.view === "loading" && <Loading label={t("common.loading")} data-testid="session-loading" />}
      {session.view === "error" && <ErrorState error={session.error} onRetry={session.load} data-testid="session-error" />}
      {session.view === "ready" && <h1 data-testid="session-title">{session.value?.id}</h1>}
    </div>
  );
});
```

(Real endpoints and types; for another page take them from `generated/schema.d.ts`. The page's
own message keys, `machines.empty` and `machines.revoke` here, are added in all three
languages.) Test a page store with a fake `fetch` behind `createApiClient({ baseUrl, fetch })`,
and the page with `renderApp`; never against the network.

## Build output contract (with the Go side)

- Output directory: `$BRAIN_CONSOLE_OUT_DIR` when set, else `../../internal/adapters/webconsole/dist`.
- `emptyOutDir` is off; `npm run clean` (also run by `npm run build` after the typecheck, so a
  failed typecheck keeps the last good build) deletes only what a build writes: `index.html` and
  other top-level build files (`.html`, `.js`, `.css`, `.map`, images, `.txt`), `assets/` and
  `.vite/`, and the build marker last. Anything else, and `.keep` (committed by the Go side),
  stays. The scripts never create `.keep`.
- A successful build writes the marker `.brain-console-build` (a dotfile, so the server never
  serves it) into the output directory.
- `clean` and the build use a directory only when it is the default output directory, holds the
  marker from an earlier build, or is missing, empty or holds only `.keep` (the Docker build's
  first use). Anything else is refused and nothing is deleted. Second layer, by real path (so a
  junction or symlink cannot disguise them): never a filesystem root, the repository root,
  `web/console` or one of its ancestors, or a directory holding `package.json`, `.git` or
  `go.mod`.
- Hashed assets go to `assets/`; the app is served from `/` (`base: '/'`).
- The built output is not committed.

## Layout rules

Feature-sliced layers, dependencies only downward:
`app → pages → widgets → features → entities → shared`.

- Each slice (`pages/<name>`, `pages/admin/<name>`, `widgets/<name>`, `features/<name>`,
  `entities/<name>`) and each shared segment (`shared/ui`, `shared/i18n`, `shared/lib`,
  `shared/config`, `shared/api`, `shared/storage`) exposes an `index.ts`; import other slices only
  through it.
  No imports between slices of one layer, and no import cycles. `src/app/architecture.test.ts`
  enforces this.
- Routes and the menu come from one table: `src/shared/config/routes.ts` (path, `data-testid`
  of the page root, title, section, required capability). `src/app/routing/pageLoaders.ts` maps each
  route to the lazily loaded component of its page directory. A work package fills its page by
  editing only `src/pages/<its page>/`.
- Page roots carry `data-testid="<area>-<page>-page-root"`; other test ids `<area>-<element>`.
- Every string goes through `shared/i18n` (en is the source; ru and zh must have the same keys, a
  test fails otherwise). Dates and numbers through `Intl` (`shared/lib/format.ts`).
- Breakpoints: phone < 768 px ≤ tablet < 1024 px ≤ desktop (`shared/config/breakpoints.ts` and the
  `--bp-*` tokens). Tables become cards under the tablet breakpoint; dialogs go full-screen on phones.
- Web storage holds only the language and theme preferences (`shared/storage`). Never tokens,
  principals or API data.

## Content Security Policy (for contributors)

The server sends
`default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'`.
So:

- no inline `<script>` or `<style>` and no `style="…"` attributes, in `index.html` or anywhere;
  no `style={{…}}` in TSX; dynamic values go through classes or custom properties set via the CSSOM;
- no CSS-in-JS, no `eval` / `new Function`, no raw HTML injection;
- no fonts, images or scripts from other origins (system font stack; icons are inline SVG in the
  repository); images only from the app or `data:`;
- the Vite build must not inline scripts or styles into `index.html` (`modulePreload.polyfill`
  is off, `assetsInlineLimit` is 0).

`src/app/csp.test.ts` checks the source `index.html` and scans the sources for these patterns.
`npm run test:build` (`scripts/scan-build.mjs`, part of `npm run check`) scans the built output.
Third-party code is built into its own `assets/vendor-*.js` chunk so the scan can tell it apart.

- `index.html`: inline script or style, `style` attributes, inline handlers, scripts or links
  from other origins, `<base>`.
- Every chunk, vendor included: `eval(`, `new Function`, `blob:` URL literals and
  `URL.createObjectURL`, `insertRule`, `new Worker(` / `importScripts(`, source maps (files and
  `sourceMappingURL`), CSS `@import`, and URLs: `http(s)` other than the library documentation
  links and the two never-fetched strings listed in the script, protocol-relative `"//host"`
  literals, `ws:` / `wss:`. Comments (licence banners) are ignored.
- Our chunks only (not `vendor-*.js`): `createElement("style")`, `.cssText` assignment and
  `setAttribute("style", …)`. React DOM itself creates `<style>` elements, so the vendor chunk is
  not checked for these; our source is also checked by `src/app/csp.test.ts`.

## Tests

- Fast tests run in the node environment (`renderToStaticMarkup`, pure functions).
- Behaviour tests opt in per file with `// @vitest-environment jsdom` and use Testing Library
  (`src/shared/lib/testing/dom.ts` provides `matchMedia`, a minimal `<dialog>.showModal()` and
  cleanup; `src/app/testing/renderApp.tsx` renders the whole app on a memory router).
- `src/app/architecture.test.ts` also fails on runtime import cycles between modules and on any
  dependency cycle between shared segments, and when production code (any layer) imports a
  `testing/` helper, `@testing-library/*`, `jsdom` or `vitest`.
- `src/app/storage.test.ts` fails on any use of `localStorage`, `sessionStorage` (also by
  computed access such as `window["local" + "Storage"]`), cookies (`document.cookie`,
  `document["cookie"]`, `cookieStore`), `indexedDB`, `caches`, `window.name` or `history` state
  outside `shared/storage`; `src/app/tokenSafety.dom.test.tsx` checks that the
  access token is reachable from neither `window` nor the stores and is never logged.
- `src/entities/session/testing` has a strict in-memory auth server (shared cookie jar, replay
  detection, two users, role changes) plus Web Locks, BroadcastChannel, timer and visibility doubles for multi-tab tests;
  `ApiSessionGateway.races.test.ts` covers refresh racing sign-out, a second user, hung requests
  and back-off.
