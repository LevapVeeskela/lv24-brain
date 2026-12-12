import { actionBound, computed, makeObservable, observable } from "mobx";
import { expectBody, type ApiClient } from "@/shared/api";
import { ResourceStore } from "@/shared/lib";
import { listProjects, type ProjectRef } from "@/entities/record";
import { ADMIN_KINDS, GraphStore, type GraphQuery } from "@/widgets/graph";

export type ScopeKind = "org" | "project" | "user";

export interface UserRef {
  id: string;
  name: string;
  login: string;
}

/** `GET /v1/users` (admin): `{items:[User]}`; rows without an id are skipped. */
export async function listUsers(api: ApiClient, signal?: AbortSignal): Promise<UserRef[]> {
  const body = await expectBody(api.GET("/v1/users", { signal }));
  const items = body !== null && typeof body === "object" && "items" in body && Array.isArray(body.items) ? body.items : [];
  const users: UserRef[] = [];
  for (const item of items) {
    if (item === null || typeof item !== "object") continue;
    const raw = item as Record<string, unknown>;
    const id = typeof raw.id === "string" ? raw.id : "";
    if (!id) continue;
    const login = typeof raw.login === "string" ? raw.login : id;
    const name = typeof raw.displayName === "string" && raw.displayName ? raw.displayName : login;
    users.push({ id, name, login });
  }
  return users.sort((a, b) => a.name.localeCompare(b.name));
}

/** Splits a scope parameter into its kind and id (`org` when absent or malformed). */
export function parseScope(scope: string): { kind: ScopeKind; id: string } {
  if (scope.startsWith("project:")) return { kind: "project", id: scope.slice("project:".length) };
  if (scope.startsWith("user:")) return { kind: "user", id: scope.slice("user:".length) };
  return { kind: "org", id: "" };
}

/** The scope parameter; the organisation is the store's default scope, so it is left out of the URL. */
export function scopeOf(kind: ScopeKind, id: string): string {
  return kind === "org" ? "" : `${kind}:${id}`;
}

/**
 * The organisation graph: the graph widget's store plus the scope switch and
 * the lists it picks from. A project or user scope is requested only once
 * its id is chosen; until then the previous answer stays.
 *
 * Another user's graph is never read on its own: a reload, a pasted link, a
 * history entry or a pick in the user list only holds the scope, and the read
 * (which writes a row into that user's access log) happens when the admin
 * presses "Show this user's graph". The admin's own id is their own graph,
 * which the server serves as `me` without an audit row.
 */
export class AdminGraphStore {
  readonly graph: GraphStore;
  readonly users: ResourceStore<UserRef[]>;
  readonly projects: ResourceStore<ProjectRef[]>;
  /** The signed-in admin's user id (read when needed: the session may still be starting). */
  readonly #selfId: () => string;
  scopeKind: ScopeKind;
  /** The id typed or picked for the project or user scope. */
  scopeId: string;

  constructor(api: ApiClient, query: GraphQuery, selfId: () => string) {
    const scope = parseScope(query.scope);
    this.#selfId = selfId;
    this.scopeKind = scope.kind;
    this.scopeId = scope.id;
    this.graph = new GraphStore(api, { ...query, scope: scopeOf(scope.kind, scope.id) }, {
      defaultScope: "org", kinds: ADMIN_KINDS,
      needsConfirmation: (value) => {
        const target = parseScope(value);
        return target.kind === "user" && target.id !== selfId();
      },
    });
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    this.projects = new ResourceStore((signal) => listProjects(api, signal));
    makeObservable(this, {
      scopeKind: observable, scopeId: observable, userScope: computed, ownGraph: computed, scopedUser: computed,
      userGraphShown: computed,
      setScopeKind: actionBound, setScopeId: actionBound, syncFrom: actionBound, load: actionBound, dispose: actionBound,
    });
  }

  /** The view is (or will be, once an id is chosen) another user's graph. */
  get userScope(): boolean {
    return this.scopeKind === "user" && !this.ownGraph;
  }

  /** The user scope names the admin themself: their own graph, not audited. */
  get ownGraph(): boolean {
    const scope = parseScope(this.graph.query.scope);
    return scope.kind === "user" && scope.id === this.#selfId();
  }

  /** The shown answer is the named user's graph (their access log has the row). */
  get userGraphShown(): boolean {
    const graph = this.graph;
    return this.scopedUser !== null && graph.graph.view === "ready" && graph.loadedScope === graph.scope && !graph.held;
  }

  /** Another user whose graph is requested, when the scope names one. */
  get scopedUser(): UserRef | null {
    const scope = parseScope(this.graph.query.scope);
    if (scope.kind !== "user" || scope.id === this.#selfId()) return null;
    return this.users.value?.find((user) => user.id === scope.id) ?? { id: scope.id, name: scope.id, login: scope.id };
  }

  setScopeKind(kind: ScopeKind): void {
    this.scopeKind = kind;
    this.scopeId = "";
    if (kind === "org") this.graph.setScope("");
  }

  setScopeId(id: string): void {
    this.scopeId = id.trim();
    if (this.scopeKind !== "org" && this.scopeId) this.graph.setScope(scopeOf(this.scopeKind, this.scopeId));
  }

  /** The URL changed (back, forward, a link): scope switch and graph follow it. */
  syncFrom(query: GraphQuery): void {
    const scope = parseScope(query.scope);
    const next = scopeOf(scope.kind, scope.id);
    // Our own URL write after a switch to a scope without an id yet: keep the switch.
    if (next !== this.graph.query.scope) {
      this.scopeKind = scope.kind;
      this.scopeId = scope.id;
    }
    this.graph.syncFrom({ ...query, scope: next });
  }

  load(): void {
    void this.graph.load();
    void this.projects.load();
    void this.users.load();
  }

  dispose(): void {
    this.graph.dispose();
    this.users.dispose();
    this.projects.dispose();
  }
}
