import { action, actionBound, computed, computedStruct, makeObservable, observable, observableRef, reaction, type IReactionDisposer } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import { ResourceStore } from "@/shared/lib";
import { fetchGraph } from "../api/graphApi";
import { buildModel, MAX_DEPTH, searchNodes, visibleNodes, type GraphModel, type ModelNode } from "./graphModel";
import { dateProblems, EMPTY_QUERY, serverKey, type DateProblem, type GraphQuery } from "./query";
import type { GraphData } from "./types";

/** Server filters (kinds, dates) are fetched this long after the last change. */
export const REFETCH_DEBOUNCE_MS = 300;
/** The search text is written into the URL this long after the last keystroke. */
export const SEARCH_URL_DEBOUNCE_MS = 300;
/** The server asks for a reason before an audited admin read (access.require_reason). */
export const ACCESS_REASON_REQUIRED = "access_reason_required";

export function needsReason(error: unknown): boolean {
  return error instanceof ApiError && error.status === 400 && error.code === ACCESS_REASON_REQUIRED;
}

/** `failed`: the worker could not run (see `failedWithPositions`). */
export type LayoutStatus = "idle" | "running" | "stable" | "frozen" | "failed";
/** `unavailable`: the renderer could not start; `lost`: the WebGL context was lost and not (yet) restored. */
export type RendererStatus = "pending" | "ready" | "unavailable" | "lost";

/** What the mounted canvas offers the controls. */
export interface GraphViewHandle {
  freeze(): void;
  resume(): void;
  fit(): void;
  toPng(): Promise<Blob>;
}

export interface GraphStoreOptions {
  /** Scope sent when the query has none (member page: `me`). */
  defaultScope: string;
  /** Node kinds the scope offers (the kind checkboxes); other kinds are never sent. */
  kinds: readonly string[];
  /**
   * A scope whose read must be confirmed first (an admin opening another
   * user's graph writes a row into that user's access log): it is not
   * requested until `confirmScope()`.
   */
  needsConfirmation?: (scope: string) => boolean;
}

/** A short-lived message about a change the store made on its own. */
export type GraphNotice = "projectCleared" | null;

/**
 * One graph view: the fetched graph, the filters (in the URL), the selection
 * and the layout and renderer status. The graph data is held by reference
 * (ResourceStore keeps `observableRef`) and the model derived from it is a
 * plain object, never a deep observable: 5,000 nodes stay cheap.
 *
 * Server filters (scope, kinds, since, until) refetch, debounced; each request
 * cancels the one before it. Visual filters (project, depth) recompute what is
 * shown; the search only changes the highlight.
 */
export class GraphStore {
  query: GraphQuery;
  readonly graph: ResourceStore<GraphData>;
  readonly options: GraphStoreOptions;
  selected: number | null = null;
  communities: Int32Array | null = null;
  communityCount = 0;
  communityColoring = false;
  layout: LayoutStatus = "idle";
  /** The worker failed after it had sent positions (the graph shows its last layout). */
  failedWithPositions = false;
  /** Milliseconds from the start of the layout to its first drawing. */
  firstLayoutMs: number | null = null;
  renderer: RendererStatus = "pending";
  /** Incremented by "draw again": the canvas rebuilds its renderer. */
  redrawSeq = 0;
  /** The accessible list view instead of the canvas (also the phone layout). */
  listView = false;
  /** On a phone: draw the graph anyway. */
  graphOnPhone = false;
  /** The access reason for admin scopes (sent encoded); kept for the scope it was given for only. */
  reason = "";
  /** Scope of the request behind `graph` (the answer shown once it is ready). */
  loadedScope = "";
  /** The scope the admin confirmed reading (see `needsConfirmation`). */
  confirmedScope = "";
  notice: GraphNotice = null;
  /** A camera move the canvas performs: a counter, so the same node can be focused twice. */
  focusRequest: { index: number; seq: number } | null = null;
  /** The mounted canvas, while there is one (not observable: an object with methods). */
  view: GraphViewHandle | null = null;
  #loadedKey = "";
  #debounce: ReturnType<typeof setTimeout> | undefined;
  #searchTimer: ReturnType<typeof setTimeout> | undefined;
  readonly #release: IReactionDisposer;

