# Knowledge graph export

`brain graph export` writes the knowledge graph of curated memory: projects,
records, sessions, takeaways and tags as nodes, and typed relations, `[[id]]`
links, session and evidence joins as edges. The same JSON document is served by
the local API (`GET /v1/graph`, see [localapi-v1.md](localapi-v1.md)) and by
the MCP tool `brain_graph(action=knowledge)` (see [mcp.md](mcp.md)). It is a
different thing from `brain graphs` and `brain code`, which refresh and query
external **code** graphs ([code-graph.md](code-graph.md)).

## Command

```sh
brain graph export --format json|graphml|dot|mermaid [--project P] [--kinds a,b]
                   [--since 7d|2026-11-01] [--max-nodes N] [--out FILE]
                   [--include-superseded] [--include-unreviewed] [--config …]
```

- `--format` is required; a missing or unknown format, an unknown kind, a bad
  `--since` or a negative `--max-nodes` is a usage error (exit 2).
- Without `--out` the document is the only output on stdout. With `--out` the
  file is written atomically (temporary file in the same directory, then
  rename; a symbolic link or a directory at the path is refused) and one line
  goes to stdout: `wrote FILE: nodes=N edges=M truncated=false`.
- `--project` takes an id, alias or checkout path; without it every project is
  exported.
- `--since` accepts `24h`, `7d`, `2w`, a date or an RFC3339 time, like
  `brain search --since`.
- `--max-nodes 0` (the default) exports every node and every edge.

Server mode uses the same use case through the server client: projects,
records, tags, relations and links are exported; sessions and takeaways live in
the local data directory only. When they are requested (no `--kinds`, or a
`--kinds` that names them) they are listed in `stats.unavailable_kinds` and the
command prints one warning line to stderr, so a missing kind is never mistaken
for an empty one.

## JSON contract

The JSON form is the contract shared with graph clients. Its schema is
[`schemas/knowledge-graph.schema.json`](schemas/knowledge-graph.schema.json)
(JSON Schema 2020-12); a test validates exports against it, and another keeps
the OpenAPI components of `GET /v1/graph` identical to it. The objects are
open: new keys are only ever added, never removed or retyped, so a client must
ignore keys it does not know.

```json
{"nodes":[{"id":"decision-…","kind":"decision","label":"…","project":"demo","ts":"2026-12-06T09:00:00Z","weight":3}],
 "edges":[{"from":"…","to":"…","type":"supersedes","status":"accepted"}],
 "truncated":false,"stats":{"nodes":120,"edges":211}}
```

