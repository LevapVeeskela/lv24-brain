import { InvalidAnswerError, fieldsOf, numberOf, textOf, timeOf } from "@/shared/lib";

/** Minimum levels the server filters by (`GET /v1/logs?level=`). */
export const LOG_LEVELS = ["debug", "info", "warn", "error"] as const;
export type LogLevel = (typeof LOG_LEVELS)[number];
export const DEFAULT_LOG_LEVEL: LogLevel = "info";
/** The server's limit for the text filter. */
export const MAX_LOG_QUERY_LENGTH = 200;

export const isLogLevel = (value: unknown): value is LogLevel => typeof value === "string" && (LOG_LEVELS as readonly string[]).includes(value);

/** One redacted server log record. Shown as text only: never HTML, never a link. */
export interface LogLine {
  seq: number;
  time: string;
  /** DEBUG, INFO, WARN or ERROR as the server names them. */
  level: string;
  msg: string;
  /** Attributes in key order, values as the server flattened them. */
  attrs: ReadonlyArray<readonly [string, string]>;
}

export function toLogLine(value: unknown): LogLine {
  const raw = fieldsOf(value, () => new InvalidAnswerError("log record"));
  const seq = numberOf(raw.seq);
  if (seq <= 0) throw new InvalidAnswerError("log record");
  const attrs = raw.attrs !== null && typeof raw.attrs === "object" && !Array.isArray(raw.attrs)
    ? Object.entries(raw.attrs).map(([key, item]) => [key, typeof item === "string" ? item : JSON.stringify(item) ?? ""] as const)
      .sort(([a], [b]) => a.localeCompare(b))
    : [];
  return { seq, time: timeOf(raw.time), level: textOf(raw.level).toUpperCase(), msg: textOf(raw.msg), attrs };
}

/** One line as plain text: `time LEVEL message key=value …`. */
export function logLineText(line: LogLine): string {
  const attrs = line.attrs.map(([key, value]) => `${key}=${value}`).join(" ");
  return [line.time, line.level, line.msg, attrs].filter((part) => part !== "").join(" ");
}

const instant = (time: string): number => {
  const ms = Date.parse(time);
  return Number.isNaN(ms) ? 0 : ms;
};

/**
 * Remembers the newest line delivered and answers whether another line is a
 * repeat. A line is a repeat when its seq is not newer and its time is not
 * later than the newest one (millisecond precision): the reconnect gap-fill
 * reads by time and overlaps the stream. A server restart starts seq again
 * from 1 with later times; those lines are new, and the cursor follows them.
 */
export class LineCursor {
  seq = 0;
  /** The newest time seen, as the server wrote it (sent back as `since`). */
  time = "";
  #ms = 0;

  isRepeat(line: LogLine): boolean {
    return this.seq > 0 && line.seq <= this.seq && instant(line.time) <= this.#ms;
  }

  /** Accepts the line as the newest one when it is not a repeat; returns whether it was accepted. */
  advance(line: LogLine): boolean {
    if (this.isRepeat(line)) return false;
    this.seq = line.seq;
    const ms = instant(line.time);
    if (ms >= this.#ms) {
      this.#ms = ms;
      this.time = line.time;
    }
    return true;
  }

  reset() {
    this.seq = 0;
    this.time = "";
    this.#ms = 0;
  }
}
