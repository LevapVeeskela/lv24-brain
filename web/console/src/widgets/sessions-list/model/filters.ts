import { isSafeSegment } from "@/entities/record";
import { dayRangeInverted, localDay } from "@/shared/lib";
import { SESSION_OUTCOMES, isSessionStatus, type SessionOutcome, type SessionStatus } from "@/entities/work-session";

export function isSessionOutcome(value: unknown): value is SessionOutcome {
  return typeof value === "string" && (SESSION_OUTCOMES as readonly string[]).includes(value);
}

export interface SessionFilters {
  project: string;
  /** Typed by the user; sent only when it is a valid harness slug. */
  harness: string;
  /** A machine id. */
  machine: string;
  status: SessionStatus | "";
  /** Reflection outcome; sessions without one never match it. */
  outcome: SessionOutcome | "";
  /** Started on or after this local day (`YYYY-MM-DD`), "" for no bound. */
  since: string;
  /** Started on or before this local day (`YYYY-MM-DD`), "" for no bound. */
  until: string;
  /** An admin's user filter (only with the userFilter option); "" is every user. */
  user: string;
}

export const EMPTY_SESSION_FILTERS: SessionFilters = { project: "", harness: "", machine: "", status: "", outcome: "", since: "", until: "", user: "" };

const HARNESS = /^[a-z](?:[a-z0-9-]{0,30}[a-z0-9])?$/;

/** The server's harness slug rule: 1-32 lowercase letters, digits or inner dashes, starting with a letter. */
export const isHarnessSlug = (value: string): boolean => HARNESS.test(value);

/** A day bound as the URL carries it: a calendar day, else none (an old relative value or a broken day is dropped). */
const dayBound = (value: string | null): string => (value !== null && localDay(value) !== null ? value : "");

/** `dropped`: a value was left out that the URL may no longer carry (an old relative day such as `7d`). */
export type SessionQueryFilters = { valid: true; filters: SessionFilters; dropped: boolean } | { valid: false };

/**
 * Filters from the URL. A value that names nothing (an unsafe id, an unknown
 * status or outcome, an inverted day range, a malformed harness) makes the
 * address invalid: the page shows "not found" without a request. A day that
 * is not a calendar day (bookmarks of the removed relative values such as
 * `since=7d`) is dropped instead, and the page rewrites the address.
 */
export function sessionFiltersFromQuery(params: URLSearchParams, options: { userFilter?: boolean } = {}): SessionQueryFilters {
  const read = (key: string) => params.get(key);
  const project = read("project");
  const machine = read("machine");
  const user = read("user");
  const harness = read("harness");
  const status = read("status");
  const outcome = read("outcome");
  const rawSince = read("since");
  const rawUntil = read("until");
  const since = dayBound(rawSince);
  const until = dayBound(rawUntil);
  if (project !== null && !isSafeSegment(project)) return { valid: false };
  if (machine !== null && !isSafeSegment(machine)) return { valid: false };
  if (harness !== null && !isHarnessSlug(harness)) return { valid: false };
  if (status !== null && !isSessionStatus(status)) return { valid: false };
  if (outcome !== null && !isSessionOutcome(outcome)) return { valid: false };
  if (dayRangeInverted(since, until)) return { valid: false };
  if (user !== null && (!options.userFilter || !isSafeSegment(user))) return { valid: false };
  return {
    valid: true,
    filters: {
      project: project ?? "", machine: machine ?? "", harness: harness ?? "",
      status: isSessionStatus(status) ? status : "", outcome: isSessionOutcome(outcome) ? outcome : "",
      since, until, user: user ?? "",
    },
    dropped: (rawSince !== null && since === "") || (rawUntil !== null && until === ""),
  };
}

/** The URL query of the filters; empty values stay out. A harness that is not a slug yet, or an inverted range, is not written. */
export function queryFromSessionFilters(filters: SessionFilters): Record<string, string> {
  const query: Record<string, string> = {};
  if (filters.project) query.project = filters.project;
  if (filters.harness && isHarnessSlug(filters.harness)) query.harness = filters.harness;
  if (filters.machine) query.machine = filters.machine;
  if (filters.status) query.status = filters.status;
  if (filters.outcome) query.outcome = filters.outcome;
  if (!dayRangeInverted(filters.since, filters.until)) {
    if (filters.since) query.since = filters.since;
    if (filters.until) query.until = filters.until;
  }
  if (filters.user) query.user = filters.user;
  return query;
}

export function sameSessionFilters(a: SessionFilters, b: SessionFilters): boolean {
  return a.project === b.project && a.harness === b.harness && a.machine === b.machine && a.status === b.status
    && a.outcome === b.outcome && a.since === b.since && a.until === b.until && a.user === b.user;
}
