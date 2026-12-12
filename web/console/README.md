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
  `:8080`): sign-in and other writes from the console are then refused by the Origin check.
- `BRAIN_CONSOLE_INSECURE_COOKIES=1` is accepted only with an explicit loopback http
  `BRAIN_PUBLIC_URL` (`localhost`, `127.0.0.1` or `[::1]` with a port); the server refuses to
  start otherwise, and refuses it with an https URL (secure cookies work there).
- A different dev port: set the same origin in both places (`npm run dev -- --port 5174` and
  `BRAIN_PUBLIC_URL=http://127.0.0.1:5174`).

After sign-in the console returns to the page you came from: the sign-in page receives
`?return_to=<path>`, accepted only for in-app paths (never `/login`, `/v1/` or `/assets/`).

Until sign-in lands (WP2), `vite dev` boots with a development stub principal: `?as=member`
(default), `?as=admin` or `?as=superadmin`. The stub exists only in `vite dev`
(`import.meta.env.DEV`); a production build has none and shows the sign-in page without a session.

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
