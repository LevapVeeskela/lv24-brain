import { makeAutoObservable, runInAction } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore, toLoadError } from "@/shared/lib";
import { listProjects, type ProjectRef } from "@/entities/record";
import { UncertainTokenError, createToken, listTokens, revokeToken, type ApiTokenRow, type NewToken } from "./tokens";

/**
 * The caller's API tokens. The list is one answer (the API does not page
 * tokens); it still goes through OffsetListStore so rows update in place.
 *
 * The store never holds a token's secret: `create` returns it to the dialog
 * that shows it and only the new row is kept here.
 */
export class TokensStore {
  readonly list: OffsetListStore<ApiTokenRow>;
  readonly projects: ResourceStore<ProjectRef[]>;
  creating = false;
  createError: unknown = null;
  revoking: string | null = null;
  revokeError: { id: string; error: unknown } | null = null;
  #api: ApiClient;

  constructor(api: ApiClient) {
    this.#api = api;
    this.list = new OffsetListStore<ApiTokenRow>(
      // `total` is the whole answer, so there is never a next page.
      ({ signal }) => listTokens(api, signal).then((items) => ({ items, total: items.length })),
      { pageSize: PAGE_SIZE, keyOf: (token) => token.id },
    );
    this.projects = new ResourceStore((signal) => listProjects(api, signal));
    makeAutoObservable(this, { list: false, projects: false }, { autoBind: true });
  }

  async load(): Promise<void> {
    await Promise.all([this.list.load(), this.projects.load()]);
  }

  /** The secret on success (for the dialog's state only), null on failure (see `createError`). */
  async create(token: NewToken): Promise<string | null> {
    if (this.creating) return null;
    this.creating = true;
    this.createError = null;
    try {
      const { secret, row } = await createToken(this.#api, token);
      // The row is unreadable: show the secret anyway and read the list again.
      if (row) runInAction(() => this.list.prepend(row));
      else void this.list.reload();
      return secret;
    } catch (failure) {
      runInAction(() => {
        this.createError = toLoadError(failure);
      });
      // A success without a readable secret: the token may exist; the list shows it.
      if (failure instanceof UncertainTokenError) void this.list.reload();
      return null;
    } finally {
      runInAction(() => {
        this.creating = false;
      });
    }
  }

  /** Revoked tokens stay listed (with their revocation time) after the next load; the row is marked at once. */
  async revoke(token: ApiTokenRow): Promise<boolean> {
    if (this.revoking) return false;
    this.revoking = token.id;
    this.revokeError = null;
    try {
      await revokeToken(this.#api, token.id);
      runInAction(() => this.list.replace(token.id, { ...token, revokedAt: new Date().toISOString() }));
      return true;
    } catch (failure) {
      runInAction(() => {
        this.revokeError = { id: token.id, error: toLoadError(failure) };
      });
      return false;
    } finally {
      runInAction(() => {
        this.revoking = null;
      });
    }
  }

  clearErrors() {
    this.createError = null;
    this.revokeError = null;
  }

  projectName(id: string): string {
    return this.projects.value?.find((project) => project.id === id)?.name ?? id;
  }

  dispose() {
    this.list.dispose();
    this.projects.dispose();
  }
}
