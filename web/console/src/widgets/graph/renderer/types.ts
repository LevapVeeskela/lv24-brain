import type { NodeShape } from "../lib/kinds";

/** One node as the renderer draws it; indices are the model's node indices. */
export interface RenderNode {
  id: string;
  label: string;
  size: number;
  shape: NodeShape;
  /** Superseded records are drawn faded. */
  faded: boolean;
}

export interface RenderEdge {
  source: number;
  target: number;
  /** Pending relations are drawn dashed and dimmed. */
  pending: boolean;
}

export interface RendererColors {
  /** Per node, in model order. */
  nodes: readonly string[];
  edge: string;
  label: string;
}

/** `animate: false` when the user asked for reduced motion. */
export interface CameraMotion {
  animate: boolean;
}

export interface RendererEvents {
  nodeClick(index: number): void;
  stageClick(): void;
  /** The WebGL context was lost (the browser may restore it). */
  contextLost(): void;
  /** The renderer rebuilt itself on a restored context. */
  contextRestored(): void;
}

/**
 * The renderer behind a small interface: the widget never touches the
 * library, and tests run with a fake (jsdom has no WebGL).
 */
export interface GraphRenderer {
  load(nodes: readonly RenderNode[], edges: readonly RenderEdge[], positions: Float32Array, colors: RendererColors): void;
  setPositions(positions: Float32Array): void;
  setColors(colors: RendererColors): void;
  /** Nodes to show (an edge shows when both ends do); `null`: all. */
  setVisible(visible: ReadonlySet<number> | null): void;
  /** The selection and the search hits are highlighted. */
  setHighlight(selected: number | null, matches: ReadonlySet<number>): void;
  /** Moves the camera to a node. */
  focus(index: number, motion: CameraMotion): void;
  /** Shows the whole graph. */
  fit(motion: CameraMotion): void;
  /** The current view as a PNG on the given background. */
  toPng(background: string): Promise<Blob>;
  /** Frees the WebGL context and every listener. */
  dispose(): void;
}

export type RendererFactory = (container: HTMLElement, events: RendererEvents) => Promise<GraphRenderer>;
