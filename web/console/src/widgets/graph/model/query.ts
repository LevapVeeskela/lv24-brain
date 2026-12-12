import { MAX_DEPTH } from "./graphModel";

/**
 * The graph filters as they live in the URL query, so a view can be reloaded
 * and shared. Server parameters (kinds, since, until, scope) change what is
 * fetched; the others (project, q, depth) only change what is shown.
 */
export interface GraphQuery {
  /** Requested node kinds; empty: every kind of the scope. */
  kinds: string[];
  /** Visual: project id; empty: all. */
  project: string;
  /** `YYYY-MM-DD` or empty. */
  since: string;
  until: string;
  /** Visual: search text. */
  q: string;
  /** Visual: neighbours of the selection, 0 (off) to MAX_DEPTH. */
  depth: number;
  /** Admin scope: `org`, `project:<id>`, `user:<id>`; empty on the member page. */
  scope: string;
}

export const EMPTY_QUERY: GraphQuery = { kinds: [], project: "", since: "", until: "", q: "", depth: 0, scope: "" };

const DATE = /^\d{4}-\d{2}-\d{2}$/;
const SCOPE = /^(?:org|(?:project|user):[^\s]+)$/;
const KIND = /^[a-z]+$/;

/** The local calendar day of `YYYY-MM-DD`, or null for a malformed or impossible day (2026-02-30). */
export function localDay(value: string): Date | null {
  if (!DATE.test(value)) return null;
  const [year, month, day] = value.split("-").map(Number);
  if (year === undefined || month === undefined || day === undefined) return null;
  const date = new Date(year, month - 1, day);
  return date.getFullYear() === year && date.getMonth() === month - 1 && date.getDate() === day ? date : null;
}

/** A `YYYY-MM-DD` value is kept (an impossible day is explained at its field, never sent); anything else is dropped. */
const date = (value: string | null): string => (value !== null && DATE.test(value) ? value : "");

/** A time range whose start is after its end (the server would refuse it). */
export const rangeInverted = (since: string, until: string): boolean => since !== "" && until !== "" && since > until;

/** Why a day filter cannot be sent: not a calendar day, or the range is inverted; `null` when it can. */
export type DateProblem = "invalid" | "inverted" | null;

export function dateProblems(since: string, until: string): { since: DateProblem; until: DateProblem } {
  const invalid = (day: string) => day !== "" && localDay(day) === null;
  return {
    since: invalid(since) ? "invalid" : null,
    until: invalid(until) ? "invalid" : !invalid(since) && rangeInverted(since, until) ? "inverted" : null,
  };
}

/** Reads the filters from a query string; anything malformed is dropped, never thrown. */
export function queryFromParams(params: URLSearchParams): GraphQuery {
  const kinds = (params.get("kinds") ?? "").split(",").map((kind) => kind.trim()).filter((kind) => KIND.test(kind));
  const depth = Number(params.get("depth") ?? "0");
  const scope = params.get("scope") ?? "";
  return {
    kinds: [...new Set(kinds)],
    project: params.get("project") ?? "",
    since: date(params.get("since")),
    until: date(params.get("until")),
    q: params.get("q") ?? "",
    depth: Number.isInteger(depth) && depth >= 0 && depth <= MAX_DEPTH ? depth : 0,
    scope: SCOPE.test(scope) ? scope : "",
  };
}

/** The filters as query parameters; defaults are left out, so a plain view has a plain URL. */
export function paramsFromQuery(query: GraphQuery): URLSearchParams {
  const params = new URLSearchParams();
  if (query.scope) params.set("scope", query.scope);
  if (query.kinds.length > 0) params.set("kinds", query.kinds.join(","));
  if (query.project) params.set("project", query.project);
  if (query.since) params.set("since", query.since);
  if (query.until) params.set("until", query.until);
  if (query.q) params.set("q", query.q);
  if (query.depth > 0) params.set("depth", String(query.depth));
  return params;
}

/** Server parameters of a query: what decides whether a change needs a new request. */
export function serverKey(query: GraphQuery): string {
  return JSON.stringify([query.scope, [...query.kinds].sort(), query.since, query.until]);
}

/** `since` as the server's RFC 3339 instant: the start of that day in the browser's time zone, in UTC. */
export function sinceInstant(day: string): string | undefined {
  return localDay(day)?.toISOString();
}

/** `until` as the server's RFC 3339 instant: the last millisecond of that local day, in UTC. */
export function untilInstant(day: string): string | undefined {
  const start = localDay(day);
  if (!start) return undefined;
  return new Date(start.getFullYear(), start.getMonth(), start.getDate(), 23, 59, 59, 999).toISOString();
}
