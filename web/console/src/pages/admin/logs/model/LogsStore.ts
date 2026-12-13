import { makeAutoObservable, observableRef, runInAction } from "mobx";
import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, fieldsOf, itemsOf, textOf, toLoadError } from "@/shared/lib";
import {
  DEFAULT_LOG_LEVEL, MAX_LOG_QUERY_LENGTH, isLogLevel, logLineText, toLogLine, type LogLevel, type LogLine,
} from "./logLine";
import { LogTail, type EventSourceFactory, type TailPosition, type TailStatus } from "./LogTail";

/** The most lines held on the page; the oldest are dropped beyond it. */
export const MAX_LINES = 2000;
/** The most lines held back while paused; beyond it the newest are counted, not kept. */
export const MAX_PENDING = 1000;
/** Lines per read: the first page and every older page. */
export const HISTORY_LIMIT = 500;
export const QUERY_DEBOUNCE_MS = 300;
/** A screen reader hears about new lines at most this often. */
export const ANNOUNCE_EVERY_MS = 10_000;

export interface LogFilters {
  level: LogLevel;
  q: string;
}

export const DEFAULT_LOG_FILTERS: LogFilters = { level: DEFAULT_LOG_LEVEL, q: "" };

/** Filters from the URL, or null when they name nothing (an unknown level, a text over 200 characters). */
export function logFiltersFromQuery(params: URLSearchParams): LogFilters | null {
  const level = params.get("level");
  const q = params.get("q") ?? "";
  if (level !== null && !isLogLevel(level)) return null;
  if ([...q].length > MAX_LOG_QUERY_LENGTH) return null;
  return { level: isLogLevel(level) ? level : DEFAULT_LOG_LEVEL, q };
}

export function queryFromLogFilters(filters: LogFilters): Record<string, string> {
  const query: Record<string, string> = {};
  if (filters.level !== DEFAULT_LOG_LEVEL) query.level = filters.level;
  if (filters.q) query.q = filters.q;
  return query;
}

/** One answer of `GET /v1/logs`: lines oldest first and where they sit in the ring. */
export interface LogPage {
  lines: LogLine[];
  epoch: string;
  oldestSeq: number;
  latestSeq: number;
  /** The cursor was from another process (or beyond the newest record): the server restarted. */
  reset: boolean;
}

const seqField = (value: unknown): number => (typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : 0);

export function toLogPage(body: unknown): LogPage {
  const raw = fieldsOf(body, () => new InvalidAnswerError("log records"));
  const lines = itemsOf(body, () => new InvalidAnswerError("log records")).map(toLogLine);
  return { lines, epoch: textOf(raw.epoch), oldestSeq: seqField(raw.oldestSeq), latestSeq: seqField(raw.latestSeq), reset: raw.reset === true };
}

interface LogQuery { level: LogLevel; q?: string; limit: number; before?: number; epoch?: string }

async function readLogs(api: ApiClient, query: LogQuery, signal?: AbortSignal): Promise<LogPage> {
  return toLogPage(await expectBody(api.GET("/v1/logs", { params: { query }, signal })));
}

/**
 * Where `missed` records are absent between two entries: the server's ring
 * evicted them before this view read them ("server"), or they arrived while
 * the view was paused beyond MAX_PENDING ("paused").
 */
export type GapCause = "server" | "paused";

/** What the page shows: a log line, or a marker where `missed` records are absent. */
export type LogEntry =
  | { kind: "line"; key: string; line: LogLine }
  | { kind: "gap"; key: string; missed: number; cause: GapCause };

const missedIn = (entries: readonly LogEntry[]) => entries.reduce((sum, entry) => sum + (entry.kind === "line" ? 1 : entry.missed), 0);

/**
 * Where the tail's next connection starts: after `position` of `epoch` (the
 * list's latestSeq, then the newest record seen). `after=0` replays the whole
 * ring (with a `gap` first when the ring already evicted records of this
 * epoch), so nothing written between the list read and the subscription is
 * lost. Before the first list answer (no epoch) it follows from now. A new
 * connection always sends this position again: `Last-Event-ID` cannot carry 0.
 */
export function tailStart(epoch: string, position: number): TailPosition | null {
  return epoch ? { after: position, epoch } : null;
}

const lineEntry = (epoch: string, line: LogLine): LogEntry => ({ kind: "line", key: `${epoch}:${line.seq}`, line });

/** Whether the tab is hidden, and a way to hear when that changes; tests pass a fake. */
export interface PageVisibility {
  hidden(): boolean;
  subscribe(listener: () => void): () => void;
}

