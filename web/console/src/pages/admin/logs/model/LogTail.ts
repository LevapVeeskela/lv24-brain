import { ApiError, expectBody, type ApiClient } from "@/shared/api";
import { fieldsOf, InvalidAnswerError, textOf } from "@/shared/lib";
import { toLogLine, type LogLevel, type LogLine } from "./logLine";

/** The part of EventSource the tail uses; tests pass a fake. */
export interface EventSourceLike {
  onopen: ((event: Event) => void) | null;
  onerror: ((event: Event) => void) | null;
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void;
  close(): void;
}

export type EventSourceFactory = (url: string) => EventSourceLike;

export const browserEventSource: EventSourceFactory = (url) => new EventSource(url);

/** Reconnect delays: 1 s, doubling, at most 30 s, with up to 20 % jitter. */
export const RETRY_BASE_MS = 1000;
export const RETRY_MAX_MS = 30_000;

export function retryDelay(attempt: number, random: () => number = Math.random): number {
  const base = Math.min(RETRY_MAX_MS, RETRY_BASE_MS * 2 ** Math.max(0, attempt));
  return Math.round(base * (1 + 0.2 * random()));
}

/** "hidden": the tab is hidden, the stream is closed until it is visible again. */
export type TailStatus = "off" | "connecting" | "live" | "retrying" | "stopped" | "hidden";

/**
 * The backoff starts again only after a connection proved itself: it stayed
 * open this long or delivered a line. A stream that opens and closes at once
 * keeps the delay growing.
 */
export const STEADY_AFTER_MS = 10_000;

export interface TailFilter {
  level: LogLevel;
  q: string;
}

/** Where a connection resumes: after this record of this ring (`?after=&epoch=`); null reads from now. */
export interface TailPosition {
  after: number;
  epoch: string;
}

/** The first event of every connection: the ring's name for this process start. */
export interface EpochEvent {
  epoch: string;
  oldestSeq: number;
  latestSeq: number;
}

/** Before a replay: the ring already evicted `missed` records after `after`. */
export interface GapEvent {
  after: number;
  oldestSeq: number;
  missed: number;
}

/** The position was from another process (or beyond the newest record): the server restarted; the whole ring is replayed next. */
export interface ResetEvent {
  epoch: string;
  oldestSeq: number;
  latestSeq: number;
}

export interface LogTailOptions {
  api: ApiClient;
  filter: () => TailFilter;
  /** The position a new connection resumes from; read at every connection. */
  position: () => TailPosition | null;
  /** Lines in arrival order. */
  onLines: (lines: LogLine[]) => void;
  /** The server skipped `count` records for this slow client. */
  onDropped: (count: number) => void;
  onEpoch: (event: EpochEvent) => void;
  onGap: (event: GapEvent) => void;
  onReset: (event: ResetEvent) => void;
  /** The tail gave up for good (403: no permission, 503: no log ring); the error is shown. */
  onFailure: (error: unknown) => void;
  onStatus: (status: TailStatus) => void;
  factory?: EventSourceFactory;
  random?: () => number;
}

/** `POST /v1/events/ticket`: a single-use, one-minute ticket for one EventSource connection. */
async function issueTicket(api: ApiClient): Promise<string> {
  const body = await expectBody(api.POST("/v1/events/ticket"));
  const ticket = textOf(fieldsOf(body, () => new InvalidAnswerError("event ticket")).ticket);
  if (!ticket) throw new InvalidAnswerError("event ticket");
  return ticket;
}

/**
 * After this many connections in a row that never opened, the next attempt
 * first asks `GET /v1/logs` once: EventSource does not expose the status of
 * a refused stream, and a 403 or 503 there ends the tail instead of retrying
 * forever.
 */
export const PROBE_AFTER_FAILURES = 3;

async function probe(api: ApiClient): Promise<void> {
  await expectBody(api.GET("/v1/logs", { params: { query: { level: "error", limit: 1 } } }));
}

const seqOf = (value: unknown): number => (typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : -1);

function toEpochEvent(raw: Record<string, unknown>): EpochEvent | null {
  const epoch = textOf(raw.epoch);
  const oldestSeq = seqOf(raw.oldestSeq);
  const latestSeq = seqOf(raw.latestSeq);
  return epoch && oldestSeq >= 0 && latestSeq >= 0 ? { epoch, oldestSeq, latestSeq } : null;
}

function toGapEvent(raw: Record<string, unknown>): GapEvent | null {
  const after = seqOf(raw.after);
  const oldestSeq = seqOf(raw.oldestSeq);
  const missed = seqOf(raw.missed);
  return after >= 0 && oldestSeq >= 0 && missed > 0 ? { after, oldestSeq, missed } : null;
}

/** Errors after which reconnecting cannot help. */
const permanent = (error: unknown) => error instanceof ApiError && (error.status === 403 || error.status === 503 || error.status === 400);

