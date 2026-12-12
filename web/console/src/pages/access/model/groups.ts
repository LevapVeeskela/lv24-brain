import type { AccessRow } from "./AccessStore";

/** Consecutive rows of one reader on one target with one reason within this window form one line. */
export const ACCESS_GROUP_WINDOW_MS = 10 * 60 * 1000;

/** One displayed line: one row, or several consecutive rows of the same read. Nothing is dropped. */
export interface AccessGroup {
  /** The newest row's id. */
  key: string;
  rows: readonly AccessRow[];
  newest: AccessRow;
  oldest: AccessRow;
}

const sameRead = (a: AccessRow, b: AccessRow) =>
  a.actorId === b.actorId && a.entityKind === b.entityKind && a.entityId === b.entityId && a.reason === b.reason;

/**
 * Groups rows (newest first, as the server sends them): a row joins the line
 * above it when it is the same reader, kind, entity and reason, and lies
 * within the window of that line's newest row. One open of another user's
 * session is several audited reads (the session, its timeline pages, its
 * records); this shows them as one line that expands to the rows.
 */
export function groupAccessRows(rows: readonly AccessRow[], windowMs = ACCESS_GROUP_WINDOW_MS): AccessGroup[] {
  const groups: { key: string; rows: AccessRow[] }[] = [];
  for (const row of rows) {
    const last = groups.at(-1);
    const head = last?.rows[0];
    const within = head !== undefined && Math.abs(Date.parse(head.at) - Date.parse(row.at)) <= windowMs;
    if (last && head && within && sameRead(head, row)) last.rows.push(row);
    else groups.push({ key: row.id, rows: [row] });
  }
  return groups.map(({ key, rows: members }) => ({ key, rows: members, newest: members[0]!, oldest: members.at(-1)! }));
}
