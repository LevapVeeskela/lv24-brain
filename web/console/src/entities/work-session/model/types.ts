import type { components } from "@/shared/api";

/** The work session as openapi.json describes it; the parser takes its field names from here. */
export type ServerWorkSession = components["schemas"]["WorkSession"];
type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Assert<T extends true> = T;

export const SESSION_STATUSES = ["open", "closed", "abandoned"] as const;
export type SessionStatus = (typeof SESSION_STATUSES)[number];

/** How a session ended for its goal (set by reflection); "" when unknown. */
export const SESSION_OUTCOMES = ["success", "partial", "failed", "abandoned"] as const;
export type SessionOutcome = (typeof SESSION_OUTCOMES)[number];

/** End reasons the server names (`endReason`). */
export const SESSION_END_REASONS = ["exit", "clear", "logout", "idle", "compact", "unknown"] as const;

export const SESSION_VISIBILITIES = ["private", "project"] as const;
export type SessionVisibility = (typeof SESSION_VISIBILITIES)[number];

/** Fail typecheck when these lists and the generated enums drift apart in either direction. */
export type SessionEnumsMatchServer = [
  Assert<Same<SessionStatus, ServerWorkSession["status"]>>,
  Assert<Same<SessionOutcome, NonNullable<ServerWorkSession["outcome"]>>>,
  Assert<Same<SessionVisibility, NonNullable<ServerWorkSession["visibility"]>>>,
  Assert<Same<(typeof SESSION_END_REASONS)[number], NonNullable<ServerWorkSession["endReason"]>>>,
];

/** Every git field of the schema, always present (empty when the server left it out). */
export type SessionGit = Required<NonNullable<ServerWorkSession["git"]>>;

/** Every counter of the schema, always present (0 when the server left it out). */
export type SessionCounters = Required<NonNullable<ServerWorkSession["counters"]>>;

/** The counters in display order; a counter added to or removed from the schema fails typecheck here. */
export const SESSION_COUNTERS = ["prompts", "toolCalls", "toolErrors", "filesTouched", "compactions", "subagents", "recordsWritten"] as const;
export type SessionCountersListed = Assert<Same<(typeof SESSION_COUNTERS)[number], keyof SessionCounters>>;

/** A harness work session as the console shows it (GET /v1/sessions, /v1/sessions/{id}). */
export interface WorkSession {
  id: string;
  projectId: string;
  harness: string;
  /** The harness's own session id. */
  nativeId: string;
  /** The machine name the session reported; "" when absent. */
  machine: string;
  machineId: string;
  /** A known status, or the raw value the server sent. */
  status: string;
  startedAt: string;
  endedAt: string;
  endReason: string;
  git: SessionGit;
  counters: SessionCounters;
  model: string;
  capture: string;
  outcome: string;
  outcomeNote: string;
  /** The handoff summary of the session; "" when absent. */
  summary: string;
  /** The harness's user label as captured on the machine; "" when absent (`userId` is the account). */
  harnessUser: string;
  visibility: SessionVisibility;
  userId: string;
  updatedAt: string;
}

/** One timeline event: seq, time, kind and the remaining scalar fields of the event. */
export interface SessionEvent {
  seq: number;
  at: string;
  kind: string;
  details: ReadonlyArray<readonly [string, string | number | boolean]>;
}

/** A record written in a session (GET /v1/sessions/{id}/records). */
export interface SessionRecordRef {
  kind: string;
  id: string;
  projectId: string;
  title: string;
  visibility: string;
  createdBy: string;
}

/** Who looks at a session: the signed-in user's id and capabilities. */
export interface SessionViewer {
  id: string;
  capabilities: readonly string[];
}
