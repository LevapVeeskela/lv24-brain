import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import type { Role } from "@/shared/config";
import { toLoadError } from "@/shared/lib";
import { changeUserRole, createUser, getUser, revokeUserSessions, setUserDisabled, type NewUser, type User } from "@/entities/user";

export type UserAction = "create" | "role" | "revoke" | "disable" | "enable";
/** Writes pinned to the revision read: a 409 conflict re-reads the user for a second confirmation. */
const PINNED: readonly UserAction[] = ["role", "disable", "enable"];
/** What `onChanged` hears: an action's answer, or a user read again after a stale write. */
export type UserChange = UserAction | "refresh";

/**
 * The user actions of the admin pages, one at a time. A success hands the
 * server's answer to `onChanged`; a failure is kept for the open dialog. A
 * password typed for a new account is passed through and kept nowhere.
 */
export class UserActions {
  busy: UserAction | null = null;
  /** `refreshed`: the write was stale (409 conflict) and the user was read again for the open dialog. */
  failure: { action: UserAction; userId: string; error: unknown; refreshed: boolean } | null = null;
  /** The last finished action, for the page's status line. */
  done: { action: UserAction; user: User } | null = null;
  #api: ApiClient;
  #onChanged: (user: User, change: UserChange) => void;

  constructor(api: ApiClient, onChanged: (user: User, change: UserChange) => void) {
    this.#api = api;
    this.#onChanged = onChanged;
    makeAutoObservable(this, {}, { autoBind: true });
  }

  errorOf(action: UserAction, userId = ""): unknown {
    return this.failure?.action === action && this.failure.userId === userId ? this.failure.error : null;
  }

  /** Whether the open dialog shows values read again after a stale write. */
  refreshedOf(action: UserAction, userId = ""): boolean {
    return this.failure?.action === action && this.failure.userId === userId && this.failure.refreshed;
  }

  clear() {
    this.failure = null;
  }

  create(user: NewUser): Promise<User | null> {
    return this.#run("create", "", () => createUser(this.#api, user));
  }

  changeRole(user: User, role: Role): Promise<User | null> {
    return this.#run("role", user.id, () => changeUserRole(this.#api, user, role));
  }

  /** Disables or enables the account (the dialog said what that does). */
  setDisabled(user: User, disabled: boolean): Promise<User | null> {
    return this.#run(disabled ? "disable" : "enable", user.id, () => setUserDisabled(this.#api, user, disabled));
  }

  revokeSessions(user: User): Promise<User | null> {
    return this.#run("revoke", user.id, () => revokeUserSessions(this.#api, user.id).then(() => user));
  }

  /** Reads the user again after a stale write; the dialog then shows the current values. */
  async #refresh(userId: string): Promise<boolean> {
    try {
      const fresh = await getUser(this.#api, userId);
      runInAction(() => this.#onChanged(fresh, "refresh"));
      return true;
    } catch {
      return false;
    }
  }

  async #run(action: UserAction, userId: string, call: () => Promise<User>): Promise<User | null> {
    if (this.busy) return null;
    this.busy = action;
    this.failure = null;
    this.done = null;
    try {
      const user = await call();
      runInAction(() => {
        this.done = { action, user };
        this.#onChanged(user, action);
      });
      return user;
    } catch (error) {
      const failure = toLoadError(error);
      const refreshed = PINNED.includes(action) && isStale(failure) ? await this.#refresh(userId) : false;
      runInAction(() => {
        this.failure = { action, userId, error: failure, refreshed };
      });
      return null;
    } finally {
      runInAction(() => {
        this.busy = null;
      });
    }
  }
}

/** A write refused because the row changed since it was read (not a last-admin rule). */
const isStale = (error: unknown) => error instanceof ApiError && error.status === 409 && error.code === "conflict";
