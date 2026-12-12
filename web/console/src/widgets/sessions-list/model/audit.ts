/**
 * The audited-read confirmation of a sessions list that shows other users'
 * sessions. It covers exactly one target (one user, or every user) and is kept
 * only in the browser history of the list entry, never in web storage: the
 * entry's own state after the admin confirms, the row link's state, and the
 * detail's back link back to the list.
 */

/** The history-state key of a confirmation. */
export const AUDIT_STATE = "sessions-list-audit";

/** The target of "every user": no user id is "*". */
export const EVERY_USER = "*";

export interface AuditConfirmation {
  /** A user id, or EVERY_USER. */
  target: string;
  /** The list address the admin confirmed (`location.search`): a reload keeps it only for the same filters. */
  search: string;
}

/** The audited target of a user filter value ("" is every user). */
export const auditTarget = (user: string): string => user || EVERY_USER;

/** `location.search` of an address written with `setSearchParams(record)`. */
export function searchOf(query: Record<string, string>): string {
  const text = new URLSearchParams(query).toString();
  return text ? `?${text}` : "";
}

function isConfirmation(value: unknown): value is AuditConfirmation {
  if (value === null || typeof value !== "object") return false;
  const { target, search } = value as Record<string, unknown>;
  return typeof target === "string" && target !== "" && typeof search === "string" && (search === "" || search.startsWith("?"));
}

/** The confirmation in a history state (`{ [AUDIT_STATE]: … }`), or null. */
export function confirmationOf(state: unknown): AuditConfirmation | null {
  if (state === null || typeof state !== "object") return null;
  const value = (state as Record<string, unknown>)[AUDIT_STATE];
  return isConfirmation(value) ? value : null;
}

/** The confirmation of a row link's state (`{ back, audit }`), or null. */
export function linkConfirmationOf(state: unknown): AuditConfirmation | null {
  if (state === null || typeof state !== "object") return null;
  const value = (state as Record<string, unknown>).audit;
  return isConfirmation(value) ? value : null;
}

/** Whether a kept confirmation covers this target at this address. */
export const covers = (confirmation: AuditConfirmation | null, target: string, search: string): boolean =>
  confirmation !== null && confirmation.target === target && confirmation.search === search;

/** The history state that carries a confirmation (or none). */
export const auditState = (confirmation: AuditConfirmation | null): Record<string, AuditConfirmation> | undefined =>
  confirmation ? { [AUDIT_STATE]: confirmation } : undefined;