/**
 * The live tail of `GET /v1/logs/stream`. A connection resumes after the
 * store's position (`?after=&epoch=`): the server replays what the ring
 * still holds, says with `gap` what it no longer holds, and with `reset`
 * that the position belongs to an earlier process. Every connection gets its own
 * fresh ticket in the URL (EventSource cannot send the Authorization
 * header); the ticket is used once, never logged and never kept: it exists
 * only in the URL handed to the EventSource. On an error the connection is
 * closed at once (a reconnect with the used ticket would only fail) and a
 * new one is made with a new ticket after a backoff. `stop()` closes the
 * connection and every timer; the page calls it on unmount, so a sign-out
 * (which unmounts the signed-in area) ends the stream.
 */
export class LogTail {
  readonly #options: LogTailOptions;
  readonly #factory: EventSourceFactory;
  #source: EventSourceLike | null = null;
  #timer: ReturnType<typeof setTimeout> | undefined;
  #steady: ReturnType<typeof setTimeout> | undefined;
  #attempt = 0;
  /** Bumped by stop() and every connection: late callbacks of an older one are ignored. */
  #generation = 0;
  #running = false;

  constructor(options: LogTailOptions) {
    this.#options = options;
    this.#factory = options.factory ?? browserEventSource;
  }

  get running(): boolean {
    return this.#running;
  }

  start() {
    if (this.#running) return;
    this.#running = true;
    this.#attempt = 0;
    void this.#connect();
  }

  /** Closes the connection and every timer; `status` is what the page shows ("off", or "hidden" for a hidden tab). */
  stop(status: "off" | "hidden" = "off") {
    this.#running = false;
    this.#generation += 1;
    clearTimeout(this.#timer);
    clearTimeout(this.#steady);
    this.#timer = undefined;
    this.#source?.close();
    this.#source = null;
    this.#options.onStatus(status);
  }

  async #connect(): Promise<void> {
    const generation = ++this.#generation;
    this.#options.onStatus(this.#attempt === 0 ? "connecting" : "retrying");
    let ticket: string;
    try {
      if (this.#attempt >= PROBE_AFTER_FAILURES) await probe(this.#options.api);
      if (generation !== this.#generation) return;
      ticket = await issueTicket(this.#options.api);
    } catch (error) {
      if (generation === this.#generation) this.#failed(error);
      return;
    }
    if (generation !== this.#generation || !this.#running) return;
    const { level, q } = this.#options.filter();
    const params = new URLSearchParams({ level });
    if (q) params.set("q", q);
    const position = this.#options.position();
    if (position && position.epoch) {
      params.set("after", String(position.after));
      params.set("epoch", position.epoch);
    }
    params.set("ticket", ticket);
    const source = this.#factory(`/v1/logs/stream?${params.toString()}`);
    this.#source = source;
    const current = () => generation === this.#generation && this.#source === source;
    const steady = () => {
      clearTimeout(this.#steady);
      this.#attempt = 0;
    };
    source.onopen = () => {
      if (!current()) return;
      clearTimeout(this.#steady);
      this.#steady = setTimeout(steady, STEADY_AFTER_MS);
      this.#options.onStatus("live");
    };
    source.onerror = () => {
      if (!current()) return;
      clearTimeout(this.#steady);
      source.close();
      this.#source = null;
      this.#retry();
    };
    source.addEventListener("log", (event) => {
      if (!current()) return;
      steady();
      try {
        this.#options.onLines([toLogLine(JSON.parse(event.data))]);
      } catch {
        // A malformed record is skipped; the stream goes on.
      }
    });
    const structured = <T,>(type: string, parse: (fields: Record<string, unknown>) => T | null, deliver: (value: T) => void) => {
      source.addEventListener(type, (event) => {
        if (!current()) return;
        try {
          const value = parse(fieldsOf(JSON.parse(event.data), () => new InvalidAnswerError(type)));
          if (value !== null) deliver(value);
        } catch {
          // A malformed control event is skipped like a malformed record.
        }
      });
    };
    structured("epoch", toEpochEvent, (value) => this.#options.onEpoch(value));
    structured("reset", toEpochEvent, (value) => this.#options.onReset(value));
    structured("gap", toGapEvent, (value) => this.#options.onGap(value));
    source.addEventListener("dropped", (event) => {
      if (!current()) return;
      try {
        const count = Number(fieldsOf(JSON.parse(event.data), () => new InvalidAnswerError("dropped")).count);
        if (Number.isFinite(count) && count > 0) this.#options.onDropped(count);
      } catch {
        // Ignored like a malformed record.
      }
    });
  }

  #failed(error: unknown) {
    if (permanent(error)) {
      this.#running = false;
      this.#options.onStatus("stopped");
      this.#options.onFailure(error);
      return;
    }
    const retryAfter = error instanceof ApiError && error.retryAfterSeconds ? error.retryAfterSeconds * 1000 : 0;
    this.#retry(retryAfter);
  }

  #retry(atLeastMs = 0) {
    if (!this.#running) return;
    this.#options.onStatus("retrying");
    const delay = Math.max(atLeastMs, retryDelay(this.#attempt, this.#options.random));
    this.#attempt += 1;
    clearTimeout(this.#timer);
    this.#timer = setTimeout(() => void this.#connect(), delay);
  }
}

