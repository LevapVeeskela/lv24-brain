import { UndirectedGraph } from "graphology";
import louvain from "graphology-communities-louvain";
import iterate, { type ForceAtlas2Settings } from "graphology-layout-forceatlas2/iterate.js";

/**
 * The layout and community computation, independent of the worker so it can
 * be tested in node. Nodes are numbered 0..count-1; `edges` holds pairs of
 * node numbers.
 *
 * Layout: one ForceAtlas2 step is graphology-layout-forceatlas2's pure
 * `iterate.js`, fed with matrices built here. The package entry is not
 * imported: it pulls in `helpers.js`, whose Blob-based worker helper must not
 * ship under the console's CSP. Communities: Louvain with a seeded random
 * generator, so the same graph gets the same colours.
 */

/** Values per node and per edge in the ForceAtlas2 matrices (iterate.js PPN / PPE). */
const PPN = 10;
const PPE = 3;
/** Barnes-Hut approximation above this many nodes; its accuracy. */
const BARNES_HUT_FROM = 500;
const BARNES_HUT_THETA = 0.6;

export interface LayoutGraph {
  /** Deduplicated undirected graph (Louvain). */
  graph: UndirectedGraph;
  count: number;
  /** x, y, dx, dy, old dx, old dy, mass, convergence, size, fixed per node. */
  nodes: Float32Array;
  /** source offset, target offset, weight per edge. */
  edges: Float32Array;
  settings: ForceAtlas2Settings;
}

/** A deterministic 32-bit linear congruential generator in [0, 1). */
export function seededRandom(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state / 4294967296;
  };
}

/** The settings graphology's `inferSettings` gives, with Barnes-Hut from 500 nodes. */
export function layoutSettings(count: number): ForceAtlas2Settings {
  return {
    linLogMode: false,
    outboundAttractionDistribution: false,
    adjustSizes: false,
    edgeWeightInfluence: 1,
    scalingRatio: 10,
    strongGravityMode: true,
    gravity: 0.05,
    slowDown: 1 + Math.log(Math.max(1, count)),
    barnesHutOptimize: count > BARNES_HUT_FROM,
    barnesHutTheta: BARNES_HUT_THETA,
  };
}

export function createLayoutGraph(count: number, edges: Uint32Array, positions: Float32Array): LayoutGraph {
  const graph = new UndirectedGraph();
  for (let index = 0; index < count; index += 1) graph.addNode(String(index));
  for (let offset = 0; offset + 1 < edges.length; offset += 2) {
    const source = edges[offset] ?? 0;
    const target = edges[offset + 1] ?? 0;
    if (source === target || source >= count || target >= count) continue;
    graph.mergeEdge(String(source), String(target));
  }
  const nodeMatrix = new Float32Array(count * PPN);
  for (let index = 0; index < count; index += 1) {
    const at = index * PPN;
    nodeMatrix[at] = positions[2 * index] ?? 0;
    nodeMatrix[at + 1] = positions[2 * index + 1] ?? 0;
    nodeMatrix[at + 6] = 1; // mass: 1 + degree, completed below
    nodeMatrix[at + 7] = 1; // convergence
    nodeMatrix[at + 8] = 1; // size
  }
  const edgeMatrix = new Float32Array(graph.size * PPE);
  let at = 0;
  graph.forEachEdge((_edge, _attributes, source, target) => {
    const sourceAt = Number(source) * PPN;
    const targetAt = Number(target) * PPN;
    nodeMatrix[sourceAt + 6] = (nodeMatrix[sourceAt + 6] ?? 1) + 1;
    nodeMatrix[targetAt + 6] = (nodeMatrix[targetAt + 6] ?? 1) + 1;
    edgeMatrix[at] = sourceAt;
    edgeMatrix[at + 1] = targetAt;
    edgeMatrix[at + 2] = 1;
    at += PPE;
  });
  return { graph, count, nodes: nodeMatrix, edges: edgeMatrix, settings: layoutSettings(count) };
}

/** Runs `iterations` ForceAtlas2 steps on the current positions. */
export function runIterations(layout: LayoutGraph, iterations: number): void {
  if (layout.count === 0) return;
  for (let step = 0; step < iterations; step += 1) iterate(layout.settings, layout.nodes, layout.edges);
}

export function readPositions(layout: LayoutGraph): Float32Array {
  const positions = new Float32Array(layout.count * 2);
  for (let index = 0; index < layout.count; index += 1) {
    const x = layout.nodes[index * PPN] ?? 0;
    const y = layout.nodes[index * PPN + 1] ?? 0;
    positions[2 * index] = Number.isFinite(x) ? x : 0;
    positions[2 * index + 1] = Number.isFinite(y) ? y : 0;
  }
  return positions;
}

/** Community number per node (0 = the largest community), deterministic for a seed. */
export function detectCommunities(layout: LayoutGraph, seed: number): Int32Array {
  const result = new Int32Array(layout.count);
  if (layout.count === 0) return result;
  const mapping = layout.graph.size === 0 ? {} : louvain(layout.graph, { rng: seededRandom(seed) });
  // Renumber by size (then by first node) so colours do not depend on Louvain's internal ids.
  const members = new Map<number, number[]>();
  for (let index = 0; index < layout.count; index += 1) {
    const community = mapping[String(index)] ?? -1 - index;
    const list = members.get(community) ?? [];
    list.push(index);
    members.set(community, list);
  }
  const ordered = [...members.values()].sort((a, b) => b.length - a.length || (a[0] ?? 0) - (b[0] ?? 0));
  ordered.forEach((list, rank) => {
    for (const index of list) result[index] = rank;
  });
  return result;
}
