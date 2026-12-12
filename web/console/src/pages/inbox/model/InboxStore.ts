import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore, toLoadError } from "@/shared/lib";
import { isSafeSegment, listProjects, type ProjectRef } from "@/entities/record";
import {
  MEMORY_RULE, dismissProposal, getMyProposal, listMyProposals, promoteProposal, promotionRefusalOf,
  type PromoteOptions, type PromotedRecord, type PromotionRefusal, type Proposal, type ProposalStatus,
} from "@/entities/proposal";

/** The state filter: waiting (pending and stale) is what needs a decision. */
export const STATE_FILTERS = ["waiting", "promoted", "dismissed", "all"] as const;
export type StateFilter = (typeof STATE_FILTERS)[number];

const STATUSES: Readonly<Record<StateFilter, readonly ProposalStatus[]>> = {
  waiting: ["pending", "stale"], promoted: ["promoted"], dismissed: ["dismissed"], all: [],
};

export const isStateFilter = (value: unknown): value is StateFilter =>
  typeof value === "string" && (STATE_FILTERS as readonly string[]).includes(value);

export interface InboxFilters {
  /** A project id; empty: the first project the caller can read (the server lists one project at a time). */
  project: string;
  state: StateFilter;
}

export const DEFAULT_FILTERS: InboxFilters = { project: "", state: "waiting" };

export type QueryFilters = { valid: true; filters: InboxFilters } | { valid: false };

/** Filters from the URL (`project`, `state`); an unsafe project or an unknown state make the address invalid. */
export function filtersFromQuery(params: URLSearchParams): QueryFilters {
  const project = params.get("project");
  const state = params.get("state");
  if (project !== null && !isSafeSegment(project)) return { valid: false };
  if (state !== null && !isStateFilter(state)) return { valid: false };
  return { valid: true, filters: { project: project ?? "", state: state ?? DEFAULT_FILTERS.state } };
}

export function queryFromFilters(filters: InboxFilters): Record<string, string> {
  const query: Record<string, string> = {};
  if (filters.project) query.project = filters.project;
  if (filters.state !== DEFAULT_FILTERS.state) query.state = filters.state;
  return query;
}

/**
 * What happened to an action on a row; shown on the row. A refusal keeps
 * the options it was sent with, so "Try again", "Promote anyway" and
 * "Create anyway" repeat the same choice (plus the flag they add).
 */
export type RowNotice =
  | { kind: "error"; error: unknown }
  | { kind: "refused"; refusal: PromotionRefusal; options: PromoteOptions };

/** The last action that took a row out of the list or created a record; the page shows it. */
export type PageEvent =
  /** `memory`: the proposal was an imported memory (the reason its record is unreviewed). */
  | { kind: "promoted"; record: PromotedRecord; title: string; already: boolean; recordMissing: boolean; memory: boolean }
  | { kind: "dismissed"; title: string }
  | { kind: "gone" };

/**
 * "visibility": the server refused the chosen visibility (403); the row is
 * unchanged and the page shows the refusal at the visibility choice.
 */
export type ActionOutcome = "left" | "stayed" | "visibility";

/** The server's refusal of a chosen visibility, for the promote dialog of that proposal. */
export interface VisibilityRefusal {
  id: string;
  message: string;
}

const isGone = (error: unknown) => error instanceof ApiError && error.status === 404;

/** The 403 code of a visibility wider than the caller may give; every other 403 (role, token, lost access) stays on the row. */
export const VISIBILITY_NOT_ALLOWED = "visibility_not_allowed";

const visibilityRefused = (error: unknown) =>
  error instanceof ApiError && error.status === 403 && error.code === VISIBILITY_NOT_ALLOWED;

/**
 * The caller's own proposals of one project (`user=me`), filtered by state,
 * with promote and dismiss, and the detail of one proposal on demand.
 * Promotion is one server call (S5 §5.4); the store only shows its answer.
 */
export class InboxStore {
  filters: InboxFilters;
  readonly projects: ResourceStore<ProjectRef[]>;
  readonly list: OffsetListStore<Proposal>;
  busy: Readonly<Record<string, true>> = {};
  notices: Readonly<Record<string, RowNotice>> = {};
  event: PageEvent | null = null;
  visibilityRefusal: VisibilityRefusal | null = null;
  /** The proposal whose detail is open, and its full read. */
  detailOf: Proposal | null = null;
  detail: ResourceStore<Proposal> | null = null;
  #api: ApiClient;

  constructor(api: ApiClient, filters: InboxFilters) {
    this.#api = api;
    this.filters = filters;
    this.projects = new ResourceStore((signal) => listProjects(api, signal));
    this.list = new OffsetListStore<Proposal>(({ limit, offset, signal }) => {
      const project = this.project;
      if (!project) return Promise.resolve({ items: [] });
      return listMyProposals(api, { project, statuses: STATUSES[this.filters.state], limit, offset, signal }).then((items) => ({ items }));
    }, { pageSize: PAGE_SIZE, keyOf: (proposal) => proposal.id });
    makeAutoObservable(this, { projects: false, list: false }, { autoBind: true });
  }

  /** The project the list reads: the one named, else the first readable one. */
  get project(): string {
    return this.filters.project || this.projects.value?.[0]?.id || "";
  }

  projectName(id: string): string {
    return this.projects.value?.find((project) => project.id === id)?.name ?? id;
  }

  /** Projects first (without one named, the list reads the first), then the list. */
  async load(): Promise<void> {
    await this.projects.load();
    await this.list.load();
  }

  setProject(project: string): Promise<void> {
    this.filters = { ...this.filters, project };
    return this.#reload();
  }

  setState(state: StateFilter): Promise<void> {
    this.filters = { ...this.filters, state };
    return this.#reload();
  }

