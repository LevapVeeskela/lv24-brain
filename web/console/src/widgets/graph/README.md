# widgets/graph

The knowledge graph of `GET /v1/graph` for `/graph` (scope `me`) and
`/admin/graph` (org, project or user scope). Public API: `index.ts`.

## Structure

| Part | Role |
|---|---|
| `api/graphApi.ts` | `GET /v1/graph`, read as text so the JSON export is byte-exact; the access reason goes in `X-Access-Reason-Encoded` |
| `model/parse.ts` | validation at the boundary (the OpenAPI document types nodes and edges as open objects) |
| `model/graphModel.ts` | plain-object model per answer: degree, size, pending and superseded flags, neighbours, visual filters, search |
| `model/query.ts` | URL query (kinds, project, since, until, q, depth, scope) |
| `model/GraphStore.ts` | MobX store; the answer is held by reference, never as deep observable state |
| `worker/` | module worker: ForceAtlas2 layout and seeded Louvain communities |
| `renderer/` | `GraphRenderer` interface and the sigma adapter (lazy chunk); tests use a fake |
| `ui/` | widget, canvas, controls, side panel, list view, legend, `graph.css` |

Server filters (scope, kinds, since, until) refetch after 300 ms; each request
cancels the one before. Visual filters (project, depth, selection) change what
is shown; the search only changes the highlight, and its text is written into
the URL 300 ms after the last keystroke. The renderer gets one batched update
per change and skips updates that change nothing. Superseded records: the
server omits records whose validity ended, so a node counts as superseded when
it is the target of an accepted `supersedes` edge in the answer.

Time range: two date inputs (from, to), not the slider of the design. A slider
over an unknown span of years is hard to set to a day by keyboard and screen
reader, and the native date input already is accessible and localised. Days
are local: "from" is the start of that day and "to" its last millisecond in the
browser's time zone, sent as UTC instants. An impossible day or an end before
the start is explained at the field and never sent.

Admin scopes (see `handlers_graph.go`): every admin read records the other
users' private items it returns in their access logs, whatever the scope. A
`user:<other id>` scope also writes a graph row, so the page never reads it on
its own (reload, link, history, a pick in the user list): it says what the read
records and waits for "Show this user's graph". `user:<own id>` is the admin's
own graph, which the server serves as `me` without an audit row.

## Renderer choice

sigma.js 4 + graphology, chosen over cytoscape.js on 2026-12-12.

Benchmark: a deterministic clustered graph of 5,000 nodes and 15,000 edges
(40 clusters, 20 % pending edges). Layout: ForceAtlas2, 100 iterations (the
product runs 60 iterations first, then refines in steps of 15 up to 240),
Barnes-Hut θ 0.6, in a module worker; Louvain with a seeded generator. The same
worker fed both renderers (cytoscape with the preset layout). Production build
served by `vite preview`, installed Chrome 158 driven over CDP, window
1280 × 800. Panning: 5 s of mouse drag, ±6 px per move; fps counted from
renderer frames and from requestAnimationFrame. The 4× rows use CDP CPU
throttling, which slows the main thread only, not the worker.

Machine: Intel Core Ultra 9 185H, 95 GB RAM; WebGL on an NVIDIA RTX 5080
laptop GPU (ANGLE, Direct3D 11). These fps figures come from a high-end GPU and
were not measured on mid-range hardware. CPU throttling slows neither the GPU
nor the worker, so the 4× rows say only that the main thread is not the limit;
they do not stand in for a mid-range machine.

| Case | CPU | Layout in worker, ms | First render, ms | Panning fps |
|---|---|---|---|---|
| sigma | 1× | 1,877 (+38 Louvain, 49 communities) | 2,970 | 148.7 |
| sigma, hide edges on move | 1× | – | 1,914 | 150.7 |
| cytoscape, canvas | 1× | ~1,717 | 2,709 | 7.6 |
| cytoscape, WebGL | 1× | ~1,692 | 2,518 | 61.5 (rAF; no render events in WebGL mode) |
| sigma | 4× | 1,741 | 2,410 | 145.8 |
| cytoscape, canvas | 4× | – | 7,063 | 1.4 |
| cytoscape, WebGL | 4× | – | 4,711 | 16.4 |

