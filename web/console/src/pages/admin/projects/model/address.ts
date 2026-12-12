import { ApiError } from "@/shared/api";

/** The not-found state of a project address whose id names nothing; no request is made. */
export const INVALID_PROJECT_ADDRESS = new ApiError(404, "not_found", "the address names no project");
