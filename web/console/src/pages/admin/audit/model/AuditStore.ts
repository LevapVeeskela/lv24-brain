import { makeAutoObservable, runInAction } from "mobx";
import { expectBody, type ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import {
  InvalidAnswerError, OffsetListStore, dayEndInstant, dayRangeInverted, dayStartInstant, fieldsOf, itemsOf, localDay, numberOf, textOf,
  timeOf, toLoadError,
} from "@/shared/lib";
import { csvDocument } from "../lib/csv";
import { AUDIT_TEXT_FILTERS, sameAuditFilters, sendableText, type AuditFilters, type AuditTextFilter } from "./filters";

/** One row of `GET /v1/audit`. */
export interface AuditEntry {
  id: string;
  /** Zero for security events (logins, tokens, settings), the revision of an entity change otherwise. */
  revision: number;
  /** The login of whoever acted; "" for the system. */
  actor: string;
  action: string;
  entityKind: string;
  entityId: string;
  /** The detail object, each value as text (objects and arrays as JSON). */
  detail: ReadonlyArray<readonly [string, string]>;
  createdAt: string;
}

const detailText = (value: unknown): string => (typeof value === "string" ? value : JSON.stringify(value) ?? "");

export function toAuditEntry(value: unknown): AuditEntry {
  const raw = fieldsOf(value, () => new InvalidAnswerError("audit event"));
  const id = typeof raw.id === "number" ? String(raw.id) : textOf(raw.id);
  if (!id) throw new InvalidAnswerError("audit event");
  const detail = raw.detail !== null && typeof raw.detail === "object" && !Array.isArray(raw.detail)
    ? Object.entries(raw.detail).map(([key, item]) => [key, detailText(item)] as const).sort(([a], [b]) => a.localeCompare(b))
    : [];
  return {
    id, revision: numberOf(raw.revision), actor: textOf(raw.actor), action: textOf(raw.action),
    entityKind: textOf(raw.entityKind), entityId: textOf(raw.entityId), detail, createdAt: timeOf(raw.createdAt),
  };
}

/** The server's largest page; the CSV export reads in pages of this size. */
export const AUDIT_EXPORT_PAGE = 500;
/** The most rows one CSV export holds: ten server pages. Narrow the filters for more. */
export const AUDIT_EXPORT_LIMIT = 5000;
export const AUDIT_TEXT_DEBOUNCE_MS = 300;

export interface AuditQuery {
  actor?: string;
  action?: string;
  entityKind?: string;
  entityId?: string;
  since?: string;
  until?: string;
}

async function listAudit(api: ApiClient, query: AuditQuery & { limit: number; offset: number }, signal?: AbortSignal): Promise<AuditEntry[]> {
  const body = await expectBody(api.GET("/v1/audit", { params: { query }, signal }));
  return itemsOf(body, () => new InvalidAnswerError("audit events")).map(toAuditEntry);
}

export const AUDIT_CSV_HEADER = ["id", "createdAt", "actor", "action", "entityKind", "entityId", "revision", "detail"] as const;

export function auditCsv(rows: readonly AuditEntry[]): string {
  return csvDocument(AUDIT_CSV_HEADER, rows.map((row) => [
    row.id, row.createdAt, row.actor, row.action, row.entityKind, row.entityId, row.revision ? String(row.revision) : "",
    row.detail.length > 0 ? JSON.stringify(Object.fromEntries(row.detail)) : "",
  ]));
}

export type ExportState =
  | { status: "idle" }
  | { status: "running"; rows: number }
  | { status: "done"; rows: number; truncated: boolean }
  | { status: "error"; error: unknown };

/** The audit log page: filters (kept in the URL by the page), the paged list and the CSV export. */
export class AuditStore {
  filters: AuditFilters;
  readonly list: OffsetListStore<AuditEntry>;
  exportState: ExportState = { status: "idle" };
  readonly #api: ApiClient;
  #debounce: ReturnType<typeof setTimeout> | undefined;
  #exporting: AbortController | null = null;

  constructor(api: ApiClient, filters: AuditFilters) {
    this.#api = api;
    this.filters = filters;
    this.list = new OffsetListStore<AuditEntry>(
      async ({ limit, offset, signal }) => ({ items: await listAudit(api, { ...this.query, limit, offset }, signal) }),
      { pageSize: PAGE_SIZE, keyOf: (row) => row.id },
    );
    makeAutoObservable(this, { list: false }, { autoBind: true });
  }

  textInvalid(key: AuditTextFilter): boolean {
    return !sendableText(this.filters[key]);
  }

  get sinceInvalid(): boolean {
    return this.filters.since !== "" && localDay(this.filters.since) === null;
  }

  get untilInvalid(): boolean {
    return this.filters.until !== "" && localDay(this.filters.until) === null;
  }

  get rangeInverted(): boolean {
    return dayRangeInverted(this.filters.since, this.filters.until);
  }

  /** Nothing is requested or written to the URL while a filter cannot be sent. */
  get sendable(): boolean {
    return AUDIT_TEXT_FILTERS.every((key) => !this.textInvalid(key)) && !this.sinceInvalid && !this.untilInvalid && !this.rangeInverted;
  }

  get filtered(): boolean {
    return Object.values(this.filters).some((value) => value !== "");
  }

  /** Days become instants of the browser's time zone (start of `since`, last millisecond of `until`). */
  get query(): AuditQuery {
    const { since, until } = this.filters;
    const query: AuditQuery = {};
    for (const key of AUDIT_TEXT_FILTERS) if (this.filters[key]) query[key] = this.filters[key];
    const sinceAt = dayStartInstant(since);
    const untilAt = dayEndInstant(until);
    if (sinceAt) query.since = sinceAt;
    if (untilAt) query.until = untilAt;
    return query;
  }

  load(): Promise<void> {
    if (!this.sendable) return Promise.resolve();
    return this.list.load();
  }

  /** Typed text: shown at once, read 300 ms after the last keystroke. */
  setText(key: AuditTextFilter, value: string) {
    this.filters = { ...this.filters, [key]: value.trim() };
    this.#schedule();
  }

  setDay(key: "since" | "until", value: string): Promise<void> {
    this.filters = { ...this.filters, [key]: value };
    clearTimeout(this.#debounce);
    return this.load();
  }

  /** Filters one column by a value from a row (actor, action, entity). */
  filterBy(change: Partial<AuditFilters>): Promise<void> {
    this.filters = { ...this.filters, ...change };
    clearTimeout(this.#debounce);
    return this.load();
  }

  clear(): Promise<void> {
    return this.filterBy({ actor: "", action: "", entityKind: "", entityId: "", since: "", until: "" });
  }

  /** The URL changed under the page (back, forward, a link). */
  syncFrom(filters: AuditFilters): Promise<void> {
    if (sameAuditFilters(filters, this.filters)) return Promise.resolve();
    this.filters = filters;
    clearTimeout(this.#debounce);
    return this.load();
  }

  /**
   * Reads every row matching the filters, up to AUDIT_EXPORT_LIMIT, in pages
   * of AUDIT_EXPORT_PAGE, and returns the CSV; `null` when it failed or was
   * cancelled. At the cap one more row is asked for, so `truncated` means
   * a row was left out. Rows that arrive while it runs may shift a page by one: the
   * export de-duplicates by id.
   */
  async exportCsv(): Promise<string | null> {
    this.#exporting?.abort();
    const controller = new AbortController();
    this.#exporting = controller;
    this.exportState = { status: "running", rows: 0 };
    const query = this.query;
    const rows = new Map<string, AuditEntry>();
    try {
      let offset = 0;
      for (;;) {
        const limit = Math.min(AUDIT_EXPORT_PAGE, AUDIT_EXPORT_LIMIT - offset);
        const page = await listAudit(this.#api, { ...query, limit, offset }, controller.signal);
        for (const row of page) rows.set(row.id, row);
        offset += page.length;
        runInAction(() => { this.exportState = { status: "running", rows: rows.size }; });
        if (page.length < limit || offset >= AUDIT_EXPORT_LIMIT) break;
      }
      // Truncated only when a row beyond the cap exists: one more row is asked for.
      const truncated = offset >= AUDIT_EXPORT_LIMIT
        && (await listAudit(this.#api, { ...query, limit: 1, offset }, controller.signal)).length > 0;
      runInAction(() => { this.exportState = { status: "done", rows: rows.size, truncated }; });
      return auditCsv([...rows.values()]);
    } catch (error) {
      if (controller.signal.aborted) return null;
      runInAction(() => { this.exportState = { status: "error", error: toLoadError(error) }; });
      return null;
    } finally {
      if (this.#exporting === controller) this.#exporting = null;
    }
  }

  dispose() {
    clearTimeout(this.#debounce);
    this.#exporting?.abort();
    this.list.dispose();
  }

  #schedule() {
    clearTimeout(this.#debounce);
    if (!this.sendable) return;
    this.#debounce = setTimeout(() => void this.load(), AUDIT_TEXT_DEBOUNCE_MS);
  }
}
