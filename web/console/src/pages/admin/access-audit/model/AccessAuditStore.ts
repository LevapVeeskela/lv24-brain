import { makeAutoObservable } from "mobx";
import { expectBody, type ApiClient, type components } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import {
  InvalidAnswerError, OffsetListStore, ResourceStore, dayEndInstant, dayRangeInverted, dayStartInstant, fieldsOf, itemsOf, localDay, numberOf,
  textOf, timeOf, type Unchecked,
} from "@/shared/lib";
import { isSafeSegment } from "@/entities/record";
import { listUsers, type User } from "@/entities/user";

type RawRow = Unchecked<components["schemas"]["AccessAuditEntry"]>;

/** One row of `GET /v1/access-audit`: an admin's read of another user's private data. */
export interface AccessAuditRow {
  id: string;
  at: string;
  actorId: string;
  /** "" when the account no longer exists. */
  actorLogin: string;
  actorDisplayName: string;
  subjectUserId: string;
  subjectLogin: string;
  subjectDisplayName: string;
  entityKind: string;
  entityId: string;
  action: string;
  route: string;
  reason: string;
  count: number;
}

export function toAccessAuditRow(value: unknown): AccessAuditRow {
  const raw: Partial<RawRow> = fieldsOf(value, () => new InvalidAnswerError("access audit row"));
  const id = typeof raw.id === "number" ? String(raw.id) : textOf(raw.id);
  if (!id) throw new InvalidAnswerError("access audit row");
  return {
    id, at: timeOf(raw.at),
    actorId: textOf(raw.actorId), actorLogin: textOf(raw.actorLogin), actorDisplayName: textOf(raw.actorDisplayName),
    subjectUserId: textOf(raw.subjectUserId), subjectLogin: textOf(raw.subjectLogin), subjectDisplayName: textOf(raw.subjectDisplayName),
    entityKind: textOf(raw.entityKind), entityId: textOf(raw.entityId), action: textOf(raw.action),
    route: textOf(raw.route), reason: textOf(raw.reason), count: Math.max(1, numberOf(raw.count)),
  };
}

/** The entity kinds the server writes into the audit of reads; the filter offers these. */
export const ACCESS_AUDIT_KINDS = ["note", "decision", "attempt", "handoff", "session", "hook_health", "graph", "takeaway", "proposal"] as const;

export interface AccessAuditFilters {
  /** The reader's user id. */
  actor: string;
  /** The owner's user id. */
  subject: string;
  entityKind: string;
  since: string;
  until: string;
}

export const EMPTY_ACCESS_AUDIT_FILTERS: AccessAuditFilters = { actor: "", subject: "", entityKind: "", since: "", until: "" };
const KEYS = ["actor", "subject", "entityKind", "since", "until"] as const;

/** Filters from the URL, or null when a value names nothing (an unsafe id, a broken day, an inverted range). */
export function accessAuditFiltersFromQuery(params: URLSearchParams): AccessAuditFilters | null {
  const filters: AccessAuditFilters = { ...EMPTY_ACCESS_AUDIT_FILTERS };
  for (const key of ["actor", "subject", "entityKind"] as const) {
    const value = params.get(key);
    if (value === null) continue;
    if (!isSafeSegment(value)) return null;
    filters[key] = value;
  }
  for (const key of ["since", "until"] as const) {
    const value = params.get(key);
    if (value === null) continue;
    if (localDay(value) === null) return null;
    filters[key] = value;
  }
  return dayRangeInverted(filters.since, filters.until) ? null : filters;
}

export function queryFromAccessAuditFilters(filters: AccessAuditFilters): Record<string, string> {
  const query: Record<string, string> = {};
  for (const key of KEYS) if (filters[key]) query[key] = filters[key];
  return query;
}

const sameFilters = (a: AccessAuditFilters, b: AccessAuditFilters) => KEYS.every((key) => a[key] === b[key]);

/**
 * The organisation's audit of reads. Reading this route is not itself
 * audited (the server says so in its OpenAPI document); the user list for
 * the pickers is not private data either.
 */
export class AccessAuditStore {
  filters: AccessAuditFilters;
  readonly list: OffsetListStore<AccessAuditRow>;
  readonly users: ResourceStore<User[]>;

  constructor(api: ApiClient, filters: AccessAuditFilters) {
    this.filters = filters;
    this.list = new OffsetListStore<AccessAuditRow>(async ({ limit, offset, signal }) => {
      const body = await expectBody(api.GET("/v1/access-audit", { params: { query: { ...this.query, limit, offset } }, signal }));
      return { items: itemsOf(body, () => new InvalidAnswerError("access audit")).map(toAccessAuditRow) };
    }, { pageSize: PAGE_SIZE, keyOf: (row) => row.id });
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    makeAutoObservable(this, { list: false, users: false }, { autoBind: true });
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

  get sendable(): boolean {
    return !this.sinceInvalid && !this.untilInvalid && !this.rangeInverted;
  }

  get filtered(): boolean {
    return KEYS.some((key) => this.filters[key] !== "");
  }

  get query(): { actor?: string; subject?: string; entityKind?: string; since?: string; until?: string } {
    const { actor, subject, entityKind, since, until } = this.filters;
    const sinceAt = dayStartInstant(since);
    const untilAt = dayEndInstant(until);
    return {
      ...(actor ? { actor } : {}), ...(subject ? { subject } : {}), ...(entityKind ? { entityKind } : {}),
      ...(sinceAt ? { since: sinceAt } : {}), ...(untilAt ? { until: untilAt } : {}),
    };
  }

  async load(): Promise<void> {
    await Promise.all([this.users.load(), this.reloadList()]);
  }

  reloadList(): Promise<void> {
    return this.sendable ? this.list.load() : Promise.resolve();
  }

  set(change: Partial<AccessAuditFilters>): Promise<void> {
    this.filters = { ...this.filters, ...change };
    return this.reloadList();
  }

  syncFrom(filters: AccessAuditFilters): Promise<void> {
    if (sameFilters(filters, this.filters)) return Promise.resolve();
    this.filters = filters;
    return this.reloadList();
  }

  dispose() {
    this.list.dispose();
    this.users.dispose();
  }
}