  syncFrom(filters: InboxFilters): Promise<void> {
    if (filters.project === this.filters.project && filters.state === this.filters.state) return Promise.resolve();
    this.filters = filters;
    return this.#reload();
  }

  /** Opens the detail of a proposal: the row is shown at once, the full read follows. */
  openDetail(proposal: Proposal): void {
    this.detail?.dispose();
    this.detailOf = proposal;
    const store = new ResourceStore((signal) => getMyProposal(this.#api, proposal.projectId, proposal.id, signal));
    this.detail = store;
    void store.load();
  }

  closeDetail(): void {
    this.detail?.dispose();
    this.detail = null;
    this.detailOf = null;
  }

  /**
   * Promotes with the given choices. Success (an earlier promotion
   * included) names the record and the row shows its new state or leaves a
   * list that shows waiting proposals only. A refusal stays on the row with
   * the choices it was sent with; a dismissal meanwhile re-reads the row.
   */
  async promote(proposal: Proposal, options: PromoteOptions = {}): Promise<ActionOutcome> {
    return this.#act(proposal, async () => {
      const promotion = await promoteProposal(this.#api, proposal, options);
      return runInAction(() => {
        this.event = {
          kind: "promoted", record: promotion.record, title: proposal.title, already: promotion.already, recordMissing: promotion.recordMissing,
          memory: proposal.rule === MEMORY_RULE,
        };
        return this.#settle(proposal, promotion.proposal);
      });
    }, (failure) => {
      if (visibilityRefused(failure)) return this.#refuseVisibility(proposal, failure);
      const refusal = promotionRefusalOf(failure);
      if (!refusal) return null;
      if (refusal.reason === "dismissed") return this.#reread(proposal, refusal, options);
      this.#notice(proposal.id, { kind: "refused", refusal, options });
      return Promise.resolve<ActionOutcome>("stayed");
    });
  }

  /** Dismisses a pending or stale proposal; final (a later digest does not bring it back). */
  async dismiss(proposal: Proposal, reason: string): Promise<ActionOutcome> {
    return this.#act(proposal, async () => {
      const dismissed = await dismissProposal(this.#api, proposal, reason);
      return runInAction(() => {
        this.event = { kind: "dismissed", title: proposal.title };
        return this.#settle(proposal, dismissed);
      });
    });
  }

  dismissNotice(id: string): void {
    const { [id]: _dropped, ...rest } = this.notices;
    this.notices = rest;
  }

  clearEvent(): void {
    this.event = null;
  }

  clearVisibilityRefusal(): void {
    this.visibilityRefusal = null;
  }

  dispose(): void {
    this.projects.dispose();
    this.list.dispose();
    this.detail?.dispose();
  }

  /** The row shows the proposal as stored now, or leaves a list whose state filter no longer matches it. */
  #settle(before: Proposal, after: Proposal): ActionOutcome {
    const wanted = STATUSES[this.filters.state];
    if (wanted.length === 0 || wanted.includes(after.status)) {
      this.list.replace(before.id, after);
      return "stayed";
    }
    this.list.remove(before.id);
    return "left";
  }

  #notice(id: string, notice: RowNotice): void {
    runInAction(() => {
      this.notices = { ...this.notices, [id]: notice };
    });
  }

  /** Dismissed elsewhere meanwhile: show the proposal as stored now (it leaves the waiting list) and say why. */
  async #reread(proposal: Proposal, refusal: PromotionRefusal, options: PromoteOptions): Promise<ActionOutcome> {
    try {
      const current = await getMyProposal(this.#api, proposal.projectId, proposal.id);
      return runInAction(() => {
        const outcome = this.#settle(proposal, current);
        if (outcome === "stayed") this.notices = { ...this.notices, [proposal.id]: { kind: "refused", refusal, options } };
        else this.event = { kind: "dismissed", title: proposal.title };
        return outcome;
      });
    } catch (failure) {
      if (isGone(failure)) return this.#gone(proposal);
      this.#notice(proposal.id, { kind: "refused", refusal, options });
      return "stayed";
    }
  }

  #refuseVisibility(proposal: Proposal, failure: unknown): Promise<ActionOutcome> {
    const message = failure instanceof Error ? failure.message : "";
    runInAction(() => {
      this.visibilityRefusal = { id: proposal.id, message };
    });
    return Promise.resolve("visibility");
  }

  #gone(proposal: Proposal): ActionOutcome {
    runInAction(() => {
      this.list.remove(proposal.id);
      this.event = { kind: "gone" };
    });
    return "left";
  }

  /**
   * Runs an action on one row; a second call while one is in flight does
   * nothing (a double click sends one request). `refused` handles the
   * action's own refusals; a 404 removes the row; any other error stays on it.
   */
  async #act(
    proposal: Proposal, run: () => Promise<ActionOutcome>, refused?: (failure: unknown) => Promise<ActionOutcome> | null,
  ): Promise<ActionOutcome> {
    if (this.busy[proposal.id]) return "stayed";
    this.busy = { ...this.busy, [proposal.id]: true };
    this.dismissNotice(proposal.id);
    this.event = null;
    this.visibilityRefusal = null;
    try {
      return await run();
    } catch (failure) {
      const handled = refused?.(failure);
      if (handled) return await handled;
      if (isGone(failure)) return this.#gone(proposal);
      this.#notice(proposal.id, { kind: "error", error: toLoadError(failure) });
      return "stayed";
    } finally {
      runInAction(() => {
        const { [proposal.id]: _done, ...rest } = this.busy;
        this.busy = rest;
      });
    }
  }

  #reload(): Promise<void> {
    this.event = null;
    this.closeDetail();
    return this.list.load();
  }
}
