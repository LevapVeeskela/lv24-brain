import { DIRECTORY_QUERY_MAX_LENGTH, isRole, type Role } from "@/shared/config";
import { isDisabled, isUserState, type User, type UserState } from "@/entities/user";

/** The users list's filters, kept in the URL (`q`, `role`, `state`); the server applies them. */
export interface UserFilters {
  /** Login or display name, a case-insensitive substring (the server matches). */
  q: string;
  role: Role | "";
  state: UserState | "";
}

export const EMPTY_USER_FILTERS: UserFilters = { q: "", role: "", state: "" };

/** An unknown role or state in the address is dropped, not an error: the filter is the console's own. */
export function userFiltersFromQuery(params: URLSearchParams): UserFilters {
  const role = params.get("role") ?? "";
  const state = params.get("state") ?? "";
  return { q: (params.get("q") ?? "").slice(0, DIRECTORY_QUERY_MAX_LENGTH), role: isRole(role) ? role : "", state: isUserState(state) ? state : "" };
}

export function queryFromUserFilters(filters: UserFilters): Record<string, string> {
  return {
    ...(filters.q ? { q: filters.q } : {}), ...(filters.role ? { role: filters.role } : {}), ...(filters.state ? { state: filters.state } : {}),
  };
}

export const sameUserFilters = (a: UserFilters, b: UserFilters) => a.q === b.q && a.role === b.role && a.state === b.state;

/**
 * Whether the server's list for these filters holds the user, as GET
 * /v1/users decides it: role, state, and `q` as a case-insensitive
 * substring of the login or the display name.
 */
export function matchesUserFilters(user: User, filters: UserFilters): boolean {
  const q = filters.q.trim().toLowerCase();
  if (filters.role && user.role !== filters.role) return false;
  if (filters.state && (filters.state === "disabled") !== isDisabled(user)) return false;
  return !q || user.login.toLowerCase().includes(q) || user.displayName.toLowerCase().includes(q);
}