  constructor(api: ApiClient, query: GraphQuery, options: GraphStoreOptions) {
    this.options = options;
    this.query = this.#allowed({ ...EMPTY_QUERY, ...query });
    this.graph = new ResourceStore((signal) => {
      const current = this.query;
      return fetchGraph(api, {
        scope: this.scope, kinds: current.kinds, since: current.since, until: current.until,
        reason: this.reason || undefined, signal,
      });
    });
    makeObservable<GraphStore, "resetView">(this, {
      query: observableRef, selected: observable, communities: observableRef, communityCount: observable,
      communityColoring: observable, layout: observable, failedWithPositions: observable, firstLayoutMs: observable,
      renderer: observable, redrawSeq: observable, listView: observable, graphOnPhone: observable, reason: observable,
      loadedScope: observable, confirmedScope: observable, notice: observable, focusRequest: observableRef, view: false,
      scope: computed, held: computed, dateErrors: computedStruct, rangeError: computed, model: computed,
      visualFilter: computedStruct, visible: computed, matches: computed,
      selectedNode: computed, reasonRequired: computed,
      load: actionBound, syncFrom: actionBound, toggleKind: actionBound, setKinds: actionBound, setSince: actionBound,
      setUntil: actionBound, setProject: actionBound, setSearch: actionBound, setDepth: actionBound, setScope: actionBound,
      confirmScope: actionBound, select: actionBound, focus: actionBound, toggleFreeze: actionBound,
      attachView: actionBound, setCommunities: actionBound, setCommunityColoring: actionBound, setLayout: actionBound,
      setRenderer: actionBound, redraw: actionBound, setListView: actionBound, setGraphOnPhone: actionBound,
      dismissNotice: actionBound, readWithReason: actionBound, resetView: action, dispose: actionBound,
    });
    // A scope stops being held without a user action (the session's principal arrives and the
    // URL's user is the admin themself): read it now; a read already started is not repeated.
    this.#release = reaction(() => this.held, (held) => {
      if (!held && this.#loadedKey !== serverKey(this.query)) void this.load();
    });
  }

  /** The scope of the request. */
  get scope(): string {
    return this.query.scope || this.options.defaultScope;
  }

  /** The scope must be confirmed before it is read; nothing has been requested for it. */
  get held(): boolean {
    return (this.options.needsConfirmation?.(this.scope) ?? false) && this.confirmedScope !== this.scope;
  }

  /** Day filters that cannot be sent (an impossible day, an inverted range): shown at the field, never requested. */
  get dateErrors(): { since: DateProblem; until: DateProblem } {
    return dateProblems(this.query.since, this.query.until);
  }

  get rangeError(): boolean {
    const errors = this.dateErrors;
    return errors.since !== null || errors.until !== null;
  }

  /** The graph prepared for drawing; recomputed only when a new answer arrives. */
  get model(): GraphModel | null {
    const data = this.graph.value;
    return data ? buildModel(data) : null;
  }

  /** Only what decides visibility: typing in the search does not change it. */
  get visualFilter(): { project: string; focus: { index: number; depth: number } | null } {
    const { project, depth } = this.query;
    return { project, focus: this.selected !== null && depth > 0 ? { index: this.selected, depth } : null };
  }

  /** Node indices the visual filters keep. */
  get visible(): Set<number> | null {
    const model = this.model;
    return model ? visibleNodes(model, this.visualFilter) : null;
  }

  /** Search hits among the visible nodes. */
  get matches(): ModelNode[] {
    const model = this.model;
    return model ? searchNodes(model, this.query.q, this.visible ?? undefined) : [];
  }

  get selectedNode(): ModelNode | null {
    return this.selected === null ? null : this.model?.nodes[this.selected] ?? null;
  }

  get reasonRequired(): boolean {
    return this.graph.view === "error" && needsReason(this.graph.error);
  }

  load(): Promise<void> {
    clearTimeout(this.#debounce);
    this.#debounce = undefined;
    if (this.held || this.rangeError) {
      // Nothing is read for a scope not yet confirmed, nor for an inverted range.
      this.graph.dispose();
      return Promise.resolve();
    }
    this.#loadedKey = serverKey(this.query);
    this.loadedScope = this.scope;
    this.resetView();
    return this.graph.load();
  }

  /** The URL changed (back, forward, a link): take its filters; refetch only for server ones. */
  syncFrom(query: GraphQuery): void {
    const next = this.#allowed({ ...EMPTY_QUERY, ...query });
    if (JSON.stringify(next) === JSON.stringify(this.query)) return;
    const scopeChanged = next.scope !== this.query.scope;
    if (scopeChanged) this.#forgetScopeGrants();
    this.query = next;
    this.#afterChange(scopeChanged);
  }

  toggleKind(kind: string): void {
    const all = this.options.kinds;
    const current = this.query.kinds.length === 0 ? [...all] : this.query.kinds;
    const next = current.includes(kind) ? current.filter((item) => item !== kind) : [...current, kind];
    if (next.length === 0) return;
    this.setKinds(all.every((item) => next.includes(item)) ? [] : all.filter((item) => next.includes(item)));
  }

  setKinds(kinds: string[]): void {
    this.query = this.#allowed({ ...this.query, kinds });
    this.#afterChange();
  }

  setSince(since: string): void {
    this.query = { ...this.query, since };
    this.#afterChange();
  }

  setUntil(until: string): void {
    this.query = { ...this.query, until };
    this.#afterChange();
  }

  /** Admin scope switch; a new scope never reuses the reason given for another one. */
  setScope(scope: string): void {
    if (scope === this.query.scope) return;
    this.query = { ...this.query, scope };
    this.#forgetScopeGrants();
    this.#afterChange(true);
  }

  /** The admin chose to read the held scope (the audit notice was shown first). */
  confirmScope(): Promise<void> {
    this.confirmedScope = this.scope;
    return this.load();
  }

  setProject(project: string): void {
    this.query = { ...this.query, project };
    this.notice = null;
  }

  /**
   * Visual only: the highlight follows at once; `onSettled` (the URL write)
   * runs once typing pauses.
   */
  setSearch(q: string, onSettled?: () => void): void {
    this.query = { ...this.query, q };
    clearTimeout(this.#searchTimer);
    this.#searchTimer = onSettled ? setTimeout(onSettled, SEARCH_URL_DEBOUNCE_MS) : undefined;
  }

  setDepth(depth: number): void {
    this.query = { ...this.query, depth: Math.max(0, Math.min(MAX_DEPTH, Math.trunc(depth))) };
  }

  select(index: number | null): void {
    this.selected = index !== null && this.model?.nodes[index] ? index : null;
  }

  /**
   * Selects a node and moves the camera to it (search hit, list pick,
   * relation in the panel). A node hidden by the project filter clears the
   * filter, with a notice, so the camera never moves to an invisible node.
   */
  focus(index: number): void {
    const model = this.model;
    if (!model?.nodes[index]) return;
    if (this.query.project && !visibleNodes(model, { project: this.query.project, focus: null }).has(index)) {
      this.query = { ...this.query, project: "" };
      this.notice = "projectCleared";
    }
    this.select(index);
    this.focusRequest = { index, seq: (this.focusRequest?.seq ?? 0) + 1 };
  }

  dismissNotice(): void {
    this.notice = null;
  }

  /** Freezes a running layout, resumes a frozen or finished one; nothing to do once the worker failed. */
  toggleFreeze(): void {
    if (this.layout === "failed") return;
    if (this.layout === "running") this.view?.freeze();
    else this.view?.resume();
  }

  attachView(view: GraphViewHandle | null): void {
    this.view = view;
  }

  setCommunities(communities: Int32Array, count: number): void {
    this.communities = communities;
    this.communityCount = count;
  }

  setCommunityColoring(on: boolean): void {
    this.communityColoring = on;
  }

  setLayout(status: LayoutStatus, firstLayoutMs?: number): void {
    if (status === "failed") this.failedWithPositions = this.firstLayoutMs !== null;
    this.layout = status;
    if (firstLayoutMs !== undefined && this.firstLayoutMs === null) this.firstLayoutMs = firstLayoutMs;
  }

  setRenderer(status: RendererStatus): void {
    this.renderer = status;
  }

  /** "Draw again" after a lost context or a failed start. */
  redraw(): void {
    this.renderer = "pending";
    this.redrawSeq += 1;
  }

  setListView(on: boolean): void {
    this.listView = on;
  }

  setGraphOnPhone(on: boolean): void {
    this.graphOnPhone = on;
  }

  /** Reads again with the reason the admin gave. */
  readWithReason(reason: string): Promise<void> {
    this.reason = reason;
    return this.load();
  }

  dispose(): void {
    this.#release();
    clearTimeout(this.#debounce);
    this.#debounce = undefined;
    clearTimeout(this.#searchTimer);
    this.#searchTimer = undefined;
    this.graph.dispose();
  }

  /** A new answer: selection, communities, layout and renderer state belong to the old one. */
  private resetView(): void {
    this.selected = null;
    this.focusRequest = null;
    this.communities = null;
    this.communityCount = 0;
    this.layout = "idle";
    this.failedWithPositions = false;
    this.firstLayoutMs = null;
    this.renderer = "pending";
    this.notice = null;
  }

  /** A new scope never reuses the reason or the confirmation given for another one (also on back and forward). */
  #forgetScopeGrants(): void {
    this.reason = "";
    this.confirmedScope = "";
  }

  /** Kinds the scope does not offer are dropped (never sent); all offered kinds is the default, `[]`. */
  #allowed(query: GraphQuery): GraphQuery {
    const kinds = query.kinds.filter((kind) => this.options.kinds.includes(kind));
    return { ...query, kinds: kinds.length === this.options.kinds.length ? [] : kinds };
  }

  /**
   * A new scope is read at once (its answer must never sit next to another
   * scope's notices), other server filters after the debounce.
   */
  #afterChange(scopeChanged = false): void {
    clearTimeout(this.#debounce);
    this.#debounce = undefined;
    if (this.held || this.rangeError) {
      this.graph.dispose();
      return;
    }
    if (serverKey(this.query) === this.#loadedKey) return;
    if (scopeChanged) void this.load();
    else this.#debounce = setTimeout(() => void this.load(), REFETCH_DEBOUNCE_MS);
  }
}
