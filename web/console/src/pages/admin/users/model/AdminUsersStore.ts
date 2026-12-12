import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore } from "@/shared/lib";
import { searchUsers, type User } from "@/entities/user";
import { EMPTY_USER_FILTERS, matchesUserFilters, sameUserFilters, type UserFilters } from "./filters";
import { UserActions, type UserChange } from "./UserActions";

/** The search follows this long after the last keystroke. */
export const USER_SEARCH_DEBOUNCE_MS = 300;

/**
 * `/admin/users`: the accounts, filtered and paged by the server
 * (`q`, `role`, `state`, `limit`/`offset`); `total` counts the matches.
 */
export class AdminUsersStore {
  readonly list: OffsetListStore<User>;
  readonly actions: UserActions;
  filters: UserFilters;
  #debounce: ReturnType<typeof setTimeout> | undefined;

  constructor(api: ApiClient, filters: UserFilters = EMPTY_USER_FILTERS) {
    this.filters = filters;
    this.list = new OffsetListStore(({ limit, offset, signal }) => {
      const { q, role, state } = this.filters;
      return searchUsers(api, { q: q.trim(), role: role || undefined, state: state || undefined, limit, offset }, signal);
    }, { pageSize: PAGE_SIZE, keyOf: (user) => user.id });
    this.actions = new UserActions(api, (user, change) => this.#merge(user, change));
    makeAutoObservable(this, { list: false, actions: false }, { autoBind: true });
  }

  /** The server's matches before paging, from the page the list kept; null before the first answer. */
  get total(): number | null {
    return this.list.total;
  }

  get filtered(): boolean {
    return !sameUserFilters(this.filters, EMPTY_USER_FILTERS);
  }

  load(): Promise<void> {
    clearTimeout(this.#debounce);
    return this.list.load();
  }

  /** The role or the state: read at once. */
  setFilters(filters: UserFilters): Promise<void> {
    if (sameUserFilters(filters, this.filters)) return Promise.resolve();
    this.filters = filters;
    return this.load();
  }

  /** The search text shows at once; the list follows after the last keystroke. */
  setSearch(q: string) {
    if (q === this.filters.q) return;
    this.filters = { ...this.filters, q };
    clearTimeout(this.#debounce);
    this.#debounce = setTimeout(() => void this.list.load(), USER_SEARCH_DEBOUNCE_MS);
  }

  dispose() {
    clearTimeout(this.#debounce);
    this.list.dispose();
  }

  /**
   * An action's answer: a row that still matches the filters is replaced in
   * place; one that no longer does leaves the list (`total` and the next
   * page's offset follow, so "Show more" skips no one). A new account that
   * matches is shown at the top.
   */
  #merge(user: User, change: UserChange) {
    if (change === "revoke") return;
    const matches = matchesUserFilters(user, this.filters);
    if (change === "create") {
      if (matches) this.list.prepend(user);
      return;
    }
    if (matches) this.list.replace(user.id, user);
    else this.list.remove(user.id);
  }
}
