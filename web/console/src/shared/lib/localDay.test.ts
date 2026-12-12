import { describe, expect, it } from "vitest";
import { dayEndInstant, dayRangeInverted, dayStartInstant, localDay } from "./localDay";

describe("local days", () => {
  it("reads calendar days and refuses malformed or impossible ones", () => {
    expect(localDay("2026-12-12")?.getDate()).toBe(12);
    expect(localDay("2026-02-30")).toBeNull();
    expect(localDay("2026-1-5")).toBeNull();
    expect(localDay("")).toBeNull();
  });

  it("turns a local day into the instants of its start and its last millisecond", () => {
    expect(dayStartInstant("2026-12-12")).toBe(new Date(2026, 11, 12).toISOString());
    expect(dayEndInstant("2026-12-12")).toBe(new Date(2026, 11, 12, 23, 59, 59, 999).toISOString());
    expect(dayStartInstant("nope")).toBeUndefined();
    expect(dayEndInstant("2026-02-30")).toBeUndefined();
  });

  it("tells an inverted range", () => {
    expect(dayRangeInverted("2026-12-12", "2026-12-01")).toBe(true);
    expect(dayRangeInverted("2026-12-01", "2026-12-01")).toBe(false);
    expect(dayRangeInverted("", "2026-12-01")).toBe(false);
  });
});
