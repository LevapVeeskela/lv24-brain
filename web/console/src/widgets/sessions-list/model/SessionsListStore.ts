import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore, dayEndInstant, dayRangeInverted, dayStartInstant, localDay } from "@/shared/lib";
import { listProjects, type ProjectRef } from "@/entities/record";
import { listMachines, machineLabel, type Machine } from "@/entities/machine";
import { listSessions, type SessionListQuery, type SessionOutcome, type SessionStatus, type WorkSession } from "@/entities/work-session";
import { isHarnessSlug, sameSessionFilters, type SessionFilters } from "./filters";
import { auditTarget } from "./audit";

export const HARNESS_DEBOUNCE_MS = 300;
/** Machines read for the machine filter (one page). */
export const MACHINE_OPTIONS_LIMIT = 200;

export interface SessionsListOptions {
  /**
   * The signed-in user's id. The own list sends it as the machines' `userId`:
   * without it an admin's `GET /v1/machines` answers every user's machines.
   */
  viewerId: string;
  /**
   * The admin list (`/admin/sessions`): the `user` filter is sent as `user=`
   * and an empty one lists every user's sessions (and every user's machines).
   * Without it the list is the caller's own (`createdBy=me`), also for an admin.
   */
  userFilter?: boolean;
  /**
   * The list of another user's (or every user's) sessions is an audited read
   * of their private sessions (the server records a row per private session
   * listed): it is read only once the admin confirmed that target, and asked
   * again whenever the target changes. The own sessions are never held.
   */
  auditGate?: boolean;
  /** A target already confirmed (from the list entry's history state). */
  confirmed?: string | null;
}

/** The sessions list: filters, the paged list, and the projects and machines the filters offer. */
export class SessionsListStore {
  filters: SessionFilters;
  readonly list: OffsetListStore<WorkSession>;
  readonly projects: ResourceStore<ProjectRef[]>;
  readonly machines: ResourceStore<Machine[]>;
  readonly userFilter: boolean;
  readonly viewerId: string;
  readonly auditGate: boolean;
  /** The audited target the admin confirmed (a user id or EVERY_USER); see the option. */
  confirmed: string | null;
  #debounce: ReturnType<typeof setTimeout> | undefined;

  constructor(api: ApiClient, filters: SessionFilters, options: SessionsListOptions) {
    this.filters = filters;
    this.userFilter = options.userFilter === true;
    this.viewerId = options.viewerId;
    this.auditGate = options.auditGate === true;
    this.confirmed = options.confirmed ?? null;
    this.list = new OffsetListStore<WorkSession>(
      ({ limit, offset, signal }) => listSessions(api, { ...this.query, limit, offset }, { signal }).then((items) => ({ items })),
      { pageSize: PAGE_SIZE, keyOf: (session) => session.id },
    );
    this.projects = new ResourceStore((signal) => listProjects(api, signal));
    this.machines = new ResourceStore((signal) => listMachines(api, { limit: MACHINE_OPTIONS_LIMIT, offset: 0, ...this.machineOwner }, signal));
    makeAutoObservable(this, { list: false, projects: false, machines: false, userFilter: false, viewerId: false, auditGate: false }, { autoBind: true });
  }

  /** Whose machines the machine filter offers: the viewer's own, or the chosen user's (every user only with no user chosen). */
  get machineOwner(): { userId?: string } {
    if (!this.userFilter) return { userId: this.viewerId };
    return this.filters.user ? { userId: this.filters.user } : {};
  }

  /** The harness as typed is not a valid slug: shown as a field error, not sent. */
  get harnessInvalid(): boolean {
    return this.filters.harness !== "" && !isHarnessSlug(this.filters.harness);
  }

  /** The day range is in the wrong order: shown as a field error, the list is not read. */
  get rangeInverted(): boolean {
    return dayRangeInverted(this.filters.since, this.filters.until);
  }

  /** A day that is not a calendar day (typed or pasted into a date field): shown as a field error. */
  get sinceInvalid(): boolean {
    return this.filters.since !== "" && localDay(this.filters.since) === null;
  }

  get untilInvalid(): boolean {
    return this.filters.until !== "" && localDay(this.filters.until) === null;
  }

  /**
   * The filters as typed can be sent and written to the URL. While not (an
   * invalid harness or day, an inverted range) nothing is requested and the
   * URL keeps the last valid filters, so the inputs keep what was typed and
   * the list keeps the last valid result.
   */
  get sendable(): boolean {
    return !this.harnessInvalid && !this.sinceInvalid && !this.untilInvalid && !this.rangeInverted;
  }

