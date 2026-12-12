import type { EdgeStatus, GraphData, GraphEdge, GraphNode, GraphStats } from "./types";

/** The answer of `GET /v1/graph` did not have the documented shape. */
export class InvalidGraphError extends Error {
  constructor(what: string) {
    super(`invalid graph response: ${what}`);
    this.name = "InvalidGraphError";
  }
}

type Json = Record<string, unknown>;

const isObject = (value: unknown): value is Json => value !== null && typeof value === "object" && !Array.isArray(value);
const text = (value: unknown): string | undefined => (typeof value === "string" && value !== "" ? value : undefined);
const count = (value: unknown): number | undefined =>
  typeof value === "number" && Number.isInteger(value) && value >= 0 ? value : undefined;

function parseNode(value: unknown, index: number): GraphNode {
  if (!isObject(value)) throw new InvalidGraphError(`node ${index}`);
  const id = text(value.id);
  const kind = text(value.kind);
  if (!id || !kind) throw new InvalidGraphError(`node ${index} without id or kind`);
  const node: GraphNode = { id, kind, label: text(value.label) ?? id, weight: count(value.weight) ?? 0 };
  const project = text(value.project);
  if (project) node.project = project;
  const ts = text(value.ts);
  if (ts) node.ts = ts;
  return node;
}

function parseEdge(value: unknown, index: number): GraphEdge {
  if (!isObject(value)) throw new InvalidGraphError(`edge ${index}`);
  const from = text(value.from);
  const to = text(value.to);
  if (!from || !to) throw new InvalidGraphError(`edge ${index} without ends`);
  const status: EdgeStatus = value.status === "pending" ? "pending" : "accepted";
  return { from, to, type: text(value.type) ?? "links", status };
}

function parseStats(value: unknown, nodes: number, edges: number): GraphStats {
  const raw = isObject(value) ? value : {};
  const unavailable = Array.isArray(raw.unavailable_kinds)
    ? raw.unavailable_kinds.filter((kind): kind is string => typeof kind === "string")
    : [];
  return {
    nodes: count(raw.nodes) ?? nodes,
    edges: count(raw.edges) ?? edges,
    totalNodes: count(raw.total_nodes),
    cutEdges: count(raw.cut_edges),
    unavailableKinds: unavailable,
  };
}

/**
 * Validates the body of `GET /v1/graph`. Nodes and edges must be arrays of
 * objects with ids; an edge whose end is not a node of the answer is dropped
 * (the server never sends one, but the console must not draw a dangling edge).
 */
export function parseGraph(raw: string): GraphData {
  let body: unknown;
  try {
    body = JSON.parse(raw);
  } catch {
    throw new InvalidGraphError("not JSON");
  }
  if (!isObject(body) || !Array.isArray(body.nodes) || !Array.isArray(body.edges)) {
    throw new InvalidGraphError("nodes and edges must be arrays");
  }
  const nodes: GraphNode[] = [];
  const ids = new Set<string>();
  body.nodes.forEach((value, index) => {
    const node = parseNode(value, index);
    if (ids.has(node.id)) return;
    ids.add(node.id);
    nodes.push(node);
  });
  const edges = body.edges.map(parseEdge).filter((edge) => ids.has(edge.from) && ids.has(edge.to));
  return { nodes, edges, truncated: body.truncated === true, stats: parseStats(body.stats, nodes.length, edges.length), raw };
}
