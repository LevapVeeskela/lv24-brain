import { DIRECTORY_QUERY_MAX_LENGTH } from "@/shared/config";
import type { ProjectSummary } from "@/entities/project";

export const PROJECT_ACCESS_FILTERS = ["restricted", "open"] as const;
export type ProjectAccessFilter = (typeof PROJECT_ACCESS_FILTERS)[number];

/** The projects list's filters, kept in the URL (`q`, `access`). The server searches `q`; `access` is applied here. */
export interface ProjectFilters {
  q: string;
  access: ProjectAccessFilter | "";
}

export const EMPTY_PROJECT_FILTERS: ProjectFilters = { q: "", access: "" };

const isAccessFilter = (value: string): value is ProjectAccessFilter => (PROJECT_ACCESS_FILTERS as readonly string[]).includes(value);

export function projectFiltersFromQuery(params: URLSearchParams): ProjectFilters {
  const access = params.get("access") ?? "";
  return { q: (params.get("q") ?? "").slice(0, DIRECTORY_QUERY_MAX_LENGTH), access: isAccessFilter(access) ? access : "" };
}

export function queryFromProjectFilters(filters: ProjectFilters): Record<string, string> {
  return { ...(filters.q ? { q: filters.q } : {}), ...(filters.access ? { access: filters.access } : {}) };
}

export const sameProjectFilters = (a: ProjectFilters, b: ProjectFilters) => a.q === b.q && a.access === b.access;

/** Whether the project passes the access filter (the server has none). */
export const matchesAccess = (project: Pick<ProjectSummary, "restricted">, access: ProjectAccessFilter | "") =>
  !access || (access === "restricted") === project.restricted;
