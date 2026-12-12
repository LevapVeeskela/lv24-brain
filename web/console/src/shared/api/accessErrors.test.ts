import { describe, expect, it } from "vitest";
import { needsAccessReason, isRefusal } from "./accessErrors";
import { ApiError, NetworkError } from "./errors";

describe("access read errors", () => {
  it("tells a missing access reason and a refusal apart from other failures", () => {
    expect(needsAccessReason(new ApiError(400, "access_reason_required", "x"))).toBe(true);
    expect(needsAccessReason(new ApiError(400, "invalid_argument", "x"))).toBe(false);
    expect(isRefusal(new ApiError(403, "forbidden", "x"))).toBe(true);
    expect(isRefusal(new ApiError(404, "not_found", "x"))).toBe(true);
    expect(isRefusal(new ApiError(500, "internal", "x"))).toBe(false);
    expect(isRefusal(new NetworkError())).toBe(false);
  });
});
