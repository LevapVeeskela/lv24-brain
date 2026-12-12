import { makeAutoObservable, observableRef, runInAction } from "mobx";
import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, itemsOf, toLoadError } from "@/shared/lib";
import {
  DEFAULT_LOG_LEVEL, LineCursor, MAX_LOG_QUERY_LENGTH, isLogLevel, logLineText, toLogLine, type LogLevel, type LogLine,
} from "./logLine";
import { LogTail, type EventSourceFactory, type TailStatus } from "./LogTail";

/** The most lines held on the page; the oldest are dropped beyond it. */
export const MAX_LINES = 2000;
/** The most lines held back while paused; beyond it the newest are counted, not kept. */
export const MAX_PENDING = 1000;
/** Lines read first; "Show older" doubles it up to the server's maximum. */
export const HISTORY_LIMIT = 500;
export const MAX_HISTORY_LIMIT = 5000;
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

async function readLogs(api: ApiClient, query: { level: LogLevel; q?: string; since?: string; limit: number }, signal?: AbortSignal): Promise<LogLine[]> {
  const body = await expectBody(api.GET("/v1/logs", { params: { query }, signal }));
  return itemsOf(body, () => new InvalidAnswerError("log records")).map(toLogLine);
}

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
 * The server log page: the newest lines of the in-memory ring, older ones on
 * request, and a live tail with pause. Everything is bounded: MAX_LINES on
 * the page, MAX_PENDING while paused (and while a gap is read); what does
 * not fit is counted. Every list read belongs to one generation, started by
 * `load()` (a filter change): an answer of an older one is dropped. Stopping
 * the tail is remembered across filter changes; a hidden tab closes its
 * stream and reopens it, with the gap read, when it is visible again.
 */