export const documentVisibility: PageVisibility = {
  hidden: () => document.hidden,
  subscribe: (listener) => {
    document.addEventListener("visibilitychange", listener);
    return () => document.removeEventListener("visibilitychange", listener);
  },
};

export interface LogsStoreOptions {
  factory?: EventSourceFactory;
  now?: () => number;
  visibility?: PageVisibility;
}

/**
 * The server log page: the newest lines of the in-memory ring, older pages
 * by the backwards cursor, and a live tail with pause that resumes after the
 * last record seen (`?after=&epoch=`). Memory is bounded: MAX_LINES entries
 * on the page, MAX_PENDING while paused; what does not fit is counted.
 *
 * Lines of two server processes are never mixed: the ring's `epoch` names
 * the process, and a new epoch (a `reset` from a cursor, the stream's
 * `epoch` or `reset` event) clears the view with a visible notice and starts
 * over. Where the ring evicted records the stream did not deliver, a gap
 * marker says how many. Every list read belongs to one generation, started
 * by `load()` (a filter change): an answer of an older one is dropped.
 * Stopping the tail is remembered across filter changes; a hidden tab closes
 * its stream and resumes from its position when it is visible again.
 */
export class LogsStore {
  filters: LogFilters;
  entries: LogEntry[] = [];
  status: "loading" | "ready" | "error" = "loading";
  error: unknown = null;
  olderAvailable = false;
  loadingOlder = false;
  tailStatus: TailStatus = "off";
  tailError: unknown = null;
  paused = false;
  pending: LogEntry[] = [];
  /** Lines that arrived while paused beyond MAX_PENDING: not kept. */
  pendingOverflow = 0;
  /** Entries dropped from the top of the page (MAX_LINES). */
  trimmed = 0;
  /** Records the server skipped for this slow client. */
  serverDropped = 0;
  /** When the view last started over because the server restarted (ms), or 0. */
  restartedAt = 0;
  /** The polite announcement; changes at most every ANNOUNCE_EVERY_MS. */
  announcement = "";
  /** The ring the entries belong to ("" before the first answer). */
  epoch = "";
  readonly #api: ApiClient;
  readonly #tail: LogTail;
  readonly #now: () => number;
  /** The newest record seq this view covers in `epoch`: the tail resumes after it. */
  #position = 0;
  /** The epoch the view already started over for on this connection (a `reset` after its `epoch` event is the same restart). */
  #restartedFor = "";
  #gaps = 0;
  #controller: AbortController | null = null;
  readonly #visibility: PageVisibility;
  #unsubscribe: (() => void) | null = null;
  /** The admin wants the live tail (Stop sets it false until Start). */
  #wantTail = true;
  /** Visibility listener: one connection per visible tab. */
  readonly #visibilityChanged = () => {
    if (!this.#wantTail || this.status !== "ready") return;
    if (this.#visibility.hidden()) this.#tail.stop("hidden");
    else this.#tail.start();
  };
  #debounce: ReturnType<typeof setTimeout> | undefined;
  #unannounced = 0;
  #announcedAt = 0;
  #announce: (count: number) => string = (count) => String(count);

  constructor(api: ApiClient, filters: LogFilters, options: LogsStoreOptions = {}) {
    this.#api = api;
    this.filters = filters;
    this.#now = options.now ?? Date.now;
    this.#visibility = options.visibility ?? documentVisibility;
    this.#tail = new LogTail({
      api, factory: options.factory,
      filter: () => ({ level: this.filters.level, q: this.filters.q }),
      // The server takes positive cursors only: a view that has seen nothing of this ring follows from now.
      position: () => tailStart(this.epoch, this.#position),
      onLines: (lines) => runInAction(() => this.#arrived(lines)),
      onDropped: (count) => runInAction(() => { this.serverDropped += count; }),
      onEpoch: (event) => runInAction(() => this.#streamEpoch(event.epoch)),
      onReset: (event) => runInAction(() => this.#streamReset(event.epoch)),
      onGap: (event) => runInAction(() => this.#deliver([this.#gap(event.missed, "server")], 0)),
      onFailure: (error) => runInAction(() => { this.tailError = toLoadError(error); }),
      onStatus: (status) => runInAction(() => { this.tailStatus = status; }),
    });
    makeAutoObservable(this, { entries: observableRef, pending: observableRef }, { autoBind: true });
  }

  get tailing(): boolean {
    return this.tailStatus !== "off" && this.tailStatus !== "stopped";
  }

  get lineCount(): number {
    return this.entries.filter((entry) => entry.kind === "line").length;
  }

  get pendingCount(): number {
    return this.pending.filter((entry) => entry.kind === "line").length + this.pendingOverflow;
  }

  get queryTooLong(): boolean {
    return [...this.filters.q].length > MAX_LOG_QUERY_LENGTH;
  }

  /** The entries on the page as plain text, one per line; `gap` words a gap marker. */
  text(gap: (missed: number, cause: GapCause) => string): string {
    return this.entries.map((entry) => (entry.kind === "line" ? logLineText(entry.line) : gap(entry.missed, entry.cause))).join("\n");
  }

  /**
   * The view holds MAX_LINES entries: an older page would push out the
   * newest ones, so "older" is refused; a narrower filter reads again.
   */
  get full(): boolean {
    return this.entries.length >= MAX_LINES;
  }

  /** The page's wording of the polite announcement ("3 new lines"). */
  setAnnouncer(announce: (count: number) => string) {
    this.#announce = announce;
  }

  /** Reads the newest lines; the tail restarts with the new filters unless the admin stopped it. */
  async load(): Promise<void> {
    this.#unsubscribe ??= this.#visibility.subscribe(this.#visibilityChanged);
    this.#tail.stop();
    const controller = this.#newGeneration();
    this.status = "loading";
    this.error = null;
    this.tailError = null;
    this.restartedAt = 0;
    this.#resetView("");
    try {
      const page = await readLogs(this.#api, this.#query(), controller.signal);
      if (controller !== this.#controller) return;
      runInAction(() => {
        this.#showPage(page);
        this.status = "ready";
      });
      this.#startTailIfWanted();
    } catch (error) {
      if (controller !== this.#controller) return;
      runInAction(() => {
        this.error = toLoadError(error);
        this.status = "error";
      });
    }
  }

  /** The page before the first line shown (`?before=` with this epoch). A reset answer means the server restarted. */
  async loadOlder(): Promise<void> {
    const controller = this.#controller;
    const first = this.entries.find((entry) => entry.kind === "line");
    if (this.loadingOlder || !this.olderAvailable || this.full || !controller || !first || first.kind !== "line") return;
    this.loadingOlder = true;
    try {
      const page = await readLogs(this.#api, { ...this.#query(), before: first.line.seq, epoch: this.epoch }, controller.signal);
      if (controller !== this.#controller) return;
      runInAction(() => {
        this.loadingOlder = false;
        if (page.reset || page.epoch !== this.epoch) {
          this.#restarted(page.epoch);
          this.#showPage(page);
          // The live tail's position belonged to the earlier process: it starts again from this page.
          this.#tail.stop();
          this.#startTailIfWanted();
          return;
        }
        const room = Math.max(0, MAX_LINES - this.entries.length);
        const kept = page.lines.slice(Math.max(0, page.lines.length - room));
        this.entries = [...kept.map((line) => lineEntry(this.epoch, line)), ...this.entries];
        const oldest = page.lines[0];
        this.olderAvailable = kept.length === page.lines.length && page.lines.length >= HISTORY_LIMIT
          && oldest !== undefined && oldest.seq > page.oldestSeq;
      });
    } catch (error) {
      if (controller !== this.#controller) return;
      runInAction(() => {
        this.loadingOlder = false;
        this.tailError = toLoadError(error);
      });
    }
  }

  setLevel(level: LogLevel): Promise<void> {
    this.filters = { ...this.filters, level };
    clearTimeout(this.#debounce);
    return this.load();
  }

  /** Typed text: read 300 ms after the last keystroke, never above the server's 200 characters. */
  setQuery(q: string) {
    this.filters = { ...this.filters, q };
    clearTimeout(this.#debounce);
    if (this.queryTooLong) return;
    this.#debounce = setTimeout(() => void this.load(), QUERY_DEBOUNCE_MS);
  }

  syncFrom(filters: LogFilters): Promise<void> {
    if (filters.level === this.filters.level && filters.q === this.filters.q) return Promise.resolve();
    this.filters = filters;
    clearTimeout(this.#debounce);
    return this.load();
  }

  startTail() {
    this.tailError = null;
    this.#wantTail = true;
    this.#startTailIfWanted();
  }

  stopTail() {
    this.#wantTail = false;
    this.#tail.stop();
    this.resume();
  }

  pause() {
    this.paused = true;
  }

  /**
   * Shows the held entries and follows the tail again. What did not fit while
   * paused was the newest part: a gap marker stands at the seam between the
   * held entries and the live tail that continues after them.
   */
  resume() {
    this.paused = false;
    const held = this.pending;
    const overflow = this.pendingOverflow;
    this.pending = [];
    this.pendingOverflow = 0;
    this.#append(overflow > 0 ? [...held, this.#gap(overflow, "paused")] : held);
  }

  dismissRestart() {
    this.restartedAt = 0;
  }

  dispose() {
    clearTimeout(this.#debounce);
    this.#controller?.abort();
    this.#controller = null;
    this.#unsubscribe?.();
    this.#unsubscribe = null;
    this.#tail.stop();
  }

  /** A new generation of list reads: the old one's requests are cancelled and their answers dropped. */
  #newGeneration(): AbortController {
    this.#controller?.abort();
    const controller = new AbortController();
    this.#controller = controller;
    this.loadingOlder = false;
    return controller;
  }

  #startTailIfWanted() {
    if (!this.#wantTail || this.status !== "ready") return;
    if (this.#visibility.hidden()) {
      this.#tail.stop("hidden");
      return;
    }
    this.#tail.start();
  }

  #query(): LogQuery {
    return { level: this.filters.level, ...(this.filters.q ? { q: this.filters.q } : {}), limit: HISTORY_LIMIT };
  }

  /** The newest page of a ring: the view shows it and the tail resumes after the newest record the ring had. */
  #showPage(page: LogPage) {
    this.epoch = page.epoch;
    const newest = page.lines.at(-1)?.seq ?? 0;
    this.#position = Math.max(page.latestSeq, newest);
    this.entries = page.lines.map((line) => lineEntry(page.epoch, line));
    const oldest = page.lines[0];
    this.olderAvailable = page.lines.length >= HISTORY_LIMIT && oldest !== undefined && oldest.seq > page.oldestSeq;
  }

  #resetView(epoch: string) {
    this.entries = [];
    this.pending = [];
    this.pendingOverflow = 0;
    this.trimmed = 0;
    this.serverDropped = 0;
    this.olderAvailable = false;
    this.epoch = epoch;
    this.#position = 0;
  }

  /** The server restarted: the earlier process's lines leave the view, and a notice says so. */
  #restarted(epoch: string) {
    this.#resetView(epoch);
    this.#restartedFor = epoch;
    this.restartedAt = this.#now();
  }

  #streamEpoch(epoch: string) {
    this.#restartedFor = "";
    if (this.epoch && epoch !== this.epoch) this.#restarted(epoch);
    else this.epoch = epoch;
  }

  #streamReset(epoch: string) {
    if (this.#restartedFor === epoch) return;
    this.#restarted(epoch);
  }

  #arrived(lines: LogLine[]) {
    const fresh = lines.filter((line) => line.seq > this.#position);
    if (fresh.length === 0) return;
    this.#position = fresh.reduce((max, line) => Math.max(max, line.seq), this.#position);
    this.#deliver(fresh.map((line) => lineEntry(this.epoch, line)), fresh.length);
  }

  #deliver(entries: LogEntry[], lines: number) {
    if (lines > 0) {
      this.#unannounced += lines;
      this.#maybeAnnounce();
    }
    if (!this.paused) {
      this.#append(entries);
      return;
    }
    // Once anything overflowed, nothing more is held: the held part stays contiguous and one gap follows it.
    const room = this.pendingOverflow > 0 ? 0 : Math.max(0, MAX_PENDING - this.pending.length);
    this.pending = [...this.pending, ...entries.slice(0, room)];
    this.pendingOverflow += missedIn(entries.slice(room));
  }

  #gap(missed: number, cause: GapCause): LogEntry {
    return { kind: "gap", key: `gap-${++this.#gaps}`, missed, cause };
  }

  #append(entries: readonly LogEntry[]) {
    if (entries.length === 0) return;
    const all = [...this.entries, ...entries];
    const over = Math.max(0, all.length - MAX_LINES);
    if (over > 0) {
      this.trimmed += all.slice(0, over).filter((entry) => entry.kind === "line").length;
      this.olderAvailable = true;
    }
    this.entries = over > 0 ? all.slice(over) : all;
  }

  #maybeAnnounce() {
    const now = this.#now();
    if (now - this.#announcedAt < ANNOUNCE_EVERY_MS) return;
    this.#announcedAt = now;
    this.announcement = this.#announce(this.#unannounced);
    this.#unannounced = 0;
  }
}
