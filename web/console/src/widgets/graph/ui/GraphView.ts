import { autorun, reaction, type IReactionDisposer } from "mobx";
import { cssColorResolver, nodeColors, type ColorResolver } from "../lib/colors";
import { kindMeta } from "../lib/kinds";
import type { GraphServices } from "../lib/services";
import type { GraphModel } from "../model/graphModel";
import type { GraphStore, GraphViewHandle } from "../model/GraphStore";
import type { GraphRenderer, RendererColors } from "../renderer/types";
import type { LayoutClient } from "../worker/layoutClient";
import { initialPositions } from "../worker/positions";

/**
 * Draws one model on one container: starts the layout worker and the
 * renderer, feeds positions, colours, visibility and highlights from the
 * store, and tears everything down in `dispose()` (worker terminated, WebGL
 * context freed). Not a React component: the canvas component owns one per
 * model and calls `dispose()` on unmount.
 */
export class GraphView implements GraphViewHandle {
  readonly #store: GraphStore;
  readonly #model: GraphModel;
  readonly #container: HTMLElement;
  readonly #services: GraphServices;
  #layout: LayoutClient | null = null;
  #renderer: GraphRenderer | null = null;
  #positions: Float32Array | null = null;
  #loaded = false;
  #disposed = false;
  #resolve: ColorResolver;
  readonly #disposers: IReactionDisposer[] = [];
  /** Reactions that feed the current renderer (dropped when it is rebuilt). */
  readonly #connections: IReactionDisposer[] = [];
  #themeObserver: MutationObserver | null = null;
  #schemeQuery: MediaQueryList | null = null;
  readonly #onScheme = () => this.#rereadColors();
  #rendererSeq = 0;

  constructor(store: GraphStore, model: GraphModel, container: HTMLElement, services: GraphServices) {
    this.#store = store;
    this.#model = model;
    this.#container = container;
    this.#services = services;
    this.#resolve = cssColorResolver(container);
  }

  start(): void {
    const model = this.#model;
    const store = this.#store;
    const edges = new Uint32Array(model.edges.length * 2);
    model.edges.forEach((edge, index) => {
      edges[2 * index] = edge.source;
      edges[2 * index + 1] = edge.target;
    });
    const layout = this.#services.createLayout();
    this.#layout = layout;
    store.setLayout("running");
    layout.start(model.nodes.length, edges, {
      communities: (communities, count) => store.setCommunities(communities, count),
      positions: (positions, info) => {
        this.#positions = positions;
        if (info.first) store.setLayout("running", info.elapsedMs);
        if (info.stable) store.setLayout("stable");
        this.#draw();
      },
      frozen: () => store.setLayout("frozen"),
      failed: () => {
        // Without a worker the nodes keep their start positions: still a usable, drawn graph.
        if (!this.#positions) this.#positions = initialPositions(model.nodes.length);
        store.setLayout("failed");
        this.#draw();
      },
    });
    void this.#createRenderer();
    this.#observeTheme();
    // "Draw again": a new renderer on the same container; the layout keeps running.
    this.#disposers.push(reaction(() => store.redrawSeq, () => this.#rebuildRenderer()));
  }

  freeze(): void {
    this.#layout?.freeze();
  }

  resume(): void {
    this.#layout?.resume();
    this.#store.setLayout("running");
  }

  fit(): void {
    this.#renderer?.fit(this.#motion());
  }

  toPng(): Promise<Blob> {
    if (!this.#renderer || !this.#loaded) return Promise.reject(new Error("graph not drawn yet"));
    return this.#renderer.toPng(this.#resolve("--canvas"));
  }

  dispose(): void {
    this.#disposed = true;
    for (const dispose of this.#disposers.splice(0)) dispose();
    for (const dispose of this.#connections.splice(0)) dispose();
    this.#themeObserver?.disconnect();
    this.#themeObserver = null;
    this.#schemeQuery?.removeEventListener("change", this.#onScheme);
    this.#schemeQuery = null;
    this.#layout?.dispose();
    this.#layout = null;
    this.#renderer?.dispose();
    this.#renderer = null;
    if (this.#store.view === this) this.#store.attachView(null);
  }

  async #createRenderer(): Promise<void> {
    const seq = ++this.#rendererSeq;
    const current = () => !this.#disposed && seq === this.#rendererSeq;
    try {
      const factory = await this.#services.loadRenderer();
      if (!current()) return;
      const renderer = await factory(this.#container, {
        nodeClick: (index) => this.#store.select(index),
        stageClick: () => this.#store.select(null),
        contextLost: () => this.#store.setRenderer("lost"),
        contextRestored: () => this.#store.setRenderer("ready"),
      });
      if (!current()) {
        renderer.dispose();
        return;
      }
      this.#renderer = renderer;
      this.#store.attachView(this);
      this.#store.setRenderer("ready");
      this.#draw();
    } catch {
      if (current()) this.#store.setRenderer("unavailable");
    }
  }

  #rebuildRenderer(): void {
    for (const dispose of this.#connections.splice(0)) dispose();
    this.#renderer?.dispose();
    this.#renderer = null;
    this.#loaded = false;
    void this.#createRenderer();
  }

  /** First positions and a renderer: load once, then only move nodes. */
  #draw(): void {
    const renderer = this.#renderer;
    const positions = this.#positions;
    if (!renderer || !positions || this.#disposed) return;
    if (this.#loaded) {
      renderer.setPositions(positions);
      return;
    }
    const nodes = this.#model.nodes.map((node) => ({
      id: node.id, label: node.label, size: node.size, shape: kindMeta(node.kind).shape, faded: node.superseded,
    }));
    const edges = this.#model.edges.map((edge) => ({ source: edge.source, target: edge.target, pending: edge.pending }));
    renderer.load(nodes, edges, positions, this.#colors());
    this.#loaded = true;
    this.#connect(renderer);
  }

  /** From now on the renderer follows the store; the renderer skips updates that change nothing. */
  #connect(renderer: GraphRenderer): void {
    const store = this.#store;
    this.#connections.push(
      autorun(() => renderer.setVisible(store.visible)),
      autorun(() => renderer.setHighlight(store.selected, new Set(store.query.q ? store.matches.map((node) => node.index) : []))),
      reaction(() => [store.communityColoring, store.communities] as const, () => renderer.setColors(this.#colors())),
      reaction(() => store.focusRequest, (request) => {
        if (request) renderer.focus(request.index, this.#motion());
      }),
    );
  }

  #motion(): { animate: boolean } {
    return { animate: !this.#services.reducedMotion() };
  }

  #colors(): RendererColors {
    const communities = this.#store.communityColoring ? this.#store.communities : null;
    return {
      nodes: nodeColors(this.#model, this.#resolve, communities),
      edge: this.#resolve("--border-strong"),
      label: this.#resolve("--text"),
    };
  }

  /**
   * A theme switch re-reads the colours (the tokens change, the canvas does
   * not): the manual switch (`data-theme`) and, for the system theme, the
   * operating system's light or dark setting.
   */
  #observeTheme(): void {
    if (typeof MutationObserver !== "undefined") {
      this.#themeObserver = new MutationObserver(() => this.#rereadColors());
      this.#themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    }
    if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
      this.#schemeQuery = window.matchMedia("(prefers-color-scheme: dark)");
      this.#schemeQuery.addEventListener("change", this.#onScheme);
    }
  }

  #rereadColors(): void {
    this.#resolve = cssColorResolver(this.#container);
    if (this.#loaded) this.#renderer?.setColors(this.#colors());
  }
}
