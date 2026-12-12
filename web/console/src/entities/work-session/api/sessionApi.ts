import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, itemsOf } from "@/shared/lib";
import type { SessionEvent, SessionRecordRef, SessionOutcome, SessionStatus, SessionVisibility, WorkSession } from "../model/types";
import { toSessionEvent, toSessionRecordRef, toWorkSession } from "./parse";

/**
 * Headers a read carries, such as the access reason of an admin's read of
 * another user's private session (the page builds them with
 * `accessReasonHeaders` from entities/record).
 */
export interface SessionReadOptions {
  signal?: AbortSignal;
  headers?: Record<string, string>;
}

/** GET /v1/sessions filters. `createdBy: "me"` keeps the caller's own; `user` is an admin's user filter. */
export interface SessionListQuery {
  createdBy?: "me";
  user?: string;
  project?: string;
  harness?: string;
  machine?: string;
  status?: SessionStatus;
  /** Reflection outcome; sessions without one never match. */
  outcome?: SessionOutcome;
  /** RFC 3339: sessions started at or after it. */
  since?: string;
  /** RFC 3339: sessions started at or before it. */
  until?: string;
  limit: number;
  offset: number;
}

const items = (body: unknown, what: string) => itemsOf(body, () => new InvalidAnswerError(what));

/** One page of sessions, newest first. */
export async function listSessions(api: ApiClient, query: SessionListQuery, { signal, headers }: SessionReadOptions = {}): Promise<WorkSession[]> {
  const body = await expectBody(api.GET("/v1/sessions", { params: { query }, headers, signal }));
  return items(body, "session list").map(toWorkSession);
}

export async function getSession(api: ApiClient, id: string, { signal, headers }: SessionReadOptions = {}): Promise<WorkSession> {
  return toWorkSession(await expectBody(api.GET("/v1/sessions/{id}", { params: { path: { id } }, headers, signal })));
}

/** Events after `after` (a seq), ordered by seq; the server caps a session at 2000 events. */
export async function listSessionEvents(
  api: ApiClient, id: string, page: { after: number; limit: number }, { signal, headers }: SessionReadOptions = {},
): Promise<SessionEvent[]> {
  const query = { limit: page.limit, ...(page.after > 0 ? { after: page.after } : {}) };
  const body = await expectBody(api.GET("/v1/sessions/{id}/events", { params: { path: { id }, query }, headers, signal }));
  return items(body, "session events").map(toSessionEvent);
}

/** Records attributed to the session that the caller may read (at most 500). */
export async function listSessionRecords(api: ApiClient, id: string, { signal, headers }: SessionReadOptions = {}): Promise<SessionRecordRef[]> {
  const body = await expectBody(api.GET("/v1/sessions/{id}/records", { params: { path: { id } }, headers, signal }));
  return items(body, "session records").map(toSessionRecordRef);
}

/** Changes the visibility; the server's stored session comes back. */
export async function shareSession(
  api: ApiClient, session: WorkSession, visibility: SessionVisibility, { headers }: SessionReadOptions = {},
): Promise<WorkSession> {
  const body = await expectBody(api.POST("/v1/sessions/{id}/share", {
    params: { path: { id: session.id } }, headers,
    body: { visibility, ...(session.updatedAt ? { expectedUpdatedAt: session.updatedAt } : {}) },
  }));
  const raw = body !== null && typeof body === "object" ? (body as Record<string, unknown>).session : undefined;
  return toWorkSession(raw);
}
