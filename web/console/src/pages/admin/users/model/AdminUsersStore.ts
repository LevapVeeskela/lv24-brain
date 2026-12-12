import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { ResourceStore } from "@/shared/lib";
import { listUsers, type User } from "@/entities/user";
import { EMPTY_USER_FILTERS, filterUsers, sameUserFilters, type UserFilters } from "./filters";
import { UserActions } from "./UserActions";

/**
 * `/admin/users`: every account. GET /v1/users answers all of them at once
 * (no search, filter or paging on the server), so the filters and the
 * 50-row pages are applied here.
 */
export class AdminUsersStore {
  readonly users: ResourceStore<User[]>;
  readonly actions: UserActions;
  filters: UserFilters;
  shown = PAGE_SIZE;

  constructor(api: ApiClient, filters: UserFilters = EMPTY_USER_FILTERS) {
    this.filters = filters;
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    this.actions = new UserActions(api, (user, action) => this.#merge(user, action));
    makeAutoObservable(this, { users: false, actions: false }, { autoBind: true });
  }

  get matching(): User[] {
    return filterUsers(this.users.value ?? [], this.filters);
  }

  get visible(): User[] {
    return this.matching.slice(0, this.shown);
  }

  get hasMore(): boolean {
    return this.matching.length > this.shown;
  }

  get filtered(): boolean {
    return !sameUserFilters(this.filters, EMPTY_USER_FILTERS);
  }

  load(): Promise<void> {
    return this.users.load();
  }

  setFilters(filters: UserFilters) {
    if (sameUserFilters(filters, this.filters)) return;
    this.filters = filters;
    this.shown = PAGE_SIZE;
  }

  showMore() {
    this.shown += PAGE_SIZE;
  }

  dispose() {
    this.users.dispose();
  }

  #merge(user: User, change: string) {
    const current = this.users.value;
    if (!current || change === "revoke") return;
    const rest = current.filter((item) => item.id !== user.id);
    this.users.set([...rest, user]);
  }
}
