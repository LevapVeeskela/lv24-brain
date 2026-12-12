export { SESSION_COUNTERS, SESSION_END_REASONS, SESSION_OUTCOMES, SESSION_STATUSES, SESSION_VISIBILITIES } from "./model/types";
export type {
  SessionCounters, SessionEvent, SessionGit, SessionOutcome, SessionRecordRef, SessionStatus, SessionViewer, SessionVisibility, WorkSession,
} from "./model/types";
export { isSessionStatus, isSessionVisibility, toSessionEvent, toSessionRecordRef, toWorkSession } from "./api/parse";
export { getSession, listSessionEvents, listSessionRecords, listSessions, shareSession } from "./api/sessionApi";
export type { SessionListQuery, SessionReadOptions } from "./api/sessionApi";
export {
  canShareSession, isAuditedSessionRead, isOwnSession, sessionDurationMs, sessionEndReasonKey, sessionOutcomeMeta, sessionStatusMeta,
} from "./lib/meta";
export { SessionOutcomeBadge, SessionStatusBadge, SessionVisibilityBadge } from "./ui/SessionBadges";
