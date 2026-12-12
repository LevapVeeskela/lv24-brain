import type { BadgeTone } from "@/shared/ui";
import type { MessageKey } from "@/shared/i18n";
import { ownValue } from "@/shared/lib";
import type { SessionViewer, WorkSession } from "../model/types";

const STATUS: Record<string, { key: MessageKey; tone: BadgeTone }> = {
  open: { key: "session.status.open", tone: "info" },
  closed: { key: "session.status.closed", tone: "neutral" },
  abandoned: { key: "session.status.abandoned", tone: "warning" },
};

const OUTCOME: Record<string, { key: MessageKey; tone: BadgeTone }> = {
  success: { key: "session.outcome.success", tone: "success" },
  partial: { key: "session.outcome.partial", tone: "warning" },
  failed: { key: "session.outcome.failed", tone: "danger" },
  abandoned: { key: "session.outcome.abandoned", tone: "neutral" },
};

const END_REASON: Record<string, MessageKey> = {
  exit: "session.endReason.exit",
  clear: "session.endReason.clear",
  logout: "session.endReason.logout",
  idle: "session.endReason.idle",
  compact: "session.endReason.compact",
  unknown: "session.endReason.unknown",
};

/** Status label key and tone; undefined for a status the console does not know (shown raw). */
export const sessionStatusMeta = (status: string) => ownValue(STATUS, status);
export const sessionOutcomeMeta = (outcome: string) => ownValue(OUTCOME, outcome);
export const sessionEndReasonKey = (reason: string) => ownValue(END_REASON, reason);

export function isOwnSession(session: WorkSession, viewer: SessionViewer): boolean {
  return session.userId !== "" && session.userId === viewer.id;
}

/** An admin's read of another user's private session: the server audits it. */
export function isAuditedSessionRead(session: WorkSession, viewer: SessionViewer): boolean {
  return session.visibility === "private" && session.userId !== "" && !isOwnSession(session, viewer);
}

/**
 * Whether the viewer may change the session's visibility, mirroring the
 * server: the owner with records.share_own (and a project to share into), or
 * an admin with projects.manage. The server still decides (403).
 */
export function canShareSession(session: WorkSession, viewer: SessionViewer): boolean {
  if (!session.projectId) return false;
  if (viewer.capabilities.includes("projects.manage")) return true;
  return isOwnSession(session, viewer) && viewer.capabilities.includes("records.share_own");
}

/** Milliseconds between start and end (or `now` while open); null without a start. */
export function sessionDurationMs(session: WorkSession, now: number = Date.now()): number | null {
  const start = Date.parse(session.startedAt);
  if (Number.isNaN(start)) return null;
  const end = session.endedAt ? Date.parse(session.endedAt) : now;
  return Number.isNaN(end) ? null : Math.max(0, end - start);
}
