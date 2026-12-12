import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore, toLoadError } from "@/shared/lib";
import { isSafeSegment, listProjects, type ProjectRef } from "@/entities/record";
import {
  TAKEAWAY_STATUSES, changeTakeawayStatus, editTakeawayText, getTakeaway, isAlreadyVoted, isStaleTakeaway, isTakeawayStatus, listMyTakeaways, voteTakeaway,
  type Takeaway, type TakeawayAction, type TakeawayStatus, type TakeawayText,
} from "@/entities/takeaway";

/** The filters of the page; they live here and are mirrored into the URL query. */
export interface TakeawayFilters {
  /** The tab. */
  status: TakeawayStatus;
  /** A project id; empty: every project, global takeaways included. */
  project: string;
  /** Full-text search; empty: none. */
  text: string;
}

export const DEFAULT_FILTERS: TakeawayFilters = { status: "proposed", project: "", text: "" };
export const FILTER_DEBOUNCE_MS = 300;

export type QueryFilters = { valid: true; filters: TakeawayFilters } | { valid: false };

/** Filters from the URL (`tab`, `project`, `q`); an unknown tab or an unsafe project make the address invalid. */
export function filtersFromQuery(params: URLSearchParams): QueryFilters {
  const tab = params.get("tab");
  const project = params.get("project");
  if (tab !== null && !isTakeawayStatus(tab)) return { valid: false };
  if (project !== null && !isSafeSegment(project)) return { valid: false };
  return { valid: true, filters: { status: tab ?? DEFAULT_FILTERS.status, project: project ?? "", text: params.get("q") ?? "" } };
}

/** The URL query of the filters; defaults are left out. */
export function queryFromFilters(filters: TakeawayFilters): Record<string, string> {
  const query: Record<string, string> = {};
  if (filters.status !== DEFAULT_FILTERS.status) query.tab = filters.status;
  if (filters.project) query.project = filters.project;
  if (filters.text) query.q = filters.text;
  return query;
}

/** What happened to a row on an action, shown on the row (or, for a row that left the list, on the page). */
export type RowNotice =
  | { kind: "error"; error: unknown }
  /** 409: it changed elsewhere; the row shows the version stored now. */
  | { kind: "changed" }
  /** 409 of a vote: one vote per user and takeaway. */
  | { kind: "voted" }
  /** The new text was saved. */
  | { kind: "edited" };

/** The last action that moved a row out of the list on screen; the page announces it. */
export type PageEvent =
  | { kind: "moved"; status: TakeawayStatus; changedElsewhere: boolean }
  | { kind: "gone" };

/**
 * The outcome of an action for the page: whether the row left the list it
 * was in. "invalid": the server refused an edit's text (400); the row is
 * unchanged and the edit dialog stays open with the server's words.
 */
export type ActionOutcome = "left" | "stayed" | "invalid";

/** The server's refusal of an edit's text, for the edit dialog of that takeaway. */
export interface EditRefusal {
  id: string;
  message: string;
}

const filterKey = (filters: TakeawayFilters) => `${filters.project}\u0000${filters.text.trim()}`;
const isGone = (error: unknown) => error instanceof ApiError && error.status === 404;
const isInvalid = (error: unknown) => error instanceof ApiError && error.status === 400;

/**
 * The caller's own takeaways, one list per state (tab), each loaded when its
 * tab is first shown and paged by offset. An action moves the row between
 * lists in place: removed from its tab and put at the top of the tab of its
 * new state when that tab is loaded for the same filters (otherwise it is
 * read when that tab opens).
 */
export class TakeawaysStore {
  filters: TakeawayFilters;
  readonly projects: ResourceStore<ProjectRef[]>;
  readonly lists: Readonly<Record<TakeawayStatus, OffsetListStore<Takeaway>>>;
  /** Ids of rows with an action in flight. */
  busy: Readonly<Record<string, true>> = {};
  notices: Readonly<Record<string, RowNotice>> = {};
  event: PageEvent | null = null;
  editRefusal: EditRefusal | null = null;
  #api: ApiClient;
  #debounce: ReturnType<typeof setTimeout> | undefined;
  /** The filters each list was last loaded for. */
  readonly #loadedFor = new Map<TakeawayStatus, string>();

