import { isRole, type Role } from "@/shared/config";
import { matchesSearch } from "@/shared/lib";
import type { User } from "@/entities/user";

/** The users list's filters, kept in the URL (`q`, `role`). The server filters nothing here. */
export interface UserFilters {
  /** Matched against the login, the display name and the id, ignoring case. */
  q: string;
  role: Role | "";
}

export const EMPTY_USER_FILTERS: UserFilters = { q: "", role: "" };

/** An unknown role in the address is dropped, not an error: the filter is the console's own. */
export function userFiltersFromQuery(params: URLSearchParams): UserFilters {
  const role = params.get("role") ?? "";
  return { q: (params.get("q") ?? "").slice(0, 200), role: isRole(role) ? role : "" };
}

export function queryFromUserFilters(filters: UserFilters): Record<string, string> {
  return { ...(filters.q.trim() ? { q: filters.q } : {}), ...(filters.role ? { role: filters.role } : {}) };
}

export const sameUserFilters = (a: UserFilters, b: UserFilters) => a.q === b.q && a.role === b.role;

/** The users that match, in login order. */
export function filterUsers(users: readonly User[], filters: UserFilters): User[] {
  return users
    .filter((user) => !filters.role || user.role === filters.role)
    .filter((user) => matchesSearch(filters.q, [user.login, user.displayName, user.id]))
    .sort((a, b) => a.login.localeCompare(b.login));
}
