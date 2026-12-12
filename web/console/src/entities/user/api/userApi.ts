import { expectBody, expectNoContent, type ApiClient, type components, type paths } from "@/shared/api";
import { isRole, type Role } from "@/shared/config";
import { InvalidAnswerError, fieldsOf, itemsOf, numberOf, textOf, timeOf, totalOf } from "@/shared/lib";

type ServerUser = components["schemas"]["User"];
type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Assert<T extends true> = T;
/** Fails typecheck when the console's roles and the server's user roles part. */
export type UserRolesMatchServer = Assert<Same<Role, NonNullable<ServerUser["role"]>>>;

/** Where an account signs in. */
export const AUTH_SOURCES = ["local", "oidc"] as const;
export type AuthSource = (typeof AUTH_SOURCES)[number];
export type AuthSourcesMatchServer = Assert<Same<AuthSource, NonNullable<ServerUser["authSource"]>>>;

/** The account states GET /v1/users filters by (`state=`). */
export const USER_STATES = ["enabled", "disabled"] as const;
export type UserState = (typeof USER_STATES)[number];
type ServerUserState = NonNullable<NonNullable<paths["/v1/users"]["get"]["parameters"]["query"]>["state"]>;
export type UserStatesMatchServer = Assert<Same<UserState, ServerUserState>>;
export const isUserState = (value: string): value is UserState => (USER_STATES as readonly string[]).includes(value);

/** Fails typecheck when a field the console reads leaves the server's User schema. */
export type UserFieldsMatchServer = Assert<Same<keyof User, keyof ServerUser>>;

/** A user account (GET /v1/users). */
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
  /** When the account was disabled; "" while it is enabled (the server omits the field then). */
  disabledAt: string;
}

/** A disabled account: every credential refuses, its data stays. */
export const isDisabled = (user: Pick<User, "disabledAt">): boolean => user.disabledAt !== "";

export function toUser(value: unknown): User {
  const raw = fieldsOf(value, () => new InvalidAnswerError("user"));
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("user");
  return {
    id, login: textOf(raw.login), displayName: textOf(raw.displayName), role: textOf(raw.role),
    authSource: textOf(raw.authSource), revision: numberOf(raw.revision), createdAt: timeOf(raw.createdAt), updatedAt: timeOf(raw.updatedAt),
    disabledAt: timeOf(raw.disabledAt),
  };
}

/**
 * Every account, unpaged (no `limit`: the server answers the whole list), for
 * pickers that offer all users. The users page pages with `searchUsers`.
 */
export async function listUsers(api: ApiClient, signal?: AbortSignal): Promise<User[]> {
  const body = await expectBody(api.GET("/v1/users", { signal }));
  return itemsOf(body, () => new InvalidAnswerError("user list")).map(toUser);
}

export interface UserQuery {
  /** Login or display name, case-insensitive substring (server side). */
  q?: string;
  role?: Role;
  state?: UserState;
  limit: number;
  offset: number;
}

/** One page of accounts and `total`, the number matching the filters before paging. */
export async function searchUsers(api: ApiClient, query: UserQuery, signal?: AbortSignal): Promise<{ items: User[]; total: number }> {
  const body = await expectBody(api.GET("/v1/users", {
    params: { query: { limit: query.limit, offset: query.offset, ...(query.q ? { q: query.q } : {}), ...(query.role ? { role: query.role } : {}), ...(query.state ? { state: query.state } : {}) } },
    signal,
  }));
  return { items: itemsOf(body, () => new InvalidAnswerError("user list")).map(toUser), total: totalOf(body, () => new InvalidAnswerError("user list")) };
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

/** Changes the role, pinned to the revision read (a concurrent change is 409 conflict). */
export async function changeUserRole(api: ApiClient, user: Pick<User, "id" | "revision">, role: Role): Promise<User> {
  const body = await expectBody(api.PATCH("/v1/users/{id}", {
    params: { path: { id: user.id } }, body: { role, ...(user.revision ? { revision: user.revision } : {}) },
  }));
  return toUser(body);
}

/**
 * Disables or enables the account, pinned to the revision read. Disabling
 * ends every sign-in of the user and makes every credential refuse; enabling
 * restores sign-in and the tokens not revoked, not the ended sessions. The
 * current state asked again is a no-op 200.
 */
export async function setUserDisabled(api: ApiClient, user: Pick<User, "id" | "revision">, disabled: boolean): Promise<User> {
  const init = { params: { path: { id: user.id } }, body: user.revision ? { revision: user.revision } : {} };
  const body = await expectBody(disabled ? api.POST("/v1/users/{id}/disable", init) : api.POST("/v1/users/{id}/enable", init));
  return toUser(body);
}

/** GET /v1/users/{id}/stats: the user's counts (the /v1/stats/mine shape) plus active machines. */
export interface UserStats {
  notes: number;
  decisions: number;
  attempts: number;
  handoffs: number;
  takeaways: number;
  takeawaysProposed: number;
  sessions: number;
  /** The start of the window `sessions` counts. */
  sessionsSince: string;
  machines: number;
}
type ServerUserStats = components["schemas"]["UserStats"];
export type UserStatsMatchServer = Assert<Same<Exclude<keyof UserStats, keyof ServerUserStats["records"]>, Exclude<keyof ServerUserStats, "records">>>;

const countOf = (value: unknown, what: string): number => {
  if (typeof value !== "number" || !Number.isInteger(value) || value < 0) throw new InvalidAnswerError(what);
  return value;
};

export function toUserStats(value: unknown): UserStats {
  const raw = fieldsOf(value, () => new InvalidAnswerError("user stats"));
  const records = fieldsOf(raw.records, () => new InvalidAnswerError("user stats"));
  return {
    notes: countOf(records.notes, "user stats"), decisions: countOf(records.decisions, "user stats"),
    attempts: countOf(records.attempts, "user stats"), handoffs: countOf(records.handoffs, "user stats"),
    takeaways: countOf(raw.takeaways, "user stats"), takeawaysProposed: countOf(raw.takeawaysProposed, "user stats"),
    sessions: countOf(raw.sessions, "user stats"), sessionsSince: timeOf(raw.sessionsSince), machines: countOf(raw.machines, "user stats"),
  };
}

/**
 * Another user's counts are an audited private read: the server may ask for
 * a reason (400 access_reason_required), writes one access-audit row, and
 * answers 503 audit_unavailable when it cannot. Own counts write no row.
 */
export async function getUserStats(api: ApiClient, id: string, headers: Record<string, string>, signal?: AbortSignal): Promise<UserStats> {
  return toUserStats(await expectBody(api.GET("/v1/users/{id}/stats", { params: { path: { id } }, headers, signal })));
}

/** Ends every login session of the user; their API tokens keep working. */
export async function revokeUserSessions(api: ApiClient, id: string): Promise<void> {
  await expectNoContent(api.POST("/v1/users/{id}/sessions/revoke", { params: { path: { id } } }));
}

/** A role the console knows, or null for a value from a newer server. */
export const knownRole = (role: string): Role | null => (isRole(role) ? role : null);

/** The name to show: the display name, else the login, else the id. */
export const userLabel = (user: Pick<User, "id" | "login" | "displayName">): string => user.displayName || user.login || user.id;
