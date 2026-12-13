/** Messages of work sessions (entities/work-session); every key starts with "session.". */
export const workSessionEn = {
  "session.status.open": "Open",
  "session.status.closed": "Closed",
  "session.status.abandoned": "Abandoned",
  "session.outcome.success": "Succeeded",
  "session.outcome.partial": "Partly done",
  "session.outcome.failed": "Failed",
  "session.outcome.abandoned": "Abandoned",
  "session.outcome.none": "Not stated",
  "session.visibility.private": "Private",
  "session.visibility.project": "Shared with the project",
  "session.endReason.exit": "The harness exited",
  "session.endReason.clear": "The conversation was cleared",
  "session.endReason.logout": "The user logged out",
  "session.endReason.idle": "Ended after being idle",
  "session.endReason.compact": "Ended by a compaction",
  "session.endReason.unknown": "Unknown",
} as const;
