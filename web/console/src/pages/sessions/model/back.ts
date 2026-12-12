import type { MessageKey } from "@/shared/i18n";
import { safeInternalPath } from "@/shared/lib";
import { isSafeSegment } from "@/entities/record";
import { linkConfirmationOf, type AuditConfirmation } from "@/widgets/sessions-list";

/** Where the detail's back link goes, what it says, and the list's audited-read confirmation it hands back. */
export interface BackTarget {
  path: string;
  labelKey: MessageKey;
  audit: AuditConfirmation | null;
}

const OWN_LIST: BackTarget = { path: "/sessions", labelKey: "sessions.detail.back", audit: null };
const USER_PREFIX = "/admin/users/";

/** The label of a list a session row can be opened from; null for anything else. */
function originLabel(pathname: string): MessageKey | null {
  if (pathname === "/admin/sessions") return "sessions.detail.backAll";
  if (pathname === "/sessions") return "sessions.detail.back";
  // Exactly one user segment: no "..", no encoded slash, not over-long.
  if (pathname.startsWith(USER_PREFIX)) {
    const segment = pathname.slice(USER_PREFIX.length);
    return !segment.includes("/") && isSafeSegment(segment) ? "sessions.detail.backUser" : null;
  }
  return null;
}

/**
 * The back link from the row link's location state (`{ back, audit }`): an
 * in-app path of a list the row was opened from, filters included, and the
 * confirmation that list had for that very address. A missing, foreign or
 * unexpected value returns to the caller's own list.
 */
export function backTarget(state: unknown): BackTarget {
  if (state === null || typeof state !== "object") return OWN_LIST;
  const raw = (state as Record<string, unknown>).back;
  if (typeof raw !== "string") return OWN_LIST;
  const path = safeInternalPath(raw);
  if (path === null) return OWN_LIST;
  const pathname = path.split(/[?#]/, 1)[0] ?? "";
  const labelKey = originLabel(pathname);
  if (labelKey === null) return OWN_LIST;
  const search = path.slice(pathname.length).split("#", 1)[0] ?? "";
  const audit = linkConfirmationOf(state);
  // A confirmation only travels back to the address it was given for.
  return { path, labelKey, audit: audit && audit.search === search && pathname !== "/sessions" ? audit : null };
}
