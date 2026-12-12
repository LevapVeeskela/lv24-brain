import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore, toLoadError } from "@/shared/lib";
import { listMachines, revokeMachine, type Machine } from "@/entities/machine";
import { isSafeSegment } from "@/entities/record";
import { listUsers, userLabel, type User } from "@/entities/user";

/** The user filter from the address (`user`); null when it names nothing (the page shows not found). */
export function machineUserFromQuery(params: URLSearchParams): string | null {
  const user = params.get("user");
  if (user === null || user === "") return "";
  return isSafeSegment(user) ? user : null;
}

/** `/admin/machines`: every user's machines, or one user's; revoke. */
export class AdminMachinesStore {
  readonly list: OffsetListStore<Machine>;
  /** For the user filter and the owner column; the list works without it. */
  readonly users: ResourceStore<User[]>;
  user: string;
  busy: string | null = null;
  failure: { id: string; error: unknown } | null = null;
  /** The machine whose revoke was refused as stale (409 conflict); the list was read again. */
  stale: string | null = null;

  constructor(api: ApiClient, user: string) {
    this.user = user;
    this.list = new OffsetListStore<Machine>(
      ({ limit, offset, signal }) => listMachines(api, { limit, offset, ...(this.user ? { userId: this.user } : {}) }, signal).then((items) => ({ items })),
      { pageSize: PAGE_SIZE, keyOf: (machine) => machine.id },
    );
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    this.#api = api;
    makeAutoObservable(this, { list: false, users: false }, { autoBind: true });
  }

  #api: ApiClient;

  owner(userId: string): User | undefined {
    return this.users.value?.find((user) => user.id === userId);
  }

  ownerName(userId: string): string {
    const owner = this.owner(userId);
    return owner ? userLabel(owner) : userId;
  }

  async load(): Promise<void> {
    await Promise.all([this.users.load(), this.list.load()]);
  }

  setUser(user: string): Promise<void> {
    if (user === this.user) return Promise.resolve();
    this.user = user;
    return this.list.load();
  }

  async revoke(machine: Machine): Promise<boolean> {
    if (this.busy) return false;
    this.busy = machine.id;
    this.failure = null;
    this.stale = null;
    try {
      const updated = await revokeMachine(this.#api, machine);
      runInAction(() => this.list.replace(machine.id, updated));
      return true;
    } catch (error) {
      const failure = toLoadError(error);
      runInAction(() => {
        this.failure = { id: machine.id, error: failure };
      });
      // Changed elsewhere: read the list again so the open dialog shows the machine as it is now.
      if (failure instanceof ApiError && failure.status === 409 && failure.code === "conflict") {
        await this.list.reload();
        runInAction(() => {
          this.stale = machine.id;
        });
      }
      return false;
    } finally {
      runInAction(() => {
        this.busy = null;
      });
    }
  }

  clearError() {
    this.failure = null;
    this.stale = null;
  }

  dispose() {
    this.list.dispose();
    this.users.dispose();
  }
}
