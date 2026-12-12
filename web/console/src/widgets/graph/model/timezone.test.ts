import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { sinceInstant, untilInstant } from "./query";

/**
 * Days are local: these cases pin real zones (set before any Date is made in
 * this file; Node re-reads TZ on change), so they fail in UTC-equal code.
 */
describe("local days as UTC instants", () => {
  const original = process.env.TZ;
  const zone = (name: string) => {
    process.env.TZ = name;
  };
  beforeAll(() => zone("America/New_York"));
  afterAll(() => {
    if (original === undefined) delete process.env.TZ;
    else process.env.TZ = original;
  });

  it("uses the browser's zone, not UTC", () => {
    zone("Asia/Kolkata");
    expect(new Date(2026, 11, 1).getTimezoneOffset()).toBe(-330);
    expect(sinceInstant("2026-12-01")).toBe("2026-11-30T18:30:00.000Z");
    expect(untilInstant("2026-12-01")).toBe("2026-12-01T18:29:59.999Z");
  });

  it("spans a 23-hour day when daylight saving time starts", () => {
    zone("America/New_York");
    expect(sinceInstant("2026-03-08")).toBe("2026-03-08T05:00:00.000Z");
    expect(untilInstant("2026-03-08")).toBe("2026-03-09T03:59:59.999Z");
    expect(sinceInstant("2026-11-01")).toBe("2026-11-01T04:00:00.000Z");
    expect(untilInstant("2026-11-01")).toBe("2026-11-02T04:59:59.999Z");
  });
});
