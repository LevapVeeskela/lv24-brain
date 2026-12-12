const DAY = /^\d{4}-\d{2}-\d{2}$/;

/** The local calendar day of `YYYY-MM-DD` (a date input's value), or null for a malformed or impossible day (2026-02-30). */
export function localDay(value: string): Date | null {
  if (!DAY.test(value)) return null;
  const [year, month, day] = value.split("-").map(Number);
  if (year === undefined || month === undefined || day === undefined) return null;
  const date = new Date(year, month - 1, day);
  return date.getFullYear() === year && date.getMonth() === month - 1 && date.getDate() === day ? date : null;
}

/** The RFC 3339 instant (UTC) where that local day starts in the browser's time zone; undefined for no valid day. */
export function dayStartInstant(day: string): string | undefined {
  return localDay(day)?.toISOString();
}

/** The RFC 3339 instant (UTC) of the last millisecond of that local day; undefined for no valid day. */
export function dayEndInstant(day: string): string | undefined {
  const start = localDay(day);
  return start ? new Date(start.getFullYear(), start.getMonth(), start.getDate(), 23, 59, 59, 999).toISOString() : undefined;
}

/** Two `YYYY-MM-DD` days in the wrong order (both set). */
export const dayRangeInverted = (from: string, to: string): boolean => from !== "" && to !== "" && from > to;
