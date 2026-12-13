import { describe, expect, it } from "vitest";
import { ApiError, MAX_RETRY_AFTER_SECONDS, NetworkError, SessionChangingError, SessionRetryError, describeError, parseRetryAfter, toApiError } from "./errors";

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

  it("reads details.setting (an object) and details.planHash (a non-empty string)", () => {
    const setting = { key: "capture.level", version: 4 };
    expect(toApiError(409, { error: { code: "conflict", message: "m", details: { setting } } }).details).toEqual({ setting });
    expect(toApiError(409, { error: { code: "plan_changed", message: "m", details: { planHash: "abc" } } }).details).toEqual({ planHash: "abc" });
    expect(toApiError(409, { error: { code: "conflict", message: "m", details: { setting: [1], planHash: " " } } }).details).toEqual({});
  });

  it("reads details.record and ignores what it cannot use", () => {
    const record = { kind: "note", id: "note_1", projectId: "apollo" };
    expect(toApiError(409, { error: { code: "duplicate_record", message: "m", details: { record, extra: 1 } } }).details).toEqual({ record });
    for (const details of [undefined, "x", { record: "x" }, { record: { kind: "note", id: "", projectId: "apollo" } }, { record: { kind: 1, id: "a", projectId: "b" } }]) {
      expect(toApiError(409, { error: { code: "duplicate_record", message: "m", details } }).details).toEqual({});
    }
    expect(new ApiError(500, "x", "y").details).toEqual({});
  });

  it("carries Retry-After", () => {
    expect(toApiError(429, {}, "12").retryAfterSeconds).toBe(12);
    expect(toApiError(429, {}, null).retryAfterSeconds).toBeUndefined();
  });
});

describe("session retry errors", () => {
  it("map to the retryable session_retry kind", () => {
    expect(describeError(new SessionRetryError())).toEqual({ kind: "session_retry", retryable: true });
    expect(describeError(new SessionChangingError())).toEqual({ kind: "session_retry", retryable: true });
  });
});

describe("parseRetryAfter", () => {
  const now = Date.parse("2026-10-21T07:27:00Z");
  it("reads delta-seconds and the HTTP-date form", () => {
    expect(parseRetryAfter("12", now)).toBe(12);
    expect(parseRetryAfter(" 0 ", now)).toBe(0);
    expect(parseRetryAfter("Wed, 21 Oct 2026 07:28:00 GMT", now)).toBe(60);
    expect(parseRetryAfter("Wed, 21 Oct 2026 07:00:00 GMT", now)).toBe(0);
  });

  it("caps the wait at 15 minutes", () => {
    expect(MAX_RETRY_AFTER_SECONDS).toBe(900);
    expect(parseRetryAfter("86400", now)).toBe(900);
    expect(parseRetryAfter("Thu, 22 Oct 2026 07:27:00 GMT", now)).toBe(900);
    expect(parseRetryAfter("1000000000", now)).toBe(900);
    expect(parseRetryAfter("9".repeat(20), now)).toBe(900);
    expect(parseRetryAfter("9".repeat(400), now)).toBe(900);
  });

  it("ignores negative and garbage values", () => {
    for (const value of ["-5", "1.5", "soon", "12abc", "0x10", "", "   ", null, undefined, "2026-13-45"]) {
      expect(parseRetryAfter(value, now)).toBeUndefined();
    }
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
