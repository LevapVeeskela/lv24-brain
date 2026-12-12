import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { ResourceStore } from "@/shared/lib";
import { listUsers, userLabel, type User } from "@/entities/user";

/** The user picker of `/admin/sessions`; the list itself is the sessions-list widget's. */
export class AdminSessionsStore {
  readonly users: ResourceStore<User[]>;

  constructor(api: ApiClient) {
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    makeAutoObservable(this, { users: false }, { autoBind: true });
  }

  userName(userId: string): string {
    const user = this.users.value?.find((item) => item.id === userId);
    return user ? userLabel(user) : userId;
  }

  load(): Promise<void> {
    return this.users.load();
  }

  dispose() {
    this.users.dispose();
  }
}
