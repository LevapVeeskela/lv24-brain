import { expectBody, expectNoContent, type ApiClient, type components, type paths } from "@/shared/api";
import { InvalidAnswerError, boolOf, fieldsOf, itemsOf, numberOf, textOf, timeOf, totalOf } from "@/shared/lib";

type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Assert<T extends true> = T;

/** A user's role inside a restricted project; a global viewer stays read-only whatever it is (S4). */
export const PROJECT_ROLES = ["viewer", "member", "maintainer"] as const;
export type ProjectRole = (typeof PROJECT_ROLES)[number];
type ServerMemberRole = paths["/v1/projects/{id}/members/{user}"]["put"]["requestBody"]["content"]["application/json"]["role"];
export type ProjectRolesMatchServer = Assert<Same<ProjectRole, ServerMemberRole>>;

export const isProjectRole = (value: string): value is ProjectRole => (PROJECT_ROLES as readonly string[]).includes(value);

/** A project as the admin pages list it (GET /v1/projects). */
export interface ProjectSummary {
  id: string;
  name: string;
  kind: string;
  /** Only members and admins can access it. */
  restricted: boolean;
  revision: number;
  updatedAt: string;
}

export interface ProjectMember {
  userId: string;
  login: string;
  /** A known project role; another value stays as written. */
  role: string;
  createdAt: string;
  updatedAt: string;
}

type ServerMember = components["schemas"]["ProjectMember"];
type ServerAccess = components["schemas"]["ProjectAccess"];
/** Fails typecheck when a member field the console reads leaves the server's ProjectMember schema. */
export type ProjectMemberMatchesServer = Assert<Same<keyof ProjectMember, Exclude<keyof ServerMember, "projectId">>>;
/** `members` is the schema's `items`. */
export type ProjectAccessMatchesServer = Assert<Same<Exclude<keyof ProjectAccess, "members"> | "items", keyof ServerAccess>>;

/** GET /v1/projects/{id}/members: the restriction flag and the members. */
export interface ProjectAccess {
  projectId: string;
  restricted: boolean;
  members: ProjectMember[];
}

export function toProjectSummary(value: unknown): ProjectSummary {
  const raw = fieldsOf(value, () => new InvalidAnswerError("project"));
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("project");
  return {
    id, name: textOf(raw.name) || id, kind: textOf(raw.kind), restricted: boolOf(raw.restricted),
    revision: numberOf(raw.revision), updatedAt: timeOf(raw.updatedAt),
  };
}

function toMember(value: unknown): ProjectMember {
  const raw = fieldsOf(value, () => new InvalidAnswerError("project member"));
  const userId = textOf(raw.userId);
  if (!userId) throw new InvalidAnswerError("project member");
  return { userId, login: textOf(raw.login), role: textOf(raw.role), createdAt: timeOf(raw.createdAt), updatedAt: timeOf(raw.updatedAt) };
}

export function toProjectAccess(value: unknown): ProjectAccess {
  const raw = fieldsOf(value, () => new InvalidAnswerError("project access"));
  return {
    projectId: textOf(raw.projectId), restricted: boolOf(raw.restricted),
    members: itemsOf(raw, () => new InvalidAnswerError("project access")).map(toMember),
  };
}

/** Every project the caller can read, unpaged (no `limit`); an admin reads every project. */
export async function listProjectSummaries(api: ApiClient, signal?: AbortSignal): Promise<ProjectSummary[]> {
  const body = await expectBody(api.GET("/v1/projects", { signal }));
  return itemsOf(body, () => new InvalidAnswerError("project list")).map(toProjectSummary);
}

/**
 * Projects matching `q` (id or name, case-insensitive substring) and `total`
 * before paging; without `limit` the server answers every match.
 */
export async function searchProjects(
  api: ApiClient, query: { q?: string; access?: "restricted" | "open"; limit?: number; offset?: number }, signal?: AbortSignal,
): Promise<{ items: ProjectSummary[]; total: number }> {
  const body = await expectBody(api.GET("/v1/projects", {
    params: { query: { ...(query.limit !== undefined ? { limit: query.limit } : {}), ...(query.offset ? { offset: query.offset } : {}), ...(query.q ? { q: query.q } : {}), ...(query.access ? { access: query.access } : {}) } },
    signal,
  }));
  const invalid = () => new InvalidAnswerError("project list");
  return { items: itemsOf(body, invalid).map(toProjectSummary), total: totalOf(body, invalid) };
}

export async function getProjectSummary(api: ApiClient, id: string, signal?: AbortSignal): Promise<ProjectSummary> {
  return toProjectSummary(await expectBody(api.GET("/v1/projects/{id}", { params: { path: { id } }, signal })));
}

export async function getProjectAccess(api: ApiClient, id: string, signal?: AbortSignal): Promise<ProjectAccess> {
  return toProjectAccess(await expectBody(api.GET("/v1/projects/{id}/members", { params: { path: { id } }, signal })));
}

/** Adds the user or changes their role; adding the first member restricts the project. */
export async function putProjectMember(api: ApiClient, projectId: string, userId: string, role: ProjectRole): Promise<void> {
  await expectBody(api.PUT("/v1/projects/{id}/members/{user}", { params: { path: { id: projectId, user: userId } }, body: { role } }));
}

/** Removes the membership; the project stays restricted without members. */
export async function removeProjectMember(api: ApiClient, projectId: string, userId: string): Promise<void> {
  await expectNoContent(api.DELETE("/v1/projects/{id}/members/{user}", { params: { path: { id: projectId, user: userId } } }));
}

/** Restricts the project or reopens it; reopening one that still has members is 409. */
export async function setProjectRestricted(api: ApiClient, projectId: string, restricted: boolean): Promise<ProjectAccess> {
  return toProjectAccess(await expectBody(api.PUT("/v1/projects/{id}/access", { params: { path: { id: projectId } }, body: { restricted } })));
}
