import { MultiDirectedGraph } from "graphology";
import Sigma, { DEFAULT_CAMERA_STATE, DEFAULT_STYLES } from "sigma";
import type { CameraState } from "sigma/types";
import { layerDashed, layerFill, sdfCircle, sdfDiamond, sdfRectangle, sdfSquare, sdfTriangle } from "sigma/rendering";
import type { NodeShape } from "../lib/kinds";
import type { CameraMotion, GraphRenderer, RenderEdge, RendererColors, RendererEvents, RenderNode } from "./types";

/** Dash pattern of pending relations in pixels; accepted ones are solid. */
const PENDING_DASH = 4;
const PENDING_GAP = 3;
const EDGE_OPACITY = 0.55;
const PENDING_OPACITY = 0.3;
const FADED_OPACITY = 0.35;
const FOCUS_RATIO = 0.25;
const CAMERA_MS = 400;
/**
 * Above this many edges, edges and labels are hidden while the camera moves
 * (they are drawn again when it stops): panning a dense graph stays smooth on
 * weaker GPUs.
 */
export const HIDE_ON_MOVE_EDGES = 4000;
const SHAPE_NAMES: Readonly<Record<NodeShape, string>> = {
  circle: "circle", square: "square", diamond: "diamond", triangle: "triangle", bar: "rectangle",
};
const VISIBLE = "visible";
const HIDDEN = "hidden";

/**
 * The sigma.js 4 (WebGL2) adapter. Every visual state lives in graphology
 * attributes read by declarative styles, so a filter or a highlight is one
 * batched attribute update (one graph event, one refresh), never a rebuild;
 * an update that changes nothing is skipped.
 *
 * A lost WebGL context is restored by sigma itself when the browser allows
 * it (sigma asks for that); the widget shows the lost state meanwhile.
 *
 * CSP notes: sigma sets element styles through the CSSOM only, except its
 * "shared gestures" hint, which injects a <style>; `gestureTarget: "graph"`
 * never creates it.
 */
export class SigmaGraphRenderer implements GraphRenderer {
  readonly #graph = new MultiDirectedGraph();
  readonly #sigma: Sigma;
  readonly #events: RendererEvents;
  #ids: string[] = [];
  readonly #indexOf = new Map<string, number>();
  #edgeKeys: string[] = [];
  #edges: readonly RenderEdge[] = [];
  #highlighted = new Set<string>();
  /** Visibility per node index as last applied; `null`: all shown. */
  #shown: Uint8Array | null = null;

