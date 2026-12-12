import { expectBody, expectNoContent, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, fieldsOf, itemsOf, textOf, textsOf, timeOf } from "@/shared/lib";

/** An API token as `GET /v1/tokens` lists it (the secret itself is never listed). */
export interface ApiTokenRow {
  id: string;
  name: string;
  role: string;
  /** The first characters of the secret, to recognise it. */
  prefix: string;
  createdAt: string;
  expiresAt: string;
  lastUsedAt: string;
  revokedAt: string;
  /** Empty: the token carries its full role. */
  scopes: string[];
  /** Empty: every project the owner can reach. */
  projectIds: string[];
  /** Set for a machine's token: revoking the machine revokes it. */
  machineId: string;
}

export function toApiTokenRow(value: unknown): ApiTokenRow {
  const raw = fieldsOf(value, () => new InvalidAnswerError("api token"));
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("api token");
  return {
    id, name: textOf(raw.name), role: textOf(raw.role), prefix: textOf(raw.prefix), createdAt: timeOf(raw.createdAt),
    expiresAt: timeOf(raw.expiresAt), lastUsedAt: timeOf(raw.lastUsedAt), revokedAt: timeOf(raw.revokedAt),
    scopes: textsOf(raw.scopes), projectIds: textsOf(raw.projectIds), machineId: textOf(raw.machineId),
  };
}

export type TokenState = "active" | "expired" | "revoked";

export function tokenState(token: ApiTokenRow, now: number = Date.now()): TokenState {
  if (token.revokedAt) return "revoked";
  if (token.expiresAt && Date.parse(token.expiresAt) <= now) return "expired";
  return "active";
}

/** Scopes the form offers; the server refuses a scope above the token's role. */
export const TOKEN_SCOPES = ["read", "write", "admin"] as const;
export type TokenScope = (typeof TOKEN_SCOPES)[number];
/** Days to expiry the form offers; 0 is "never". The server accepts 1-3650. */
export const EXPIRY_CHOICES = [7, 30, 90, 365, 0] as const;
export const MAX_TOKEN_NAME_LENGTH = 100;
export const MAX_TOKEN_PROJECTS = 100;

export interface NewToken {
  name: string;
  /** 0: never expires. */
  expiresInDays: number;
  /** Empty: unscoped (the token carries the owner's full role). */
  scopes: readonly TokenScope[];
  /** Empty: not limited to projects. */
  projectIds: readonly string[];
}

/** Why the form is refused before a request; null when it may be sent. */
export function newTokenProblem(token: NewToken): "nameEmpty" | "nameTooLong" | "tooManyProjects" | null {
  const name = token.name.trim();
  if (!name) return "nameEmpty";
  if ([...name].length > MAX_TOKEN_NAME_LENGTH) return "nameTooLong";
  if (token.projectIds.length > MAX_TOKEN_PROJECTS) return "tooManyProjects";
  return null;
}

/** Every token of the caller, newest first, revoked ones included (the API pages nothing here). */
export async function listTokens(api: ApiClient, signal?: AbortSignal): Promise<ApiTokenRow[]> {
  const body = await expectBody(api.GET("/v1/tokens", { signal }));
  return itemsOf(body, () => new InvalidAnswerError("token list")).map(toApiTokenRow);
}

/**
 * The server answered the create with success but its answer held no
 * readable secret: the token may exist, and nobody can see its secret.
 */
export class UncertainTokenError extends Error {
  constructor() {
    super("the token may have been created, but its secret could not be read");
    this.name = "UncertainTokenError";
  }
}

/**
 * Creates a token. The secret comes back once, in this answer only: the
 * caller hands it to the dialog that shows it and keeps no other copy. The
 * secret is read first: a row the parser refuses comes back as null, so the
 * secret is never lost to it.
 */
export async function createToken(api: ApiClient, token: NewToken): Promise<{ secret: string; row: ApiTokenRow | null }> {
  const body = await expectBody(api.POST("/v1/tokens", {
    body: {
      name: token.name.trim(),
      ...(token.expiresInDays > 0 ? { expiresInDays: token.expiresInDays } : {}),
      ...(token.scopes.length > 0 ? { scopes: [...token.scopes] } : {}),
      ...(token.projectIds.length > 0 ? { projectIds: [...token.projectIds] } : {}),
    },
  }));
  const raw = fieldsOf(body, () => new UncertainTokenError());
  const secret = textOf(raw.token);
  if (!secret) throw new UncertainTokenError();
  let row: ApiTokenRow | null = null;
  try {
    row = toApiTokenRow(raw.apiToken);
  } catch {
    row = null;
  }
  return { secret, row };
}

export async function revokeToken(api: ApiClient, id: string): Promise<void> {
  await expectNoContent(api.DELETE("/v1/tokens/{id}", { params: { path: { id } } }));
}
