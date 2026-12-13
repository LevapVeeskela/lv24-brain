import type { MultiDirectedGraph } from "graphology";
import { describe, expect, it, vi } from "vitest";
import type { RenderEdge, RenderNode, RendererColors } from "./types";

/**
 * A stand-in for sigma's node indexing: nodes added to the graph are indexed
 * only by `refresh()` (sigma does it on its next frame), and an attribute-only
 * update (`updateEach*Attributes` with hints, which skips re-indexing) of a
 * node not yet indexed throws, as sigma does.
 */
class FakeSigma {
  readonly #indexed = new Set<string>();
  readonly #graph: MultiDirectedGraph;

  constructor(graph: MultiDirectedGraph) {
    this.#graph = graph;
    graph.on("cleared", () => this.#indexed.clear());
    graph.on("eachNodeAttributesUpdated", ({ hints }) => {
      if (!hints.attributes) return;
      for (const node of graph.nodes()) {
        if (!this.#indexed.has(node)) throw new Error(`Sigma: node "${node}" can't be repaint`);
      }
    });
  }

  refresh(): void {
    for (const node of this.#graph.nodes()) this.#indexed.add(node);
  }

  on(): void {}
  setSettings(): void {}
  removeAllListeners(): void {}
  kill(): void {}
  setNodesState(): void {}
  getNodeDisplayData(): undefined {
    return undefined;
  }
  getCamera() {
    return { setState: () => undefined, animate: () => Promise.resolve(), getState: () => ({ x: 0.5, y: 0.5, ratio: 1, angle: 0 }) };
  }
}

vi.mock("sigma", () => ({
  default: FakeSigma,
  DEFAULT_CAMERA_STATE: { x: 0.5, y: 0.5, ratio: 1, angle: 0 },
  DEFAULT_STYLES: { nodes: {}, edges: {} },
}));
vi.mock("sigma/rendering", () => {
  const primitive = () => ({});
  return { layerDashed: primitive, layerFill: primitive, sdfCircle: primitive, sdfDiamond: primitive,
    sdfRectangle: primitive, sdfSquare: primitive, sdfTriangle: primitive };
});

const { SigmaGraphRenderer } = await import("./sigmaRenderer");

const NODES: RenderNode[] = [
  { id: "project:apollo", label: "apollo", size: 6, shape: "square", faded: false },
  { id: "note:n1", label: "n1", size: 4, shape: "circle", faded: false },
];
const EDGES: RenderEdge[] = [{ source: 0, target: 1, pending: false }];
const COLORS: RendererColors = { nodes: ["#112233", "#445566"], edge: "#777777", label: "#ffffff" };

describe("SigmaGraphRenderer", () => {
  it("indexes the loaded nodes at once: an attribute-only update right after load does not throw", () => {
    const renderer = new SigmaGraphRenderer({} as HTMLElement, { nodeClick: vi.fn(), stageClick: vi.fn(), contextLost: vi.fn(), contextRestored: vi.fn() });
    renderer.load(NODES, EDGES, new Float32Array([0, 0, 1, 1]), COLORS);
    expect(() => renderer.setVisible(new Set([0]))).not.toThrow();
    expect(() => renderer.setColors(COLORS)).not.toThrow();
    // A second load (another graph) is indexed as well.
    renderer.load(NODES.slice(0, 1), [], new Float32Array([0, 0]), COLORS);
    expect(() => renderer.setColors(COLORS)).not.toThrow();
  });
});
