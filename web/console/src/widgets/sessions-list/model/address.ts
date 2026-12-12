import { ApiError } from "@/shared/api";

/** The not-found state of a sessions address whose filters or id name nothing; no request is made. */
export const INVALID_SESSIONS_ADDRESS = new ApiError(404, "not_found", "the address names no session, project, machine or filter");
