import { ApiError } from "./errors";

/** The error code of an admin's detail read of private data sent without a reason (access.require_reason on). */
export const ACCESS_REASON_REQUIRED = "access_reason_required";

/** The server wants an access reason before it answers this read. */
export function needsAccessReason(error: unknown): boolean {
  return error instanceof ApiError && error.status === 400 && error.code === ACCESS_REASON_REQUIRED;
}

/** 403 or 404: the server will not show this to the caller (a refusal, not a failure to retry). */
export function isRefusal(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 403 || error.status === 404);
}
