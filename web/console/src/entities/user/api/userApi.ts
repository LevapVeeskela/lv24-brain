import { expectBody, expectNoContent, type ApiClient, type components } from "@/shared/api";
import { isRole, type Role } from "@/shared/config";
import { InvalidAnswerError, fieldsOf, itemsOf, numberOf, textOf, timeOf } from "@/shared/lib";

type ServerUser = components["schemas"]["User"];
type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Assert<T extends true> = T;
/** Fails typecheck when the console's roles and the server's user roles part. */
export type UserRolesMatchServer = Assert<Same<Role, NonNullable<ServerUser["role"]>>>;

/** Where an account signs in. */
export const AUTH_SOURCES = ["local", "oidc"] as const;
export type AuthSource = (typeof AUTH_SOURCES)[number];
export type AuthSourcesMatchServer = Assert<Same<AuthSource, NonNullable<ServerUser["authSource"]>>>;

/** A user account (GET /v1/users). The server stores no disabled state. */
export interface User {
  id: string;
  login: string;
  displayName: string;
  /** A known role; another value from a newer server stays as written and is shown as such. */
  role: string;
  authSource: string;
  revision: number;
  createdAt: string;
  updatedAt: string;
}

export function toUser(value: unknown): User {
  const raw = fieldsOf(value, () => new InvalidAnswerError("user"));
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("user");
  return {
    id, login: textOf(raw.login), displayName: textOf(raw.displayName), role: textOf(raw.role),
    authSource: textOf(raw.authSource), revision: numberOf(raw.revision), createdAt: timeOf(raw.createdAt), updatedAt: timeOf(raw.updatedAt),
  };
}

/** Every account; the server pages and filters nothing here. */
export async function listUsers(api: ApiClient, signal?: AbortSignal): Promise<User[]> {
  const body = await expectBody(api.GET("/v1/users", { signal }));
  return itemsOf(body, () => new InvalidAnswerError("user list")).map(toUser);
}

export async function getUser(api: ApiClient, id: string, signal?: AbortSignal): Promise<User> {
  return toUser(await expectBody(api.GET("/v1/users/{id}", { params: { path: { id } }, signal })));
}

export interface NewUser {
  login: string;
  displayName: string;
  role: Role;
  authSource: AuthSource;
  /** Only for a local account; the server checks its length. */
  password?: string;
}

/** Creates the account; the password is sent once and kept nowhere. */
export async function createUser(api: ApiClient, user: NewUser): Promise<User> {
  const body = await expectBody(api.POST("/v1/users", {
    body: {
      login: user.login, role: user.role, authSource: user.authSource,
      ...(user.displayName ? { displayName: user.displayName } : {}),
      ...(user.authSource === "local" && user.password !== undefined ? { password: user.password } : {}),
    },
  }));
  return toUser(body);
}

/**
 * Changes the role, pinned to the revision read (a concurrent change is 409
 * conflict). openapi.json declares no request body for this PATCH, so the
 * typed client cannot express it; the body is the handler's updateUserRequest.
 */
export async function changeUserRole(api: ApiClient, user: Pick<User, "id" | "revision">, role: Role): Promise<User> {
  const patch: { role: Role; revision?: number } = { role, ...(user.revision ? { revision: user.revision } : {}) };
  const body = await expectBody(api.PATCH("/v1/users/{id}", { params: { path: { id: user.id } }, body: patch as never }));
  return toUser(body);
}

/** Ends every login session of the user; their API tokens keep working. */
export async function revokeUserSessions(api: ApiClient, id: string): Promise<void> {
  await expectNoContent(api.POST("/v1/users/{id}/sessions/revoke", { params: { path: { id } } }));
}

/** A role the console knows, or null for a value from a newer server. */
export const knownRole = (role: string): Role | null => (isRole(role) ? role : null);

/** The name to show: the display name, else the login, else the id. */
export const userLabel = (user: Pick<User, "id" | "login" | "displayName">): string => user.displayName || user.login || user.id;
