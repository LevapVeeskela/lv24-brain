import { ApiError } from "@/shared/api";

/** The not-found state of a machines address whose user filter names nothing; no request is made. */
export const INVALID_MACHINES_ADDRESS = new ApiError(404, "not_found", "the address names no user");