export class LogsStore {
  filters: LogFilters;
  lines: LogLine[] = [];
  status: "loading" | "ready" | "error" = "loading";
  error: unknown = null;
  /** The newest `limit` lines matching were read; more may exist in the ring. */
  limit = HISTORY_LIMIT;
  olderAvailable = false;
  loadingOlder = false;
  tailStatus: TailStatus = "off";
  tailError: unknown = null;
  paused = false;
  pending: LogLine[] = [];
  /** Lines that arrived while paused beyond MAX_PENDING: not kept. */
  pendingOverflow = 0;
  /** Lines dropped from the top of the page (MAX_LINES). */
  trimmed = 0;
  /** Records the server skipped for this slow client. */
  serverDropped = 0;
  /** The polite announcement; changes at most every ANNOUNCE_EVERY_MS. */
  announcement = "";
  readonly #api: ApiClient;
  readonly #tail: LogTail;
  readonly #cursor = new LineCursor();
  readonly #now: () => number;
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
  /** Live lines held while the gap since the newest line is read. */
  #held: LogLine[] | null = null;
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
      onLines: (lines) => this.#arrived(lines),
      onDropped: (count) => runInAction(() => { this.serverDropped += count; }),
      onOpen: () => void this.#fillGap(),
      onFailure: (error) => runInAction(() => { this.tailError = toLoadError(error); }),
      onStatus: (status) => runInAction(() => { this.tailStatus = status; }),
    });
    makeAutoObservable(this, { lines: observableRef, pending: observableRef }, { autoBind: true });
  }

  get tailing(): boolean {
    return this.tailStatus !== "off" && this.tailStatus !== "stopped";
  }

  get pendingCount(): number {
    return this.pending.length + this.pendingOverflow;
  }

  get queryTooLong(): boolean {
    return [...this.filters.q].length > MAX_LOG_QUERY_LENGTH;
  }

  /** The lines on the page as plain text, one per line. */
  get text(): string {
    return this.lines.map(logLineText).join("\n");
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
    this.#resetLines();
    try {
      const lines = await readLogs(this.#api, this.#query(this.limit), controller.signal);
      if (controller.signal.aborted) return;
      runInAction(() => {
        this.#appendFresh(lines.filter((line) => this.#cursor.advance(line)));
        this.olderAvailable = lines.length >= this.limit && this.limit < MAX_HISTORY_LIMIT;
        this.status = "ready";
      });
      this.#startTailIfWanted();
    } catch (error) {
      if (controller.signal.aborted) return;
      runInAction(() => {
        this.error = toLoadError(error);
        this.status = "error";
      });
    }
  }

  /**
   * Older lines: the server reads the newest `limit` only (no cursor
   * backwards), so the page asks again with a doubled limit and puts the
   * lines before the first one shown in front.
   */
  async loadOlder(): Promise<void> {
    const controller = this.#controller;
    if (this.loadingOlder || !this.olderAvailable || !controller) return;
    const first = this.lines[0];
    const limit = Math.min(MAX_HISTORY_LIMIT, this.limit * 2);
    this.loadingOlder = true;
    try {
      const lines = await readLogs(this.#api, this.#query(limit), controller.signal);
      if (controller !== this.#controller) return;
      runInAction(() => {
        const older = first ? lines.filter((line) => line.seq < first.seq) : lines;
        const room = Math.max(0, MAX_LINES - this.lines.length);
        const kept = older.slice(Math.max(0, older.length - room));
        this.lines = [...kept, ...this.lines];
        this.limit = limit;
        this.olderAvailable = lines.length >= limit && limit < MAX_HISTORY_LIMIT && kept.length > 0;
        this.loadingOlder = false;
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
    this.limit = HISTORY_LIMIT;
    clearTimeout(this.#debounce);
    return this.load();
  }

  /** Typed text: read 300 ms after the last keystroke, never above the server's 200 characters. */
  setQuery(q: string) {
    this.filters = { ...this.filters, q };
    this.limit = HISTORY_LIMIT;
    clearTimeout(this.#debounce);
    if (this.queryTooLong) return;
    this.#debounce = setTimeout(() => void this.load(), QUERY_DEBOUNCE_MS);
  }

  syncFrom(filters: LogFilters): Promise<void> {
    if (filters.level === this.filters.level && filters.q === this.filters.q) return Promise.resolve();
    this.filters = filters;
    this.limit = HISTORY_LIMIT;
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

  /** Shows the held lines (and how many did not fit) and follows the tail again. */
  resume() {
    this.paused = false;
    const held = this.pending;
    this.pending = [];
    if (this.pendingOverflow > 0) this.trimmed += this.pendingOverflow;
    this.pendingOverflow = 0;
    this.#appendFresh(held);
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



  #query(limit: number) {
    return { level: this.filters.level, ...(this.filters.q ? { q: this.filters.q } : {}), limit };
  }

  #resetLines() {
    this.lines = [];
    this.pending = [];
    this.pendingOverflow = 0;
    this.trimmed = 0;
    this.serverDropped = 0;
    this.olderAvailable = false;
    this.#held = null;
    this.#cursor.reset();
  }

  /** A connection opened: read what was written since the newest line, then release the live lines held meanwhile. */
  async #fillGap(): Promise<void> {
    const controller = this.#controller;
    if (this.#held !== null || !controller) return;
    this.#held = [];
    const since = this.#cursor.time;
    let gap: LogLine[] = [];
    try {
      if (since) gap = await readLogs(this.#api, { ...this.#query(MAX_HISTORY_LIMIT), since }, controller.signal);
    } catch {
      // The live lines still come; a gap that could not be read is the only loss.
    }
    // A filter change since: its load() reset the held lines; this gap belongs to the old filters.
    if (controller !== this.#controller) return;
    runInAction(() => {
      const held = this.#held ?? [];
      this.#held = null;
      this.#deliver([...gap, ...held]);
    });
  }

  #arrived(lines: LogLine[]) {
    if (this.#held !== null) {
      this.#held.push(...lines);
      const over = this.#held.length - MAX_PENDING;
      if (over > 0) {
        this.#held.splice(0, over);
        runInAction(() => { this.trimmed += over; });
      }
      return;
    }
    runInAction(() => this.#deliver(lines));
  }

  #deliver(lines: LogLine[]) {
    const fresh = lines.filter((line) => this.#cursor.advance(line));
    if (fresh.length === 0) return;
    this.#unannounced += fresh.length;
    this.#maybeAnnounce();
    if (!this.paused) {
      this.#appendFresh(fresh);
      return;
    }
    const room = Math.max(0, MAX_PENDING - this.pending.length);
    this.pending = [...this.pending, ...fresh.slice(0, room)];
    this.pendingOverflow += Math.max(0, fresh.length - room);
  }

  #appendFresh(lines: readonly LogLine[]) {
    if (lines.length === 0) return;
    const all = [...this.lines, ...lines];
    const over = Math.max(0, all.length - MAX_LINES);
    this.trimmed += over;
    this.lines = over > 0 ? all.slice(over) : all;
  }

  #maybeAnnounce() {
    const now = this.#now();
    if (now - this.#announcedAt < ANNOUNCE_EVERY_MS) return;
    this.#announcedAt = now;
    this.announcement = this.#announce(this.#unannounced);
    this.#unannounced = 0;
  }
}
