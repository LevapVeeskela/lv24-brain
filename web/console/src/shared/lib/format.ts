/** Date and number formatting through `Intl` only. Invalid input is returned as is. */

const NONE = "—";

const DATE_ONLY = /^(\d{4})-(\d{2})-(\d{2})$/;

/**
 * A `YYYY-MM-DD` string is a calendar date, not an instant: it is formatted
 * as that day in every time zone (as noon UTC formatted in UTC).
 */
function calendarDate(value: string): Date | null {
  const match = DATE_ONLY.exec(value);
  if (!match) return null;
  const [year, month, day] = [Number(match[1]), Number(match[2]), Number(match[3])];
  const date = new Date(Date.UTC(year, month - 1, day, 12));
  return date.getUTCFullYear() === year && date.getUTCMonth() === month - 1 && date.getUTCDate() === day ? date : null;
}

/** Date and time of an instant; a date-only string is a calendar day and is shown as a date, without a time. */
export function formatDateTime(value: string | undefined, locale: string, timeZone?: string): string {
  if (!value) return NONE;
  if (DATE_ONLY.test(value)) return formatDate(value, locale, timeZone);
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short", timeZone }).format(date);
}

export function formatDate(value: string | undefined, locale: string, timeZone?: string): string {
  if (!value) return NONE;
  if (DATE_ONLY.test(value)) {
    const day = calendarDate(value);
    return day ? new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeZone: "UTC" }).format(day) : value;
  }
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeZone }).format(date);
}

/** The calendar day of `instant` in `timeZone` (the viewer's zone when absent), as a UTC-midnight time. */
function dayIn(instant: number, timeZone?: string): number {
  const parts = new Intl.DateTimeFormat("en-US", { timeZone, year: "numeric", month: "2-digit", day: "2-digit" })
    .formatToParts(instant);
  const part = (type: string): number => Number(parts.find((item) => item.type === type)?.value);
  return Date.UTC(part("year"), part("month") - 1, part("day"));
}

/**
 * "5 minutes ago" / "in 2 days"; `now` and `timeZone` are injectable for tests.
 * A date-only string is a calendar day: it is compared with today in the
 * viewer's zone, in whole days ("today", "yesterday", "in 3 days").
 */
export function formatRelativeTime(
  value: string | undefined,
  locale: string,
  now: number = Date.now(),
  timeZone?: string,
): string {
  if (!value) return NONE;
  if (DATE_ONLY.test(value)) {
    const day = calendarDate(value);
    if (!day) return value;
    const midnight = Date.UTC(day.getUTCFullYear(), day.getUTCMonth(), day.getUTCDate());
    const days = Math.round((midnight - dayIn(now, timeZone)) / 86_400_000);
    return new Intl.RelativeTimeFormat(locale, { numeric: "auto" }).format(days, "day");
  }
  const time = Date.parse(value);
  if (Number.isNaN(time)) return value;
  const seconds = Math.round((time - now) / 1000);
  const format = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  const absolute = Math.abs(seconds);
  if (absolute < 60) return format.format(seconds, "second");
  if (absolute < 3600) return format.format(Math.round(seconds / 60), "minute");
  if (absolute < 86400) return format.format(Math.round(seconds / 3600), "hour");
  return format.format(Math.round(seconds / 86400), "day");
}

export function formatNumber(value: number | undefined, locale: string): string {
  if (value === undefined || !Number.isFinite(value)) return NONE;
  return new Intl.NumberFormat(locale).format(value);
}

/** Bytes with decimal units (kB, MB…, factor 1000) through `Intl` unit formatting. */
export function formatBytes(value: number | undefined, locale: string): string {
  if (value === undefined || !Number.isFinite(value) || value < 0) return NONE;
  const units = ["byte", "kilobyte", "megabyte", "gigabyte", "terabyte"] as const;
  let amount = value;
  let index = 0;
  while (amount >= 1000 && index < units.length - 1) {
    amount /= 1000;
    index += 1;
  }
  return new Intl.NumberFormat(locale, {
    style: "unit",
    unit: units[index],
    unitDisplay: "short",
    maximumFractionDigits: index === 0 ? 0 : 1,
  }).format(amount);
}

/**
 * A list joined the locale's way: `"and"` ("a, b and c") or `"unit"` for
 * parts of one line ("claude, laptop, 5 min ago"). Empty items are dropped.
 */
export function formatList(items: readonly string[], locale: string, type: "and" | "unit" = "and"): string {
  const parts = items.filter((item) => item !== "");
  return new Intl.ListFormat(locale, type === "and" ? { type: "conjunction", style: "long" } : { type: "unit", style: "short" }).format(parts);
}

const unit = (value: number, name: "millisecond" | "second" | "minute" | "hour" | "day", locale: string, fraction = 0) =>
  new Intl.NumberFormat(locale, { style: "unit", unit: name, unitDisplay: "short", maximumFractionDigits: fraction }).format(value);

/**
 * A duration in the locale's short units: milliseconds under a second, seconds
 * (one decimal under ten) under a minute, minutes
 * under an hour, then hours and minutes, then days and hours ("2 hr, 5 min").
 */
export function formatDuration(ms: number, locale: string): string {
  if (Math.round(ms) < 1000) return unit(Math.max(0, Math.round(ms)), "millisecond", locale);
  if (ms < 10_000) return unit(Math.round(ms / 100) / 10, "second", locale, 1);
  const seconds = Math.round(ms / 1000);
  if (seconds < 60) return unit(seconds, "second", locale);
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return unit(minutes, "minute", locale);
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return formatList([unit(hours, "hour", locale), minutes % 60 ? unit(minutes % 60, "minute", locale) : ""], locale, "unit");
  const days = Math.floor(hours / 24);
  return formatList([unit(days, "day", locale), hours % 24 ? unit(hours % 24, "hour", locale) : ""], locale, "unit");
}
