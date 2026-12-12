import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore } from "@/shared/lib";
import { listMachines, type Machine } from "@/entities/machine";
import { getUser, type User } from "@/entities/user";
import { UserActions } from "./UserActions";

/** `/admin/users/:id`: the account, its machines, and the user actions. Nothing here is an audited read. */
export class AdminUserDetailStore {
  readonly user: ResourceStore<User>;
  readonly machines: OffsetListStore<Machine>;
  readonly actions: UserActions;

  constructor(api: ApiClient, readonly id: string) {
    this.user = new ResourceStore((signal) => getUser(api, id, signal));
    this.machines = new OffsetListStore<Machine>(
      ({ limit, offset, signal }) => listMachines(api, { limit, offset, userId: id }, signal).then((items) => ({ items })),
      { pageSize: PAGE_SIZE, keyOf: (machine) => machine.id },
    );
    this.actions = new UserActions(api, (user, action) => {
      if (action === "role" || action === "refresh") this.user.set(user);
    });
    makeAutoObservable(this, { user: false, machines: false, actions: false, id: false }, { autoBind: true });
  }

  async load(): Promise<void> {
    await Promise.all([this.user.load(), this.machines.load()]);
  }

  dispose() {
    this.user.dispose();
    this.machines.dispose();
  }
}