  constructor(api: ApiClient, filters: TakeawayFilters) {
    this.#api = api;
    this.filters = filters;
    this.projects = new ResourceStore((signal) => listProjects(api, signal));
    const list = (status: TakeawayStatus) => new OffsetListStore<Takeaway>(({ limit, offset, signal }) =>
      listMyTakeaways(api, { status, project: this.filters.project, query: this.filters.text.trim(), limit, offset, signal })
        .then((items) => ({ items })), { pageSize: PAGE_SIZE, keyOf: (takeaway) => takeaway.id });
    this.lists = { proposed: list("proposed"), accepted: list("accepted"), rejected: list("rejected"), retired: list("retired") };
    makeAutoObservable(this, { projects: false, lists: false }, { autoBind: true });
  }

  /** The list of the selected tab. */
  get list(): OffsetListStore<Takeaway> {
    return this.lists[this.filters.status];
  }

  get filtered(): boolean {
    return this.filters.project !== "" || this.filters.text.trim() !== "";
  }

  projectName(id: string): string {
    return this.projects.value?.find((project) => project.id === id)?.name ?? id;
  }

  async load(): Promise<void> {
    await Promise.all([this.projects.load(), this.#loadCurrent()]);
  }

  /** Shows a tab: its list is read when it was never read for these filters, otherwise it stays as it is. */
  setStatus(status: TakeawayStatus): Promise<void> {
    this.filters = { ...this.filters, status };
    this.event = null;
    return this.#loadedFor.get(status) === filterKey(this.filters) ? Promise.resolve() : this.#loadCurrent();
  }

  setProject(project: string): Promise<void> {
    this.filters = { ...this.filters, project };
    return this.#filtersChanged();
  }

  /** The text shows at once; the list follows 300 ms after the last keystroke. */
  setText(text: string): void {
    this.filters = { ...this.filters, text };
    clearTimeout(this.#debounce);
    this.#debounce = setTimeout(() => runInAction(() => void this.#filtersChanged()), FILTER_DEBOUNCE_MS);
  }

  /** The URL changed under the page (back, forward, a link): take its filters. */
  syncFrom(filters: TakeawayFilters): Promise<void> {
    const current = this.filters;
    if (filters.status === current.status && filters.project === current.project && filters.text === current.text) return Promise.resolve();
    if (filterKey(filters) === filterKey(current)) return this.setStatus(filters.status);
    this.filters = filters;
    return this.#filtersChanged();
  }

  /**
   * Accepts, rejects or retires. On success the row moves to the tab of its
   * new state. A 409 (changed on another machine or tab meanwhile) reads the
   * takeaway again and shows it as stored now; a 404 removes the row; any
   * other refusal stays on the row.
   */
  async change(takeaway: Takeaway, action: TakeawayAction, reason = ""): Promise<ActionOutcome> {
    return this.#act(takeaway, async () => {
      const updated = await changeTakeawayStatus(this.#api, takeaway, action, reason);
      return this.#place(takeaway, updated, false);
    });
  }

  /** One helpful or unhelpful vote; the server's answer replaces the row (the counts). */
  async vote(takeaway: Takeaway, helpful: boolean): Promise<ActionOutcome> {
    return this.#act(takeaway, async () => {
      const updated = await voteTakeaway(this.#api, takeaway, helpful);
      return this.#place(takeaway, updated, false);
    });
  }

  /**
   * Saves new text (trigger, recommendation, body) of a takeaway. A 409 shows
   * the version stored now, like the other actions; a 400 keeps the row and
   * puts the server's reason in the edit dialog.
   */
  async edit(takeaway: Takeaway, text: TakeawayText): Promise<ActionOutcome> {
    return this.#act(takeaway, async () => {
      const updated = await editTakeawayText(this.#api, takeaway, text);
      return runInAction(() => {
        const outcome = this.#move(takeaway, updated, false);
        if (outcome === "stayed") this.notices = { ...this.notices, [updated.id]: { kind: "edited" } };
        return outcome;
      });
    }, (failure) => (isInvalid(failure) ? this.#refuseEdit(takeaway, failure) : null));
  }

  clearEditRefusal(): void {
    this.editRefusal = null;
  }

  dismissNotice(id: string): void {
    const { [id]: _dropped, ...rest } = this.notices;
    this.notices = rest;
  }

  dispose(): void {
    clearTimeout(this.#debounce);
    this.projects.dispose();
    for (const status of TAKEAWAY_STATUSES) this.lists[status].dispose();
  }

  /** `refused` handles an action's own refusals first; anything else goes to the shared handling. */
  async #act(
    takeaway: Takeaway, run: () => Promise<ActionOutcome>, refused?: (failure: unknown) => ActionOutcome | null,
  ): Promise<ActionOutcome> {
    if (this.busy[takeaway.id]) return "stayed";
    this.busy = { ...this.busy, [takeaway.id]: true };
    this.dismissNotice(takeaway.id);
    this.event = null;
    this.editRefusal = null;
    try {
      return await run();
    } catch (failure) {
      return refused?.(failure) ?? await this.#failed(takeaway, failure);
    } finally {
      runInAction(() => {
        const { [takeaway.id]: _done, ...rest } = this.busy;
        this.busy = rest;
      });
    }
  }

  async #failed(takeaway: Takeaway, failure: unknown): Promise<ActionOutcome> {
    if (isStaleTakeaway(failure)) return this.#refresh(takeaway);
    if (isGone(failure)) return this.#remove(takeaway);
    runInAction(() => {
      this.notices = { ...this.notices, [takeaway.id]: isAlreadyVoted(failure) ? { kind: "voted" } : { kind: "error", error: toLoadError(failure) } };
    });
    return "stayed";
  }

  #refuseEdit(takeaway: Takeaway, failure: unknown): ActionOutcome {
    const message = failure instanceof Error ? failure.message : "";
    runInAction(() => {
      this.editRefusal = { id: takeaway.id, message };
    });
    return "invalid";
  }

