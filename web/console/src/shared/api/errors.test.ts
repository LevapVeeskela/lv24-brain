import { describe, expect, it } from "vitest";
import { ApiError, NetworkError, describeError, toApiError } from "./errors";

describe("toApiError", () => {
  it("reads the {error:{code,message}} envelope", () => {
    const error = toApiError(403, { error: { code: "forbidden", message: "admin role required" } });
    expect(error).toBeInstanceOf(ApiError);
    expect([error.status, error.code, error.message]).toEqual([403, "forbidden", "admin role required"]);
  });

  it("falls back for bodies that are not an envelope", () => {
    for (const body of [undefined, null, "oops", { error: "x" }, { error: { code: 5 } }]) {
      const error = toApiError(502, body);
      expect([error.code, error.message]).toEqual(["http_502", "HTTP 502"]);
    }
  });

  it("parses a numeric Retry-After only", () => {
    expect(toApiError(429, {}, "12").retryAfterSeconds).toBe(12);
    expect(toApiError(429, {}, "Wed, 21 Oct 2026 07:28:00 GMT").retryAfterSeconds).toBeUndefined();
    expect(toApiError(429, {}, null).retryAfterSeconds).toBeUndefined();
  });
});

describe("describeError", () => {
  const api = (status: number, retry?: string) => toApiError(status, { error: { code: `c${status}`, message: `m${status}` } }, retry);

  it("maps statuses to one kind each", () => {
    expect(describeError(api(401)).kind).toBe("unauthenticated");
    expect(describeError(api(403)).kind).toBe("forbidden");
    expect(describeError(api(404)).kind).toBe("not_found");
    expect(describeError(api(409)).kind).toBe("client");
    expect(describeError(api(422)).kind).toBe("client");
    expect(describeError(api(500)).kind).toBe("server");
    expect(describeError(api(503)).kind).toBe("server");
  });

  it("carries the retry hint on 429", () => {
    expect(describeError(api(429, "30"))).toMatchObject({ kind: "rate_limited", retryAfterSeconds: 30, retryable: true });
  });

  it("treats only NetworkError as a network failure; a bare TypeError (a bug) is unknown", () => {
    expect(describeError(new NetworkError())).toEqual({ kind: "network", retryable: true });
    expect(describeError(new TypeError("Failed to fetch"))).toEqual({ kind: "unknown", retryable: true });
    expect(describeError(new TypeError("Cannot read properties of undefined")).kind).toBe("unknown");
    expect(describeError(new Error("x")).kind).toBe("unknown");
    expect(describeError("x").kind).toBe("unknown");
  });

  it("marks only transient failures retryable", () => {
    expect(describeError(api(403)).retryable).toBe(false);
    expect(describeError(api(404)).retryable).toBe(false);
    expect(describeError(api(500)).retryable).toBe(true);
  });
});
