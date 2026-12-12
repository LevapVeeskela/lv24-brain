import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, type ApiClient } from "@/shared/api";
import { ResourceStore, toLoadError } from "@/shared/lib";
import {
  getProjectAccess, getProjectSummary, putProjectMember, removeProjectMember, setProjectRestricted,
  type ProjectAccess, type ProjectRole, type ProjectSummary,
} from "@/entities/project";
import { listUsers, userLabel, type User } from "@/entities/user";

/** Where an action's failure is shown: the access card, the add form, or a member's row. */
export type ProjectActionTarget = "access" | "add" | `member:${string}`;

/**
 * An action's result: `done`; `applied` (the server made the change but the
 * access record could not be read again: the page says so and offers a
 * reload); `failed` (nothing changed as far as the page knows: the dialog
 * stays open with the error).
 */
export type ProjectActionResult = "done" | "applied" | "failed";

/**
 * `/admin/projects/:id`: the project, its restriction and members, and the
 * user list the add form picks from. After a membership change the access
 * record is read again (adding the first member restricts the project).
 */
export class AdminProjectDetailStore {
  readonly project: ResourceStore<ProjectSummary>;
  readonly access: ResourceStore<ProjectAccess>;
  readonly users: ResourceStore<User[]>;
  busy: ProjectActionTarget | null = null;
  failure: { target: ProjectActionTarget; error: unknown } | null = null;
  /** The last change was applied, but the access record could not be read again. */
  applied: ProjectActionTarget | null = null;
  #api: ApiClient;

  constructor(api: ApiClient, readonly id: string) {
    this.#api = api;
    this.project = new ResourceStore((signal) => getProjectSummary(api, id, signal));
    this.access = new ResourceStore((signal) => getProjectAccess(api, id, signal));
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    makeAutoObservable(this, { project: false, access: false, users: false, id: false }, { autoBind: true });
  }

  get restricted(): boolean {
    return this.access.value?.restricted ?? this.project.value?.restricted ?? false;
  }

  get memberIds(): ReadonlySet<string> {
    return new Set((this.access.value?.members ?? []).map((member) => member.userId));
  }

  /** The account behind a member or a picked id, when the user list is loaded. */
  userOf(userId: string): User | undefined {
    return this.users.value?.find((item) => item.id === userId);
  }

  userName(userId: string, login = ""): string {
    const user = this.userOf(userId);
    return user ? userLabel(user) : login || userId;
  }

  errorOf(target: ProjectActionTarget): unknown {
    return this.failure?.target === target ? this.failure.error : null;
  }

  /** The server refused to reopen a project that still has members (409). */
  get reopenRefused(): boolean {
    const error = this.errorOf("access");
    return error instanceof ApiError && error.status === 409;
  }

  async load(): Promise<void> {
    await Promise.all([this.project.load(), this.access.load(), this.users.load()]);
  }

  clearError() {
    this.failure = null;
    this.applied = null;
  }

  /**
   * Reads the access record again before a decision that depends on it (the
   * first-member warning); null when that read failed (shown at `target`).
   */
  async freshAccess(target: ProjectActionTarget): Promise<ProjectAccess | null> {
    this.failure = null;
    await this.access.reload();
    const error = this.access.refreshError;
    if (error !== null && error !== undefined) {
      runInAction(() => {
        this.failure = { target, error };
      });
      return null;
    }
    return this.access.value ?? null;
  }

  setRestricted(restricted: boolean): Promise<ProjectActionResult> {
    return this.#run("access", async () => {
      const access = await setProjectRestricted(this.#api, this.id, restricted);
      runInAction(() => this.access.set(access));
      return true;
    });
  }

  addMember(userId: string, role: ProjectRole): Promise<ProjectActionResult> {
    return this.#run("add", () => putProjectMember(this.#api, this.id, userId, role).then(this.#reread));
  }

  changeMemberRole(userId: string, role: ProjectRole): Promise<ProjectActionResult> {
    return this.#run(`member:${userId}`, () => putProjectMember(this.#api, this.id, userId, role).then(this.#reread));
  }

  removeMember(userId: string): Promise<ProjectActionResult> {
    return this.#run(`member:${userId}`, () => removeProjectMember(this.#api, this.id, userId).then(this.#reread));
  }

  /** After a write: the access record read again; false when that read failed (the write still stands). */
  #reread = async (): Promise<boolean> => {
    await this.access.reload();
    const error = this.access.refreshError;
    return error === null || error === undefined;
  };

  dispose() {
    this.project.dispose();
    this.access.dispose();
    this.users.dispose();
  }

  /** `call` resolves false when the write was applied but its re-read failed. */
  async #run(target: ProjectActionTarget, call: () => Promise<boolean>): Promise<ProjectActionResult> {
    if (this.busy) return "failed";
    this.busy = target;
    this.failure = null;
    this.applied = null;
    try {
      const reread = await call();
      if (reread) return "done";
      runInAction(() => {
        this.applied = target;
      });
      return "applied";
    } catch (error) {
      runInAction(() => {
        this.failure = { target, error: toLoadError(error) };
      });
      return "failed";
    } finally {
      runInAction(() => {
        this.busy = null;
      });
    }
  }
}
