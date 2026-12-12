import type { GraphData, GraphEdge, GraphNode } from "./types";

/** The edge type a record uses to replace another; its target is superseded. */
export const SUPERSEDES = "supersedes";
/** Node size bounds in renderer pixels (size by degree). */
export const MIN_NODE_SIZE = 3;
export const MAX_NODE_SIZE = 18;
/** Most neighbour hops the "neighbours of selection" control offers. */
export const MAX_DEPTH = 3;

export interface ModelNode extends GraphNode {
  index: number;
  /** Edges of this node in the answer (both directions). */
  degree: number;
  size: number;
  /** Target of an accepted `supersedes` edge. */
  superseded: boolean;
}

export interface ModelEdge extends GraphEdge {
  index: number;
  source: number;
  target: number;
  pending: boolean;
}

/** One relation of a node as the side panel and the neighbour list show it. */
export interface Neighbour {
  node: ModelNode;
  edge: ModelEdge;
  /** `out`: this node → neighbour; `in`: neighbour → this node. */
  direction: "out" | "in";
}

/** The graph prepared once per answer: plain objects, never observable. */
export interface GraphModel {
  nodes: ModelNode[];
  edges: ModelEdge[];
  byId: ReadonlyMap<string, ModelNode>;
  /** Edge indices per node index. */
  incident: number[][];
  /** Project ids present, sorted. */
  projects: string[];
  /** Node kinds present, in first-seen order. */
  kinds: string[];
}

export function nodeSize(degree: number): number {
  return Math.min(MAX_NODE_SIZE, MIN_NODE_SIZE + 1.6 * Math.sqrt(degree));
}

/** Builds the model from a validated answer: indices, degrees, sizes and flags. */
export function buildModel(data: GraphData): GraphModel {
  const byId = new Map<string, ModelNode>();
  const nodes = data.nodes.map((node, index): ModelNode => {
    const model: ModelNode = { ...node, index, degree: 0, size: MIN_NODE_SIZE, superseded: false };
    byId.set(node.id, model);
    return model;
  });
  const incident: number[][] = nodes.map(() => []);
  const edges: ModelEdge[] = [];
  for (const edge of data.edges) {
    const source = byId.get(edge.from);
    const target = byId.get(edge.to);
    if (!source || !target) continue;
    const index = edges.length;
    edges.push({ ...edge, index, source: source.index, target: target.index, pending: edge.status === "pending" });
    incident[source.index]?.push(index);
    if (target.index !== source.index) incident[target.index]?.push(index);
    source.degree += 1;
    if (target !== source) target.degree += 1;
    if (edge.type === SUPERSEDES && edge.status === "accepted") target.superseded = true;
  }
  const projects = new Set<string>();
  const kinds: string[] = [];
  for (const node of nodes) {
    node.size = nodeSize(node.degree);
    if (node.project) projects.add(node.project);
    if (!kinds.includes(node.kind)) kinds.push(node.kind);
  }
  return { nodes, edges, byId, incident, projects: [...projects].sort(), kinds };
}

/** Every relation of a node, the other end resolved. */
export function neighboursOf(model: GraphModel, node: ModelNode): Neighbour[] {
  const out: Neighbour[] = [];
  for (const edgeIndex of model.incident[node.index] ?? []) {
    const edge = model.edges[edgeIndex];
    if (!edge) continue;
    const outgoing = edge.source === node.index;
    const other = model.nodes[outgoing ? edge.target : edge.source];
    if (other) out.push({ node: other, edge, direction: outgoing ? "out" : "in" });
  }
  return out;
}

/** Relations grouped by edge type (and direction), groups sorted by type. */
export function groupNeighbours(neighbours: Neighbour[]): Array<{ key: string; type: string; direction: "out" | "in"; items: Neighbour[] }> {
  const groups = new Map<string, { key: string; type: string; direction: "out" | "in"; items: Neighbour[] }>();
  for (const item of neighbours) {
    const key = `${item.direction}:${item.edge.type}`;
    const group = groups.get(key) ?? { key, type: item.edge.type, direction: item.direction, items: [] };
    group.items.push(item);
    groups.set(key, group);
  }
  return [...groups.values()].sort((a, b) => a.type.localeCompare(b.type) || a.direction.localeCompare(b.direction));
}

/** Node indices within `depth` hops of `start` (breadth first, both directions). */
export function neighbourhood(model: GraphModel, start: number, depth: number): Set<number> {
  const seen = new Set<number>([start]);
  let frontier = [start];
  for (let hop = 0; hop < depth && frontier.length > 0; hop += 1) {
    const next: number[] = [];
    for (const index of frontier) {
      for (const edgeIndex of model.incident[index] ?? []) {
        const edge = model.edges[edgeIndex];
        if (!edge) continue;
        const other = edge.source === index ? edge.target : edge.source;
        if (!seen.has(other)) {
          seen.add(other);
          next.push(other);
        }
      }
    }
    frontier = next;
  }
  return seen;
}

/** The visual filters: they never change what the server sent, only what is shown. */
export interface VisualFilter {
  /** Project id; empty: every project. */
  project: string;
  /** Selected node and the neighbour depth (0: off). */
  focus: { index: number; depth: number } | null;
}

/**
 * Indices of the nodes to show. A project filter keeps the project's nodes
 * plus the project-less nodes (tags, users, machines) next to one of them;
 * a focus keeps the selection's neighbourhood. Both apply together.
 */
export function visibleNodes(model: GraphModel, filter: VisualFilter): Set<number> {
  let visible: Set<number>;
  if (filter.project === "") {
    visible = new Set(model.nodes.map((node) => node.index));
  } else {
    const inProject = new Set(model.nodes.filter((node) => node.project === filter.project).map((node) => node.index));
    visible = new Set(inProject);
    for (const node of model.nodes) {
      if (node.project) continue;
      const touches = neighboursOf(model, node).some((item) => inProject.has(item.node.index));
      if (touches) visible.add(node.index);
    }
  }
  if (filter.focus && filter.focus.depth > 0) {
    const around = neighbourhood(model, filter.focus.index, filter.focus.depth);
    visible = new Set([...visible].filter((index) => around.has(index)));
    visible.add(filter.focus.index);
  }
  return visible;
}

/** Most matches a search lists. */
export const MAX_MATCHES = 50;

/**
 * Nodes whose label or id contains the query (case- and accent-insensitive),
 * exact label matches first, then by degree.
 */
export function searchNodes(model: GraphModel, query: string, visible?: ReadonlySet<number>): ModelNode[] {
  const needle = fold(query.trim());
  if (needle === "") return [];
  const hits = model.nodes.filter((node) => (!visible || visible.has(node.index))
    && (fold(node.label).includes(needle) || fold(node.id).includes(needle)));
  hits.sort((a, b) => Number(fold(b.label) === needle) - Number(fold(a.label) === needle) || b.degree - a.degree
    || a.label.localeCompare(b.label));
  return hits.slice(0, MAX_MATCHES);
}

function fold(value: string): string {
  return value.normalize("NFD").replace(/\p{M}/gu, "").toLocaleLowerCase();
}
