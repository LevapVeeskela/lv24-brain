import { describe, expect, it } from "vitest";
import { formatBytes, formatDate, formatDateTime, formatDuration, formatList, formatNumber, formatRelativeTime } from "./format";

describe("Intl formatters", () => {
  const iso = "2026-03-04T05:06:07Z";

  it("formats dates per locale in a fixed time zone", () => {
    expect(formatDate(iso, "en", "UTC")).toBe(new Intl.DateTimeFormat("en", { dateStyle: "medium", timeZone: "UTC" }).format(new Date(iso)));
    expect(formatDateTime(iso, "ru", "UTC")).toBe(
      new Intl.DateTimeFormat("ru", { dateStyle: "medium", timeStyle: "short", timeZone: "UTC" }).format(new Date(iso)),
    );
    expect(formatDateTime(iso, "en", "UTC")).toContain("2026");
  });

  it.each(["Pacific/Kiritimati", "Pacific/Pago_Pago", "UTC", "America/Los_Angeles"])(
    "formats a date-only string as that calendar day in %s", (zone) => {
      const expected = new Intl.DateTimeFormat("en", { dateStyle: "medium", timeZone: "UTC" }).format(Date.UTC(2026, 2, 4, 12));
      expect(formatDate("2026-03-04", "en", zone)).toBe(expected);
      expect(formatDate("2026-03-04", "en", zone)).toBe("Mar 4, 2026");
    });

  it("shifts an instant by the zone but not a calendar date", () => {
    expect(formatDate("2026-03-04T23:30:00Z", "en", "Pacific/Kiritimati")).toBe("Mar 5, 2026");
    expect(formatDate("2026-03-04T00:30:00Z", "en", "Pacific/Pago_Pago")).toBe("Mar 3, 2026");
    expect(formatDate("2026-02-30", "en")).toBe("2026-02-30");
  });

  it("formatDateTime shows a date-only string as that day, without a time", () => {
    expect(formatDateTime("2026-03-04", "en", "Pacific/Kiritimati")).toBe("Mar 4, 2026");
    expect(formatDateTime("2026-03-04", "en", "Pacific/Pago_Pago")).toBe("Mar 4, 2026");
    expect(formatDateTime("2026-02-30", "en")).toBe("2026-02-30");
  });

  it("formatRelativeTime compares a date-only string with today in the viewer's zone, in whole days", () => {
    // 2026-03-04 23:30 UTC is already 2026-03-05 in Kiritimati (UTC+14) and still 2026-03-04 in Pago Pago (UTC-11).
    const now = Date.parse("2026-03-04T23:30:00Z");
    expect(formatRelativeTime("2026-03-04", "en", now, "Pacific/Pago_Pago")).toBe("today");
    expect(formatRelativeTime("2026-03-04", "en", now, "Pacific/Kiritimati")).toBe("yesterday");
    expect(formatRelativeTime("2026-03-07", "en", now, "UTC")).toBe("in 3 days");
    expect(formatRelativeTime("2026-03-03", "ru", now, "UTC")).toBe("вчера");
    expect(formatRelativeTime("2026-13-01", "en", now)).toBe("2026-13-01");
  });

  it("returns a dash for missing values and the raw value when it does not parse", () => {
    expect(formatDateTime(undefined, "en")).toBe("—");
    expect(formatDate("not a date", "en")).toBe("not a date");
    expect(formatRelativeTime(undefined, "en")).toBe("—");
    expect(formatRelativeTime("soon", "en")).toBe("soon");
    expect(formatNumber(undefined, "en")).toBe("—");
    expect(formatNumber(Number.NaN, "en")).toBe("—");
    expect(formatBytes(-1, "en")).toBe("—");
  });

  it("formats relative time with an injected clock", () => {
    const now = Date.parse(iso);
    expect(formatRelativeTime(new Date(now - 5 * 60_000).toISOString(), "en", now)).toBe("5 minutes ago");
    expect(formatRelativeTime(new Date(now + 2 * 86_400_000).toISOString(), "en", now)).toBe("in 2 days");
    expect(formatRelativeTime(new Date(now - 3 * 3_600_000).toISOString(), "ru", now)).toBe("3 часа назад");
  });

  it("groups numbers per locale and scales bytes", () => {
    expect(formatNumber(1234567, "en")).toBe("1,234,567");
    expect(formatNumber(1234567, "ru")).toBe(new Intl.NumberFormat("ru").format(1234567));
    expect(formatBytes(512, "en")).toBe("512 byte");
    expect(formatBytes(1500, "en")).toBe("1.5 kB");
    expect(formatBytes(5_000_000, "en")).toBe("5 MB");
  });
});

describe("formatList", () => {
  it("joins items the locale's way and drops empty ones", () => {
    expect(formatList(["claude", "codex"], "en")).toBe("claude and codex");
    expect(formatList(["claude", "", "codex", "cursor"], "en")).toBe("claude, codex, and cursor");
    expect(formatList(["claude", "codex"], "ru")).toBe("claude и codex");
    expect(formatList(["a", "b"], "en", "unit")).toBe("a, b");
    expect(formatList([], "en")).toBe("");
  });

  it("formats durations in short units", () => {
    expect(formatDuration(42_000, "en")).toBe("42 sec");
    expect(formatDuration(5 * 60_000, "en")).toBe("5 min");
    expect(formatDuration(125 * 60_000, "en")).toBe("2 hr, 5 min");
    expect(formatDuration(120 * 60_000, "en")).toBe("2 hr");
    expect(formatDuration(26 * 3_600_000, "en")).toBe("1 day, 2 hr");
    expect(formatDuration(-5, "en")).toBe("0 ms");
    expect(formatDuration(120, "en")).toBe("120 ms");
    expect(formatDuration(999.6, "en")).toBe("1 sec");
    expect(formatDuration(1500, "en")).toBe("1.5 sec");
    expect(formatDuration(9_960, "en")).toBe("10 sec");
    expect(formatDuration(5 * 60_000, "ru")).toBe("5 мин");
  });
});
