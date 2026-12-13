/** The server's error envelope: `{ "error": { "code", "message", "details"? } }`. */
export interface ErrorEnvelope {
  error: { code: string; message: string; details?: ApiErrorDetails };
}

/** A record an error points at, as the server names it (kind, id and project). */
export interface ErrorRecordRef {
  kind: string;
  id: string;
  projectId: string;
}

/**
 * The envelope's optional `details`, validated: only the members the console
 * reads. Unknown members are ignored, as the contract asks.
 */
export interface ApiErrorDetails {
  /** The existing record behind a refusal (duplicate_record, proposal_imported_elsewhere), when the caller may read it. */
  record?: ErrorRecordRef;
  /** The current state of a setting behind a version conflict (PUT /v1/settings/{key}: 409 conflict), unvalidated: the settings page parses it. */
  setting?: Readonly<Record<string, unknown>>;
  /** The import plan's current hash behind a refused bound import (409 plan_changed). */
  planHash?: string;
}

/** An HTTP answer outside 2xx, with the envelope's code and message when present. */
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    /** Seconds from `Retry-After`, when the server sent a number. */
    readonly retryAfterSeconds?: number,
    /** The envelope's validated `details`; empty when the server sent none. */
    readonly details: ApiErrorDetails = {},
  ) {
    super(message);
    this.name = "ApiError";
  }
}

/**
 * The request never produced an HTTP answer (offline, DNS, refused). Only the
 * client boundary creates it, by wrapping a failed `fetch`; a bare TypeError
 * elsewhere is a bug, not a network problem.
 */
/**
 * A call the session layer could not complete for the current session: its
 * `401` could not be renewed for it (the body cannot be sent twice, or the
 * session changed meanwhile). Nothing is wrong with the request; sending it
 * again works. Pages show "Your session was renewed. Try again."
 */
export class SessionRetryError extends Error {
  constructor(message = "the session was renewed; send the request again") {
    super(message);
    this.name = "SessionRetryError";
  }
}

/**
 * The request was not sent: it was made for a session that is being
 * replaced (another user signed in in another tab) or already replaced, or
 * for a session that has ended (signed out, refresh refused).
 */
export class SessionChangingError extends SessionRetryError {
  constructor() {
    super("the session is changing; the request was not sent");
    this.name = "SessionChangingError";
  }
}

export class NetworkError extends Error {
  constructor(message = "network error", options?: ErrorOptions) {
    super(message, options);
    this.name = "NetworkError";
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

/** Longest wait the console honours from `Retry-After` (15 minutes). */
export const MAX_RETRY_AFTER_SECONDS = 900;

/**
 * `Retry-After` as whole seconds: delta-seconds or an HTTP-date, capped at
 * 15 minutes; `undefined` for a missing, negative or unreadable value.
 */
export function parseRetryAfter(value: string | null | undefined, now: number = Date.now()): number | undefined {
  const text = value?.trim();
  if (!text) return undefined;
  let seconds: number;
  if (/^\d+$/.test(text)) {
    // Any run of digits is a wait; a huge one is the cap, not "no wait".
    seconds = Number(text);
  } else {
    const at = /[a-z]/i.test(text) ? Date.parse(text) : Number.NaN;
    if (!Number.isFinite(at)) return undefined;
    seconds = Math.max(0, Math.ceil((at - now) / 1000));
  }
  return Math.min(seconds, MAX_RETRY_AFTER_SECONDS);
}

function filledText(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() ? value.trim() : undefined;
}

/** `details.record` when all three members are non-empty strings; otherwise nothing. */
function recordRefOf(value: unknown): ErrorRecordRef | undefined {
  if (!isRecord(value)) return undefined;
  const kind = filledText(value.kind);
  const id = filledText(value.id);
  const projectId = filledText(value.projectId);
  return kind && id && projectId ? { kind, id, projectId } : undefined;
}

function detailsOf(value: unknown): ApiErrorDetails {
  if (!isRecord(value)) return {};
  const details: ApiErrorDetails = {};
  const record = recordRefOf(value.record);
  if (record) details.record = record;
  if (isRecord(value.setting) && !Array.isArray(value.setting)) details.setting = value.setting;
  const planHash = filledText(value.planHash);
  if (planHash) details.planHash = planHash;
  return details;
}

/** Validates the envelope at the boundary: anything else becomes a generic code. */
export function toApiError(status: number, body: unknown, retryAfter?: string | null): ApiError {
  const inner = isRecord(body) && isRecord(body.error) ? body.error : undefined;
  const code = filledText(inner?.code) ?? `http_${status}`;
  const message = filledText(inner?.message) ?? `HTTP ${status}`;
  return new ApiError(status, code, message, parseRetryAfter(retryAfter), detailsOf(inner?.details));
}

/**
 * The server refused a cookie request: the browser's Origin is not the
 * server's own origin (BRAIN_PUBLIC_URL differs from the address in the
 * address bar) or the console header is missing. A deployment mistake.
 */
export const CONSOLE_CHECK_FAILED = "console_check_failed";

export type ErrorKind =
  | "unauthenticated"
  | "forbidden"
  | "console_check"
  | "not_found"
  | "rate_limited"
  | "server"
  | "network"
  | "session_retry"
  | "client"
  | "unknown";

export interface ErrorDescription {
  kind: ErrorKind;
  status?: number;
  code?: string;
  /** Server-provided message, shown as detail; never contains secrets by API contract. */
  message?: string;
  retryAfterSeconds?: number;
  /** Whether retrying the same request can succeed. */
  retryable: boolean;
}

/** One mapping from any thrown value to what the inline error component shows. */
export function describeError(error: unknown): ErrorDescription {
  if (error instanceof NetworkError) {
    return { kind: "network", retryable: true };
  }
  if (error instanceof SessionRetryError) {
    return { kind: "session_retry", retryable: true };
  }
  if (!(error instanceof ApiError)) {
    return { kind: "unknown", retryable: true };
  }
  const base = { status: error.status, code: error.code, message: error.message };
  if (error.status === 401) return { ...base, kind: "unauthenticated", retryable: false };
  if (error.status === 403 && error.code === CONSOLE_CHECK_FAILED) return { ...base, kind: "console_check", retryable: false };
  if (error.status === 403) return { ...base, kind: "forbidden", retryable: false };
  if (error.status === 404) return { ...base, kind: "not_found", retryable: false };
  if (error.status === 429) {
    return { ...base, kind: "rate_limited", retryAfterSeconds: error.retryAfterSeconds, retryable: true };
  }
  if (error.status >= 500) return { ...base, kind: "server", retryable: true };
  if (error.status >= 400) return { ...base, kind: "client", retryable: false };
  return { ...base, kind: "unknown", retryable: true };
}
