import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, isRefusal, needsAccessReason, type ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore } from "@/shared/lib";
import { accessReasonHeaders } from "@/entities/record";
import { listMachines, type Machine } from "@/entities/machine";
import { getUser, getUserStats, type User, type UserStats } from "@/entities/user";
import { UserActions } from "./UserActions";

/** The server answered an audited read it could not record: 503 audit_unavailable. */
export const isAuditUnavailable = (error: unknown) => error instanceof ApiError && error.status === 503 && error.code === "audit_unavailable";

/**
 * `/admin/users/:id`: the account, its machines, its knowledge counts and the
 * user actions. The counts of another user are an audited private read
 * (GET /v1/users/{id}/stats writes an access-audit row): nothing is read
 * until the admin asks (`showStats`), and a reason is sent when the server
 * requires one. The viewer's own counts are read at once and write no row.
 */
export class AdminUserDetailStore {
  readonly user: ResourceStore<User>;
  readonly machines: OffsetListStore<Machine>;
  readonly stats: ResourceStore<UserStats>;
  readonly actions: UserActions;
  /** The admin asked for another user's counts; always true for the viewer's own. */
  statsReleased: boolean;
  /** The reason given for the audited read; lives in this page instance only. */
  statsReason = "";
  /** The server asked for a reason for this read (observable: the dialog phase depends on it). */
  statsAskedForReason = false;

  constructor(api: ApiClient, readonly id: string, readonly self: boolean) {
    this.statsReleased = self;
    this.user = new ResourceStore((signal) => getUser(api, id, signal));
    this.machines = new OffsetListStore<Machine>(
      ({ limit, offset, signal }) => listMachines(api, { limit, offset, userId: id }, signal).then((items) => ({ items })),
      { pageSize: PAGE_SIZE, keyOf: (machine) => machine.id },
    );
    this.stats = new ResourceStore((signal) => getUserStats(api, id, accessReasonHeaders(this.statsReason || undefined), signal));
    this.actions = new UserActions(api, (user, action) => {
      if (action !== "create" && action !== "revoke") this.user.set(user);
    });
    makeAutoObservable(this, { user: false, machines: false, stats: false, actions: false, id: false, self: false }, { autoBind: true });
  }

  async load(): Promise<void> {
    await Promise.all([this.user.load(), this.machines.load(), this.statsReleased ? this.#readStats() : Promise.resolve()]);
  }

  /** The admin confirmed the audited read of another user's counts. */
  showStats(): Promise<void> {
    this.statsReleased = true;
    return this.#readStats();
  }

  /** Reads again with the reason the admin gave (sent percent-encoded). */
  readStatsWithReason(reason: string): Promise<void> {
    this.statsReason = reason;
    return this.#readStats();
  }

  /**
   * The reason phase: the server asked for a reason and has neither answered
   * the counts nor refused (403/404) since. The dialog stays mounted through
   * the read (busy) and through a failure, so the typed reason is kept.
   */
  get statsReasonPending(): boolean {
    const { view, error } = this.stats;
    if (needsAccessReason(error)) return true;
    return this.statsAskedForReason && view !== "ready" && !(view === "error" && isRefusal(error));
  }

  /** Why the last read with a reason failed, shown inside the still-open dialog. */
  get statsReasonError(): unknown {
    const { view, error } = this.stats;
    return this.statsReasonPending && view === "error" && !needsAccessReason(error) ? error : null;
  }

  dispose() {
    this.user.dispose();
    this.machines.dispose();
    this.stats.dispose();
  }

  async #readStats(): Promise<void> {
    await this.stats.load();
    runInAction(() => {
      if (needsAccessReason(this.stats.error)) this.statsAskedForReason = true;
    });
  }
}
