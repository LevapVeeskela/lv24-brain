import { SessionChangingError, toApiError } from "../api";

export function isAbort(error: unknown): boolean {
  return error instanceof DOMException && error.name === "AbortError";
}

/**
 * A request that was never sent because its session ended or changed hands:
 * the page that made it is being replaced (the sign-in page, or the new
 * user's pages), so a store keeps quiet, as for an abort.
 */
export function isSessionChange(error: unknown): boolean {
  return error instanceof SessionChangingError;
}

/**
 * What a store keeps as its error: always a value `describeError` reads
 * (ApiError, NetworkError, SessionRetryError, or another Error as "unknown").
 * A raw Response thrown by a loader becomes the ApiError for its status.
 */
export function toLoadError(failure: unknown): unknown {
  return failure instanceof Response ? toApiError(failure.status, undefined, failure.headers.get("Retry-After")) : failure;
}