  constructor(container: HTMLElement, events: RendererEvents) {
    this.#events = events;
    this.#sigma = new Sigma(this.#graph, container, {
      settings: {
        gestureTarget: "graph",
        renderEdgeLabels: false,
        enableEdgeEvents: false,
        labelRenderedSizeThreshold: 9,
      },
      primitives: {
        nodes: { shapes: [sdfCircle(), sdfSquare(), sdfDiamond(), sdfTriangle(), sdfRectangle({ aspectRatio: 2 })], layers: [layerFill()] },
        edges: {
          layers: [layerDashed({ dashSize: { attribute: "dash", default: 1 }, gapSize: { attribute: "gap", default: 0 } })],
        },
      },
      styles: {
        nodes: [
          DEFAULT_STYLES.nodes,
          {
            shape: { attribute: "shape", defaultValue: "circle" },
            opacity: { attribute: "opacity", defaultValue: 1 },
            visibility: { attribute: "visibility", defaultValue: "visible" },
            labelColor: { attribute: "labelColor", defaultValue: "#ffffff" },
          },
          {
            whenState: "isHighlighted",
            then: { labelVisibility: "visible", depth: "topNodes", size: (attributes) => Number(attributes.size ?? 4) * 1.6, opacity: 1 },
          },
        ],
        edges: [
          DEFAULT_STYLES.edges,
          {
            color: { attribute: "color", defaultValue: "#888888" },
            opacity: { attribute: "opacity", defaultValue: EDGE_OPACITY },
            visibility: { attribute: "visibility", defaultValue: "visible" },
            size: 1,
          },
        ],
      },
    });
    this.#sigma.on("clickNode", ({ node }) => {
      const index = this.#indexOf.get(node);
      if (index !== undefined) this.#events.nodeClick(index);
    });
    this.#sigma.on("clickStage", () => this.#events.stageClick());
    // sigma prevents the default of webglcontextlost (so the browser may restore) and rebuilds on restore.
    this.#sigma.on("webglContextLost", () => this.#events.contextLost());
    this.#sigma.on("webglContextRestored", () => this.#events.contextRestored());
  }

  load(nodes: readonly RenderNode[], edges: readonly RenderEdge[], positions: Float32Array, colors: RendererColors): void {
    const graph = this.#graph;
    graph.clear();
    this.#edges = edges;
    this.#ids = nodes.map((node) => node.id);
    this.#indexOf.clear();
    this.#ids.forEach((id, index) => this.#indexOf.set(id, index));
    this.#highlighted.clear();
    this.#shown = null;
    const dense = edges.length > HIDE_ON_MOVE_EDGES;
    this.#sigma.setSettings({ hideEdgesOnMove: dense, hideLabelsOnMove: dense });
    nodes.forEach((node, index) => {
      graph.addNode(node.id, {
        x: positions[2 * index] ?? 0,
        y: positions[2 * index + 1] ?? 0,
        size: node.size,
        label: node.label,
        shape: SHAPE_NAMES[node.shape],
        color: colors.nodes[index] ?? "#888888",
        labelColor: colors.label,
        opacity: node.faded ? FADED_OPACITY : 1,
      });
    });
    this.#edgeKeys = edges.map((edge) => {
      const source = this.#ids[edge.source] ?? "";
      const target = this.#ids[edge.target] ?? "";
      return graph.addEdge(source, target, {
        color: colors.edge,
        opacity: edge.pending ? PENDING_OPACITY : EDGE_OPACITY,
        dash: edge.pending ? PENDING_DASH : 1,
        gap: edge.pending ? PENDING_GAP : 0,
      });
    });
    // Index the new nodes now. Sigma does it on its next scheduled frame, and an
    // attribute-only update before that (setVisible, setColors: they skip
    // re-indexing) throws "node can't be repaint" (found by the e2e suite).
    this.#sigma.refresh();
    this.fit({ animate: false });
  }

  setPositions(positions: Float32Array): void {
    this.#graph.updateEachNodeAttributes((node, attributes) => {
      const index = this.#indexOf.get(node) ?? -1;
      return { ...attributes, x: positions[2 * index] ?? attributes.x, y: positions[2 * index + 1] ?? attributes.y };
    });
  }

  setColors(colors: RendererColors): void {
    this.#graph.updateEachNodeAttributes((node, attributes) => {
      const index = this.#indexOf.get(node) ?? -1;
      return { ...attributes, color: colors.nodes[index] ?? "#888888", labelColor: colors.label };
    }, { attributes: ["color", "labelColor"] });
    this.#graph.updateEachEdgeAttributes((_edge, attributes) => ({ ...attributes, color: colors.edge }), { attributes: ["color"] });
  }

  setVisible(visible: ReadonlySet<number> | null): void {
    const next = visible === null ? null : this.#mask(visible);
    if (sameMask(this.#shown, next)) return;
    this.#shown = next;
    const shown = (index: number) => next === null || next[index] === 1;
    this.#graph.updateEachNodeAttributes((node, attributes) => (
      { ...attributes, visibility: shown(this.#indexOf.get(node) ?? -1) ? VISIBLE : HIDDEN }
    ), { attributes: ["visibility"] });
    const edgeIndex = new Map(this.#edgeKeys.map((key, index) => [key, index]));
    this.#graph.updateEachEdgeAttributes((key, attributes) => {
      const edge = this.#edges[edgeIndex.get(key) ?? -1];
      return { ...attributes, visibility: edge && shown(edge.source) && shown(edge.target) ? VISIBLE : HIDDEN };
    }, { attributes: ["visibility"] });
  }

  setHighlight(selected: number | null, matches: ReadonlySet<number>): void {
    const next = new Set<string>();
    for (const index of matches) {
      const id = this.#ids[index];
      if (id !== undefined) next.add(id);
    }
    if (selected !== null) {
      const id = this.#ids[selected];
      if (id !== undefined) next.add(id);
    }
    const removed = [...this.#highlighted].filter((id) => !next.has(id) && this.#graph.hasNode(id));
    const added = [...next].filter((id) => !this.#highlighted.has(id));
    if (removed.length > 0) this.#sigma.setNodesState(removed, { isHighlighted: false });
    if (added.length > 0) this.#sigma.setNodesState(added, { isHighlighted: true });
    this.#highlighted = next;
  }

  focus(index: number, motion: CameraMotion): void {
    const id = this.#ids[index];
    const display = id === undefined ? undefined : this.#sigma.getNodeDisplayData(id);
    if (!display) return;
    const camera = this.#sigma.getCamera();
    this.#move({ x: display.x, y: display.y, ratio: Math.min(camera.getState().ratio, FOCUS_RATIO) }, motion);
  }

  fit(motion: CameraMotion): void {
    this.#move(DEFAULT_CAMERA_STATE, motion);
  }

  toPng(background: string): Promise<Blob> {
    // Draw in the same task as the render: the WebGL buffer is still intact there.
    this.#sigma.refresh();
    const stage = this.#sigma.getStageCanvas();
    const canvas = document.createElement("canvas");
    canvas.width = stage.width;
    canvas.height = stage.height;
    const context = canvas.getContext("2d");
    if (!context) return Promise.reject(new Error("no 2D canvas"));
    context.fillStyle = background;
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.drawImage(stage, 0, 0);
    return new Promise((resolve, reject) => {
      canvas.toBlob((blob) => (blob ? resolve(blob) : reject(new Error("PNG export failed"))), "image/png");
    });
  }

  dispose(): void {
    this.#sigma.removeAllListeners();
    this.#sigma.kill();
    this.#graph.clear();
    this.#indexOf.clear();
  }

  /** Reduced motion (the user's setting): the camera jumps instead of animating. */
  #move(state: Partial<CameraState>, motion: CameraMotion): void {
    const camera = this.#sigma.getCamera();
    if (motion.animate) void camera.animate(state, { duration: CAMERA_MS });
    else camera.setState(state);
  }

  #mask(visible: ReadonlySet<number>): Uint8Array {
    const mask = new Uint8Array(this.#ids.length);
    for (const index of visible) if (index >= 0 && index < mask.length) mask[index] = 1;
    return mask;
  }
}

function sameMask(a: Uint8Array | null, b: Uint8Array | null): boolean {
  if (a === null || b === null) return a === b;
  if (a.length !== b.length) return false;
  for (let index = 0; index < a.length; index += 1) if (a[index] !== b[index]) return false;
  return true;
}

/** The factory the widget loads lazily, so sigma is fetched only when a graph is drawn. */
export async function createSigmaRenderer(container: HTMLElement, events: RendererEvents): Promise<GraphRenderer> {
  return new SigmaGraphRenderer(container, events);
}
