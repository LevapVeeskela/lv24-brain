import { makeAutoObservable, runInAction } from "mobx";
import { expectBody, type ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import {
  InvalidAnswerError, OffsetListStore, dayEndInstant, dayRangeInverted, dayStartInstant, fieldsOf, itemsOf, localDay, numberOf, textOf,
  timeOf, toLoadError,
} from "@/shared/lib";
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

/** The most events one CSV download holds (the server's cap; it adds a "# truncated" row when more match). */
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

/** `brain-audit-<YYYYMMDD-HHMM>.csv` in local time. */
export function csvFileName(now: Date): string {
  const pad = (value: number) => String(value).padStart(2, "0");
  return `brain-audit-${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}.csv`;
}

/** Hands a same-origin path to the browser's download manager (`downloadPath` of shared/lib). */
export type StartDownload = (path: string, name: string) => void;

export type ExportState =
  | { status: "idle" }
  | { status: "running" }
  /** The download was handed to the browser; its single-use link expires at `expiresAt`. */
  | { status: "done"; expiresAt: string }
  | { status: "error"; error: unknown };

/** `POST /v1/audit/csv-link`: the link's same-origin path; the link value is never kept. */
export function toCsvLink(value: unknown): { url: string; expiresAt: string } {
  const raw = fieldsOf(value, () => new InvalidAnswerError("download link"));
  const url = textOf(raw.url);
  if (!url.startsWith("/v1/audit/csv?")) throw new InvalidAnswerError("download link");
  return { url, expiresAt: timeOf(raw.expiresAt) };
}

/** The audit log page: filters (kept in the URL by the page), the paged list and the CSV download link. */
export class AuditStore {
  filters: AuditFilters;
  readonly list: OffsetListStore<AuditEntry>;
  exportState: ExportState = { status: "idle" };
  readonly #api: ApiClient;
  #debounce: ReturnType<typeof setTimeout> | undefined;
  /** Typed text the list has not been read with yet (the debounce is running). */
  #textPending = false;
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
    this.#textPending = false;
    clearTimeout(this.#debounce);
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
   * Mints a single-use CSV link for the current filters
   * (`POST /v1/audit/csv-link`) and hands its path to `start`. The server
   * builds the file (at most AUDIT_EXPORT_LIMIT events, a "# truncated" row
   * when more match) and audits the download. The link value is never kept.
   */
  async exportCsv(start: StartDownload): Promise<boolean> {
    if (!this.sendable) return false;
    // Text typed in the last AUDIT_TEXT_DEBOUNCE_MS: read the list with it first, so the file holds what the page shows.
    if (this.#textPending) await this.load();
    if (!this.sendable) return false;
    this.#exporting?.abort();
    const controller = new AbortController();
    this.#exporting = controller;
    this.exportState = { status: "running" };
    try {
      const link = toCsvLink(await expectBody(this.#api.POST("/v1/audit/csv-link", { params: { query: this.query }, signal: controller.signal })));
      start(link.url, csvFileName(new Date()));
      runInAction(() => { this.exportState = { status: "done", expiresAt: link.expiresAt }; });
      return true;
    } catch (error) {
      if (controller.signal.aborted) return false;
      runInAction(() => { this.exportState = { status: "error", error: toLoadError(error) }; });
      return false;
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
    this.#textPending = false;
    if (!this.sendable) return;
    this.#textPending = true;
    this.#debounce = setTimeout(() => void this.load(), AUDIT_TEXT_DEBOUNCE_MS);
  }
}