Targets: layout under 5 s off the main thread, at least 30 fps while panning.
Only sigma meets the fps target under throttling.

Mitigations for weaker GPUs, in the adapter: above 4,000 edges
(`HIDE_ON_MOVE_EDGES`) edges and labels are hidden while the camera moves and
drawn again when it stops; labels are drawn only for nodes rendered at 9 px or
more (`labelRenderedSizeThreshold`); the list view stays available.

| Bundle (minified / gzip) | sigma + graphology | cytoscape |
|---|---|---|
| renderer chunk | 442 kB / 110.9 kB | 443.8 kB / 141.6 kB |

In the console build: `vendor-graph-*.js` 450.7 kB / 113.3 kB gzip,
`sigmaRenderer-*.js` 3.7 kB / 1.6 kB gzip (both load only when a graph is
drawn), `graph-layout.worker-*.js` 98 kB, widget chunk 30.9 kB / 9.9 kB gzip
(graph pages only). No graph code or library is in the initial chunks; the
graph messages (en, ru, zh) add about 5.6 kB gzip to the message chunk.

### CSP findings

The policy is `script-src 'self'; style-src 'self'; img-src 'self' data:`.

- cytoscape always injects a `<style>` element into `head`: blocked by
  `style-src 'self'`. One more reason against it.
- sigma 4 injects a `<style>` only for its gesture hint with
  `gestureTarget: "shared"`; the adapter sets `gestureTarget: "graph"`.
  sigma's SVG edge-label attachments use `URL.createObjectURL` (unused here;
  `img-src` would block them). The `.cssText` write on its hidden measuring
  element is CSSOM, which the CSP allows.
- graphology-layout-forceatlas2: its `worker.js` supervisor and the
  `createWorker` helper in `helpers.js` build Blob workers, which the CSP
  blocks. The console imports only the pure step function
  `graphology-layout-forceatlas2/iterate.js` and builds the matrices itself
  (`worker/layoutCore.ts`), so neither ships.
- @sigma/export-image is not used: it creates a second sigma instance and
  pulls in file-saver. The PNG export draws sigma's canvas layers on one 2D
  canvas.

`scripts/scan-build.mjs` allows exactly three forms, each only in its own chunk
(`GRAPH_CHUNK_ALLOWANCES`): Vite's `new Worker(new URL("/assets/graph-layout.worker-….js", import.meta.url), {type: "module"})`
and the download helper's `URL.createObjectURL` in `assets/graph-*.js`, and
sigma's SVG `URL.createObjectURL` in `assets/vendor-graph-*.js`.

## Accessibility and layouts

The list view shows the same nodes and relations as text and works by keyboard
alone. It replaces the canvas on phones (with a "show graph anyway" switch),
on request at any width, and when WebGL 2 is missing or the renderer cannot
start. A lost WebGL context keeps the canvas: sigma restores it when the
browser allows, and "draw again" builds a new renderer otherwise. The WebGL
probe runs once, after the first render. Reduced motion makes camera moves
jump instead of animating. Theme colours are read again on a theme switch and
on a change of the system light or dark setting.

Shapes: notes (circle), decisions (diamond), attempts (triangle), handoffs
(square) and projects (bar) each have their own shape. The other kinds share
these five shapes and differ by colour; the legend says so, and the side panel
and the list view name every node's kind. Pending relations and superseded
records are also stated in words and badges; the legend explains only the
marks the answer has.

The selected node: a labelled region beside the canvas on wider screens
(Escape closes it while focus is inside), a modal dialog on phones; focus
returns to where it was. Community colours have 3:1 contrast on the canvas in
both themes (`ui/graphColors.test.ts`).