  /** Reads the takeaway as stored now and shows that version, in the tab of its state. */
  async #refresh(takeaway: Takeaway): Promise<ActionOutcome> {
    try {
      const current = await getTakeaway(this.#api, takeaway.id);
      return this.#place(takeaway, current, true);
    } catch (failure) {
      if (isGone(failure)) return this.#remove(takeaway);
      runInAction(() => {
        this.notices = { ...this.notices, [takeaway.id]: { kind: "error", error: toLoadError(failure) } };
      });
      return "stayed";
    }
  }

  #place(before: Takeaway, after: Takeaway, changedElsewhere: boolean): ActionOutcome {
    return runInAction(() => this.#move(before, after, changedElsewhere));
  }

  #move(before: Takeaway, after: Takeaway, changedElsewhere: boolean): ActionOutcome {
    const from = this.lists[before.status];
    if (after.status === before.status) {
      from.replace(before.id, after);
      if (changedElsewhere) this.notices = { ...this.notices, [after.id]: { kind: "changed" } };
      return "stayed";
    }
    from.remove(before.id);
    const to = this.lists[after.status];
    if (to.status === "ready" && this.#loadedFor.get(after.status) === filterKey(this.filters)) to.prepend(after);
    this.event = { kind: "moved", status: after.status, changedElsewhere };
    return "left";
  }

  #remove(takeaway: Takeaway): ActionOutcome {
    runInAction(() => {
      this.lists[takeaway.status].remove(takeaway.id);
      this.event = { kind: "gone" };
    });
    return "left";
  }

  /** Filters changed: every list is read again when its tab is shown; the shown one now. */
  #filtersChanged(): Promise<void> {
    clearTimeout(this.#debounce);
    this.event = null;
    this.#loadedFor.clear();
    for (const status of TAKEAWAY_STATUSES) if (status !== this.filters.status) this.lists[status].dispose();
    return this.#loadCurrent();
  }

  /**
   * Reads the shown tab. It counts as read for these filters only after the
   * read succeeded: a failed or cancelled read is tried again when the tab
   * is shown next, and a row is never put at the top of a list that is not
   * there.
   */
  async #loadCurrent(): Promise<void> {
    const status = this.filters.status;
    const key = filterKey(this.filters);
    this.#loadedFor.delete(status);
    await this.lists[status].load();
    if (this.lists[status].status === "ready" && filterKey(this.filters) === key) this.#loadedFor.set(status, key);
  }
}
