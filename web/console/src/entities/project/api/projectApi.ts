import { expectBody, expectNoContent, type ApiClient, type paths } from "@/shared/api";
import { InvalidAnswerError, boolOf, fieldsOf, itemsOf, numberOf, textOf, timeOf } from "@/shared/lib";

type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Assert<T extends true> = T;

/** A user's role inside a restricted project; it never raises the global role (S4). */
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

/** The projects the caller can read; an admin reads every project. The server pages nothing here. */
export async function listProjectSummaries(api: ApiClient, signal?: AbortSignal): Promise<ProjectSummary[]> {
  const body = await expectBody(api.GET("/v1/projects", { signal }));
  return itemsOf(body, () => new InvalidAnswerError("project list")).map(toProjectSummary);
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