  /**
   * The list query without paging. Days become instants of the browser's
   * time zone: `since` the start of its day, `until` the last millisecond of
   * its day. The server compares `startedAt <= until`, so the last
   * millisecond is right; a start time in the final sub-millisecond of the
   * day (the server keeps finer precision) falls outside, a gap accepted here.
   */
  get query(): Omit<SessionListQuery, "limit" | "offset"> {
    const { project, harness, machine, status, outcome, since, until, user } = this.filters;
    const sinceAt = dayStartInstant(since);
    const untilAt = dayEndInstant(until);
    return {
      ...(this.userFilter ? (user ? { user } : {}) : { createdBy: "me" as const }),
      ...(project ? { project } : {}),
      ...(harness && isHarnessSlug(harness) ? { harness } : {}),
      ...(machine ? { machine } : {}),
      ...(status ? { status } : {}),
      ...(outcome ? { outcome } : {}),
      ...(sinceAt ? { since: sinceAt } : {}),
      ...(untilAt ? { until: untilAt } : {}),
    };
  }

  async load(): Promise<void> {
    await Promise.all([this.projects.load(), this.machines.load(), this.reloadList()]);
  }

  /** A new query of the list (also its retry); filters that cannot be sent are not. */
  reloadList(): Promise<void> {
    if (!this.sendable || this.held) return Promise.resolve();
    return this.list.load();
  }

  /** The audited target of the current filters (a user id or EVERY_USER). */
  get target(): string {
    return auditTarget(this.filters.user);
  }

  /** The list waits for the admin to confirm reading this target. */
  get held(): boolean {
    return this.auditGate && this.filters.user !== this.viewerId && this.confirmed !== this.target;
  }

  /** The admin confirmed the audited read of the current target: it is read now and on changes of other filters. */
  release(): Promise<void> {
    if (!this.held) return Promise.resolve();
    this.confirmed = this.target;
    return this.reloadList();
  }

  /** A confirmation kept in history for this target (back, forward, a reload of the entry). */
  accept(target: string): Promise<void> {
    if (!this.held || target !== this.target) return Promise.resolve();
    this.confirmed = target;
    return this.reloadList();
  }

  projectName(id: string): string {
    return this.projects.value?.find((project) => project.id === id)?.name ?? id;
  }

  /** The machine's name from the machines list, else the name the session reported, else its id. */
  machineName(session: Pick<WorkSession, "machineId" | "machine">): string {
    const machine = this.machines.value?.find((item) => item.id === session.machineId);
    return machine ? machineLabel(machine) : session.machine || session.machineId;
  }

  setProject(project: string): Promise<void> {
    return this.#apply({ project });
  }

  setMachine(machine: string): Promise<void> {
    return this.#apply({ machine });
  }

  setStatus(status: SessionStatus | ""): Promise<void> {
    return this.#apply({ status });
  }

  setOutcome(outcome: SessionOutcome | ""): Promise<void> {
    return this.#apply({ outcome });
  }

  /** A date input's value: `YYYY-MM-DD` or "". */
  setSince(since: string): Promise<void> {
    return this.#apply({ since });
  }

  setUntil(until: string): Promise<void> {
    return this.#apply({ until });
  }

  /** The admin's user filter: the machines offered follow the user. */
  async setUser(user: string): Promise<void> {
    if (!this.userFilter) return;
    this.filters = { ...this.filters, user, machine: "" };
    clearTimeout(this.#debounce);
    await Promise.all([this.machines.load(), this.reloadList()]);
  }

  /** Typed text: shown at once, loaded 300 ms after the last keystroke, and only as a valid slug. */
  setHarness(harness: string) {
    this.filters = { ...this.filters, harness: harness.trim().toLowerCase() };
    clearTimeout(this.#debounce);
    if (!this.sendable) return;
    this.#debounce = setTimeout(() => void this.reloadList(), HARNESS_DEBOUNCE_MS);
  }

  /** The URL changed under the page (back, forward, a link). */
  syncFrom(filters: SessionFilters): Promise<void> {
    if (sameSessionFilters(filters, this.filters)) return Promise.resolve();
    const userChanged = filters.user !== this.filters.user;
    this.filters = filters;
    clearTimeout(this.#debounce);
    return userChanged ? Promise.all([this.machines.load(), this.reloadList()]).then(() => undefined) : this.reloadList();
  }

  dispose() {
    clearTimeout(this.#debounce);
    this.list.dispose();
    this.projects.dispose();
    this.machines.dispose();
  }

  #apply(change: Partial<SessionFilters>): Promise<void> {
    this.filters = { ...this.filters, ...change };
    clearTimeout(this.#debounce);
    return this.reloadList();
  }
}
