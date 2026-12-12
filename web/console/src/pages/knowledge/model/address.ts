import { ApiError } from "@/shared/api";

/** The address names nothing (a bad project, kind or id in the URL): shown as not found, nothing is requested. */
export const INVALID_ADDRESS = new ApiError(404, "not_found", "the address names no record, project or kind");
