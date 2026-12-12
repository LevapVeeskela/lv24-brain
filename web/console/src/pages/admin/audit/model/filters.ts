import { isSafeSegment } from "@/entities/record";
import { dayRangeInverted, localDay } from "@/shared/lib";

/** The audit log filters as the URL and the inputs hold them; "" is no filter. */
export interface AuditFilters {
  /** The actor's login (the server stores the login of the signed-in user). */
  actor: string;
  /** An action such as `settings.changed` or `auth.login.failed`. */
  action: string;
  entityKind: string;
  entityId: string;
  /** Local days `YYYY-MM-DD`. */
  since: string;
  until: string;
}

export const EMPTY_AUDIT_FILTERS: AuditFilters = { actor: "", action: "", entityKind: "", entityId: "", since: "", until: "" };

export const AUDIT_TEXT_FILTERS = ["actor", "action", "entityKind", "entityId"] as const;
export type AuditTextFilter = (typeof AUDIT_TEXT_FILTERS)[number];

/** A text filter value that can be sent: not empty is checked by the caller; no slash, control character or dot path. */
export const sendableText = (value: string): boolean => value === "" || isSafeSegment(value);

/**
 * Filters from the URL, or null when the address names nothing (an unsafe
 * value, a day that is not a calendar day, an inverted range): the page
 * shows "not found" without a request.
 */
export function auditFiltersFromQuery(params: URLSearchParams): AuditFilters | null {
  const filters: AuditFilters = { ...EMPTY_AUDIT_FILTERS };
  for (const key of AUDIT_TEXT_FILTERS) {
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

/** The URL query of the filters; empty values stay out. */
export function queryFromAuditFilters(filters: AuditFilters): Record<string, string> {
  const query: Record<string, string> = {};
  for (const key of [...AUDIT_TEXT_FILTERS, "since", "until"] as const) if (filters[key]) query[key] = filters[key];
  return query;
}

export function sameAuditFilters(a: AuditFilters, b: AuditFilters): boolean {
  return a.actor === b.actor && a.action === b.action && a.entityKind === b.entityKind && a.entityId === b.entityId
    && a.since === b.since && a.until === b.until;
}
