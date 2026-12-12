import type { GraphServices } from "../lib/services";
import type { CameraMotion, GraphRenderer, RendererColors, RendererEvents, RenderEdge, RenderNode } from "../renderer/types";
import type { LayoutClient, LayoutListener } from "../worker/layoutClient";

/** Test-only fixtures and doubles of the graph widget (jsdom has neither WebGL nor workers). */

/** A small answer: two projects, a supersedes chain, a pending relation, a tag and an unknown kind. */
export const SAMPLE = {
  nodes: [
    { id: "project:apollo", kind: "project", label: "Apollo", weight: 0 },
    { id: "d1", kind: "decision", label: "Use sigma", project: "apollo", ts: "2026-12-01T10:00:00Z", weight: 2 },
    { id: "d0", kind: "decision", label: "Use cytoscape", project: "apollo", weight: 1 },
    { id: "n1", kind: "note", label: "Benchmark notes", project: "apollo", weight: 0 },
    { id: "n2", kind: "note", label: "Élan vital", project: "borealis", weight: 0 },
    { id: "tag:perf", kind: "tag", label: "perf", weight: 0 },
    { id: "x1", kind: "comet", label: "Unknown kind", weight: 0 },
  ],
  edges: [
    { from: "d1", to: "d0", type: "supersedes", status: "accepted" },
    { from: "n1", to: "d1", type: "evidences", status: "pending" },
    { from: "d1", to: "project:apollo", type: "in_project", status: "accepted" },
    { from: "n1", to: "tag:perf", type: "tagged", status: "accepted" },
    { from: "n2", to: "missing", type: "links", status: "accepted" },
  ],
  truncated: false,
  stats: { nodes: 7, edges: 5, total_nodes: 7, cut_edges: 0, unavailable_kinds: [] },
};

/** Test-only: a renderer that records what the widget asks of it. */
export class FakeRenderer implements GraphRenderer {
  readonly calls: string[] = [];
  nodes: readonly RenderNode[] = [];
  edges: readonly RenderEdge[] = [];
  colors: RendererColors | null = null;
  visible: ReadonlySet<number> | null = null;
  selected: number | null = null;
  matches: ReadonlySet<number> = new Set();
  focused: number[] = [];
  /** The motion of every camera move (focus and fit). */
  motions: CameraMotion[] = [];
  /** Calls of setVisible / setHighlight (the widget must not call them on every keystroke). */
  visibleCalls = 0;
  highlightCalls = 0;
  disposed = false;
  readonly events: RendererEvents;

  constructor(events: RendererEvents) {
    this.events = events;
  }

  load(nodes: readonly RenderNode[], edges: readonly RenderEdge[], _positions: Float32Array, colors: RendererColors): void {
    this.calls.push("load");
    this.nodes = nodes;
    this.edges = edges;
    this.colors = colors;
  }

  setPositions(): void {
    this.calls.push("setPositions");
  }

  setColors(colors: RendererColors): void {
    this.calls.push("setColors");
    this.colors = colors;
  }

  setVisible(visible: ReadonlySet<number> | null): void {
    this.visibleCalls += 1;
    this.visible = visible;
  }

  setHighlight(selected: number | null, matches: ReadonlySet<number>): void {
    this.highlightCalls += 1;
    this.selected = selected;
    this.matches = matches;
  }

  focus(index: number, motion: CameraMotion): void {
    this.focused.push(index);
    this.motions.push(motion);
  }

  fit(motion: CameraMotion): void {
    this.calls.push("fit");
    this.motions.push(motion);
  }

  toPng(): Promise<Blob> {
    this.calls.push("toPng");
    return Promise.resolve(new Blob(["png"], { type: "image/png" }));
  }

  dispose(): void {
    this.disposed = true;
  }
}

/** Test-only: a layout client the test drives by hand. */
export class FakeLayout implements LayoutClient {
  listener: LayoutListener | null = null;
  count = 0;
  readonly calls: string[] = [];
  disposed = false;

  start(count: number, _edges: Uint32Array, listener: LayoutListener): void {
    this.count = count;
    this.listener = listener;
    this.calls.push("start");
  }

  freeze(): void {
    this.calls.push("freeze");
    this.listener?.frozen(0);
  }

  resume(): void {
    this.calls.push("resume");
  }

  dispose(): void {
    this.disposed = true;
  }

  /** Delivers the first positions (and, if asked, the stable state). */
  emit(stable = false): void {
    this.listener?.positions(new Float32Array(this.count * 2), { iterations: 60, first: true, stable, elapsedMs: 12 });
  }
}

/** Test-only: services with fakes; every renderer and layout created is kept. */
export function fakeServices(options: { webgl?: boolean; rendererFails?: boolean; reducedMotion?: boolean } = {}) {
  const renderers: FakeRenderer[] = [];
  const layouts: FakeLayout[] = [];
  const services: GraphServices = {
    webgl: () => options.webgl ?? true,
    reducedMotion: () => options.reducedMotion ?? false,
    createLayout: () => {
      const layout = new FakeLayout();
      layouts.push(layout);
      return layout;
    },
    loadRenderer: () => options.rendererFails
      ? Promise.reject(new Error("no renderer"))
      : Promise.resolve(async (_container: HTMLElement, events: RendererEvents) => {
        const renderer = new FakeRenderer(events);
        renderers.push(renderer);
        return renderer;
      }),
  };
  return { services, renderers, layouts };
}