| Field | Rule |
|---|---|
| `nodes[].id`, `kind`, `label`, `weight` | always present |
| `nodes[].project` | omitted only on a tag node of an all-projects export (tags are shared) |
| `nodes[].ts` | creation time of records, takeaways and projects, start time of sessions; UTC, whole seconds (RFC 3339); omitted on tags |
| `nodes[].weight` | degree of the node in the exported graph |
| `edges[].status` | always present: `accepted` or `pending` |
| `stats.nodes`, `stats.edges` | always present |
| `stats.total_nodes` | additive: nodes before the node cap, only when that cap cut |
| `stats.dangling_edges` | additive: edges dropped because one end was never a candidate node |
| `stats.cut_edges` | additive: edges dropped by the node cap or the edge cap |
| `stats.unavailable_kinds` | additive: requested kinds this brain cannot read (`session`, `takeaway` in a server-mode export; `idea` in the server's own `GET /v1/graph`); omitted when empty |

Nodes are sorted by kind (in the order of the node table below), then id;
edges by `from`, `to`, `type`. The same data gives the same bytes.

## Vocabulary

| Node kind | Source |
|---|---|
| `project` | every exported project |
| `note`, `decision`, `attempt`, `handoff`, `idea` | curated records |
| `session` | session records (local and git mode) |
| `takeaway` | proposed and accepted project takeaways (local and git mode) |
| `tag` | note and idea tags |
| `user`, `machine` | the server's `GET /v1/graph` only, admin scopes (`user:<id>`, `org`): the owners of the sessions in the answer and the enrolled machines that ran them |

| Edge type | From → to |
|---|---|
| relation kinds (`supersedes`, `depends_on`, `relates_to`, …) | record or idea → record, with the relation status; a record's approved supersede link is a `supersedes` edge too |
| `links` | record → record named by `[[id]]` or `[[project/id]]` in its text |
| `written_in` | record or takeaway → the session whose harness and native id it carries |
| `evidence` | takeaway → cited record or session |
| `in_project` | record, session or takeaway → its project |
| `tagged` | note or idea → tag |
| `owns`, `ran` | server `GET /v1/graph` only: user → session it owns, machine → session it ran |

## Ids

- A record, session or takeaway node uses its own id in a one-project export.
- Record ids are unique per project only, so an all-projects export qualifies
  them as `<project>/<id>` (the `[[project/id]]` link syntax).
- A link into another project always points at `<project>/<id>`: in a
  one-project export it can never be taken for a record of the same id in the
  exported project, and it is dropped as dangling.
- A `[[alias/id]]` link names its project by id or alias; the alias is
  resolved to the project id, so it reaches the same node as `[[id]]`.
- Projects are `project:<id>`, tags `tag:<key>`. The key is the tag in lower
  case with control and invisible characters removed and inner whitespace
  collapsed, so `Go`, `go` and `go ` are one node; its label is the smallest
  spelling seen.

## What is left out

- Memos (personal scratch text) and the project state are never exported; the
  kinds filter refuses them.
- Rejected relations, rejected and retired takeaways, global takeaways and
  commit evidence (a commit is not a node).
- Quarantined records (unreviewed agent, connector or import writes) and
  proposed takeaways unless `--include-unreviewed`, as in agent context, which
  only receives accepted takeaways.
- Records whose validity ended (superseded or invalidated) unless
  `--include-superseded`. A `supersedes` edge points at the replaced record,
  so `supersedes` edges appear only with `--include-superseded`.
- Edges whose other end is not exported: broken links, filtered kinds, other
  projects, records outside `--since`. They are counted in
  `stats.dangling_edges`. A local API token limited to one project therefore
  sees a `dangling_edges` count that includes links into other projects: the
  count only, never their ids.
- With `--kinds` or `--since`, project and tag nodes that no edge reaches.

A session node label is its harness and start date (`claude 2026-12-06`): the
machine name, user, model and git paths of a session never leave the engine.

## Caps and ranking

| Surface | Node cap | Limit 0 means | Edge cap |
|---|---|---|---|
| `brain graph export` | none by default; `--max-nodes N` | no cap | 4 × N with `--max-nodes`, else none |
| `GET /v1/graph` | `limit`, default 2,000, max 5,000 | refused (`400`) | 4 × `limit` |
| `brain_graph(action=knowledge)` | `limit` ≤ 200, default 200 | the cap of 200 | 4 × `limit` |

When the node cap cuts, nodes are ranked by degree (descending), then time
(newest first), then id; edges to cut nodes are dropped. Then, when more edges
than the edge cap remain, edges are ranked by the sum of their end degrees
(descending), then `from`, `to`, `type`, and the rest are dropped. Either cut
sets `truncated` and counts the dropped edges in `stats.cut_edges`; `weight` is
recomputed on the kept graph (a node can keep weight 0 after an edge cut). The export reads each project once per
record kind; building a 10,000-record graph is linear (a test and
`BenchmarkBuildKnowledgeGraph10k` cover it).

## Formats

Labels are record text: they are cut to 80 characters on a character boundary,
reduced to one line with control characters removed, and escaped per format.

- **json** — the contract above, indented.
- **graphml** — directed GraphML with `<key>` declarations for `kind`, `label`,
  `project`, `ts`, `weight` (nodes) and `type`, `status` (edges); every value
  is XML-escaped. Open it in a standard graph tool: Gephi (File → Open), yEd
  (File → Open, then Layout) or Cytoscape (File → Import → Network from File).
- **dot** — a Graphviz `digraph`; ids and labels are double-quoted and
  escaped, edge labels are the edge type, pending edges are dashed. Render with
  `dot -Tsvg graph.dot -o graph.svg`.
- **mermaid** — `graph LR` with generated node ids (`n1`, `n2`, …); labels keep
  only letters, digits, spaces and `. , : ! ? - _ / + = @ ' ( )`, so record
  text can never become a Mermaid directive, comment, link or style. Pending
  edges are dotted. Mermaid is for small graphs: keep it to about 30 nodes
  (`--project P --max-nodes 30`); larger graphs belong in GraphML.
