import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, toLoadError } from "@/shared/lib";
import { MAX_MACHINE_NAME_BYTES, listMachines, renameMachine, revokeMachine, type Machine } from "@/entities/machine";

export type MachineAction = "rename" | "revoke";

/** Why a typed name is refused before any request; null when it may be sent. */
export function machineNameProblem(name: string): "empty" | "tooLong" | null {
  const trimmed = name.trim();
  if (!trimmed) return "empty";
  return new TextEncoder().encode(trimmed).length > MAX_MACHINE_NAME_BYTES ? "tooLong" : null;
}

/** The caller's machines (an admin's own too: every user's machines are /admin/machines), rename and revoke. */
export class MachinesStore {
  readonly list: OffsetListStore<Machine>;
  /** The action in flight, one at a time. */
  busy: { id: string; action: MachineAction } | null = null;
  /** The last action's failure, shown with its row's dialog. */
  actionError: { id: string; action: MachineAction; error: unknown } | null = null;
  /**
   * A rename answered 409: the machine changed elsewhere. The list was read
   * again; the dialog shows the fresh name and a retry uses the fresh revision.
   */
  renameConflict: { id: string } | null = null;
  #api: ApiClient;

  constructor(api: ApiClient, readonly userId: string) {
    this.#api = api;
    this.list = new OffsetListStore<Machine>(
      // An admin is listed every user's machines without userId: the own id keeps this page to the caller's.
      ({ limit, offset, signal }) => listMachines(api, { limit, offset, userId }, signal).then((items) => ({ items })),
      { pageSize: PAGE_SIZE, keyOf: (machine) => machine.id },
    );
    makeAutoObservable(this, { list: false, userId: false }, { autoBind: true });
  }

  load(): Promise<void> {
    return this.list.load();
  }

  /** The row as the list holds it now (fresh after a conflict reload). */
  machine(id: string): Machine | undefined {
    return this.list.items.find((item) => item.id === id);
  }

  async rename(machine: Machine, name: string): Promise<boolean> {
    this.renameConflict = null;
    const ok = await this.#run(machine, "rename", () => renameMachine(this.#api, machine, name.trim()));
    const failure = this.actionError?.error;
    if (!ok && failure instanceof ApiError && failure.status === 409) {
      await this.list.reload();
      runInAction(() => {
        this.actionError = null;
        this.renameConflict = { id: machine.id };
      });
    }
    return ok;
  }

  revoke(machine: Machine): Promise<boolean> {
    return this.#run(machine, "revoke", () => revokeMachine(this.#api, machine));
  }

  clearError() {
    this.actionError = null;
    this.renameConflict = null;
  }

  dispose() {
    this.list.dispose();
  }

  async #run(machine: Machine, action: MachineAction, call: () => Promise<Machine>): Promise<boolean> {
    if (this.busy) return false;
    this.busy = { id: machine.id, action };
    this.actionError = null;
    try {
      const updated = await call();
      runInAction(() => this.list.replace(machine.id, updated));
      return true;
    } catch (failure) {
      runInAction(() => {
        this.actionError = { id: machine.id, action, error: toLoadError(failure) };
      });
      return false;
    } finally {
      runInAction(() => {
        this.busy = null;
      });
    }
  }
}
