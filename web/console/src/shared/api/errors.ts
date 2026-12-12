/** The server's error envelope: `{ "error": { "code", "message" } }`. */
export interface ErrorEnvelope {
  error: { code: string; message: string };
}

/** An HTTP answer outside 2xx, with the envelope's code and message when present. */
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    /** Seconds from `Retry-After`, when the server sent a number. */
    readonly retryAfterSeconds?: number,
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
export class NetworkError extends Error {
  constructor(message = "network error", options?: ErrorOptions) {
    super(message, options);
    this.name = "NetworkError";
  }
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

function parseRetryAfter(value: string | null | undefined): number | undefined {
  if (!value) return undefined;
  const seconds = Number(value.trim());
  return Number.isInteger(seconds) && seconds >= 0 ? seconds : undefined;
}

/** Validates the envelope at the boundary: anything else becomes a generic code. */
export function toApiError(status: number, body: unknown, retryAfter?: string | null): ApiError {
  const inner = isRecord(body) && isRecord(body.error) ? body.error : undefined;
  const code = typeof inner?.code === "string" && inner.code.trim() ? inner.code.trim() : `http_${status}`;
  const message = typeof inner?.message === "string" && inner.message.trim() ? inner.message.trim() : `HTTP ${status}`;
  return new ApiError(status, code, message, parseRetryAfter(retryAfter));
}

export type ErrorKind =
  | "unauthenticated"
  | "forbidden"
  | "not_found"
  | "rate_limited"
  | "server"
  | "network"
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
  if (!(error instanceof ApiError)) {
    return { kind: "unknown", retryable: true };
  }
  const base = { status: error.status, code: error.code, message: error.message };
  if (error.status === 401) return { ...base, kind: "unauthenticated", retryable: false };
  if (error.status === 403) return { ...base, kind: "forbidden", retryable: false };
  if (error.status === 404) return { ...base, kind: "not_found", retryable: false };
  if (error.status === 429) {
    return { ...base, kind: "rate_limited", retryAfterSeconds: error.retryAfterSeconds, retryable: true };
  }
  if (error.status >= 500) return { ...base, kind: "server", retryable: true };
  if (error.status >= 400) return { ...base, kind: "client", retryable: false };
  return { ...base, kind: "unknown", retryable: true };
}
