import { isRole } from "@/shared/config";
import type { Principal } from "../model/types";

/** `/v1/auth/me` answered something that is not a usable principal. */
export class InvalidPrincipalError extends Error {
  constructor(readonly field: string) {
    super(`the server's /v1/auth/me answer has no valid ${field}`);
    this.name = "InvalidPrincipalError";
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function requiredText(record: Record<string, unknown>, field: string): string {
  const value = record[field];
  if (typeof value !== "string" || value.trim() === "") throw new InvalidPrincipalError(`user.${field}`);
  return value;
}

/**
 * Validates the `/v1/auth/me` answer at the boundary and flattens it into
 * the console's Principal. A missing id or login, or a role the console does
 * not know, is an error: never a silent member. Unknown capability names are
 * kept as strings (the menu ignores them); non-strings are dropped.
 */
export function toPrincipal(me: unknown): Principal {
  if (!isRecord(me) || !isRecord(me.user)) throw new InvalidPrincipalError("user");
  const { user } = me;
  const id = requiredText(user, "id");
  const login = requiredText(user, "login");
  if (!isRole(user.role)) throw new InvalidPrincipalError("user.role");
  if (!Array.isArray(me.capabilities)) throw new InvalidPrincipalError("capabilities");
  const capabilities = me.capabilities.filter((name): name is string => typeof name === "string");
  const displayName = typeof user.displayName === "string" ? user.displayName.trim() : "";
  return { id, login, displayName, role: user.role, capabilities };
}

/** Same user with the same name, role and capabilities (order of capabilities ignored). */
export function samePrincipal(left: Principal, right: Principal): boolean {
  if (left.id !== right.id || left.role !== right.role || left.login !== right.login || left.displayName !== right.displayName) return false;
  // As sets, both ways: order and repeated names do not matter.
  const leftSet = new Set(left.capabilities);
  const rightSet = new Set(right.capabilities);
  return leftSet.size === rightSet.size && [...leftSet].every((name) => rightSet.has(name));
}
