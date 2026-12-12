import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { LogTail, PROBE_AFTER_FAILURES, RETRY_BASE_MS, RETRY_MAX_MS, STEADY_AFTER_MS, retryDelay, type EventSourceLike, type TailStatus } from "./LogTail";
import { LogsStore, MAX_LINES, MAX_PENDING, type PageVisibility } from "./LogsStore";
import { DEFAULT_LOG_LEVEL } from "./logLine";

/** A fake EventSource: the test opens it, sends events and fails it. */
class FakeSource implements EventSourceLike {
  onopen: ((event: Event) => void) | null = null;
  onerror: ((event: Event) => void) | null = null;
  closed = false;
  readonly #listeners = new Map<string, Array<(event: MessageEvent<string>) => void>>();
  constructor(readonly url: string) {}
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void) {
    this.#listeners.set(type, [...(this.#listeners.get(type) ?? []), listener]);
  }
  close() { this.closed = true; }
  open() { this.onopen?.(new Event("open")); }
  fail() { this.onerror?.(new Event("error")); }
  send(type: string, data: unknown) {
    for (const listener of this.#listeners.get(type) ?? []) listener(new MessageEvent(type, { data: JSON.stringify(data) }));
  }
}

const line = (seq: number, msg = `line ${seq}`, time = new Date(Date.UTC(2026, 11, 12, 10, 0, seq)).toISOString()) =>
  ({ seq, time, level: "INFO", msg, attrs: {} });

function setup(handler: Parameters<typeof fakeApi>[0] = () => undefined) {
  let tickets = 0;
  const sources: FakeSource[] = [];
  const { api, requests } = fakeApi((request) => {
    const answer = handler(request);
    if (answer) return answer;
    if (request.method === "POST" && request.path === "/v1/events/ticket") return json(201, { ticket: `t-${++tickets}`, expiresAt: "2026-12-12T10:01:00Z" });
    if (request.path === "/v1/logs") return json(200, { items: [] });
    return undefined;
  });
  const factory = (url: string) => {
    const source = new FakeSource(url);
    sources.push(source);
    return source;
  };
  return { api, requests, sources, factory };
}

/** Node has no document: the store is told the tab is visible. */
const visible: PageVisibility = { hidden: () => false, subscribe: () => () => undefined };

const flush = async () => { for (let i = 0; i < 10; i += 1) await Promise.resolve(); await vi.advanceTimersByTimeAsync(0); };

beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => { vi.useRealTimers(); });

describe("retryDelay", () => {
  it("doubles from one second to at most thirty, with at most 20 % jitter", () => {
    expect(retryDelay(0, () => 0)).toBe(RETRY_BASE_MS);
    expect(retryDelay(3, () => 0)).toBe(8 * RETRY_BASE_MS);
    expect(retryDelay(20, () => 0)).toBe(RETRY_MAX_MS);
    expect(retryDelay(20, () => 1)).toBe(RETRY_MAX_MS * 1.2);
  });
});

describe("LogTail", () => {
  it("takes a fresh ticket for every connection and puts it only in the stream URL", async () => {
    const { api, requests, sources, factory } = setup();
    const statuses: TailStatus[] = [];
    const tail = new LogTail({ api, factory, random: () => 0, filter: () => ({ level: "warn", q: "disk full" }),
      onLines: () => undefined, onDropped: () => undefined, onOpen: () => undefined, onFailure: () => undefined, onStatus: (s) => statuses.push(s) });
    tail.start();
    await flush();
    const first = new URL(sources[0]?.url ?? "", "http://x");
    expect(first.pathname).toBe("/v1/logs/stream");
    expect(first.searchParams.get("ticket")).toBe("t-1");
    expect(first.searchParams.get("level")).toBe("warn");
    expect(first.searchParams.get("q")).toBe("disk full");
    sources[0]?.fail();
    expect(sources[0]?.closed).toBe(true);
    await vi.advanceTimersByTimeAsync(RETRY_BASE_MS);
    await flush();
    expect(new URL(sources[1]?.url ?? "", "http://x").searchParams.get("ticket")).toBe("t-2");
    expect(requests.filter((request) => request.path === "/v1/events/ticket")).toHaveLength(2);
    expect(statuses).toContain("retrying");
    tail.stop();
    expect(sources[1]?.closed).toBe(true);
  });

  it("backs off on repeated failures and probes the log route before giving up on a 403", async () => {
    let forbidden = false;
    const { api, sources, factory } = setup((request) => (forbidden && request.path === "/v1/logs" ? apiError(403, "forbidden") : undefined));
    const failure = vi.fn();
    const tail = new LogTail({ api, factory, random: () => 0, filter: () => ({ level: DEFAULT_LOG_LEVEL, q: "" }),
      onLines: () => undefined, onDropped: () => undefined, onOpen: () => undefined, onFailure: failure, onStatus: () => undefined });
    tail.start();
    await flush();
    for (let attempt = 0; attempt < PROBE_AFTER_FAILURES; attempt += 1) {
      sources.at(-1)?.fail();
      await vi.advanceTimersByTimeAsync(RETRY_BASE_MS * 2 ** attempt - 1);
      expect(sources).toHaveLength(attempt + 1);
      await vi.advanceTimersByTimeAsync(1);
      await flush();
    }
    expect(sources).toHaveLength(PROBE_AFTER_FAILURES + 1);
    forbidden = true;
    sources.at(-1)?.fail();
    await vi.advanceTimersByTimeAsync(RETRY_MAX_MS);
    await flush();
    expect(failure).toHaveBeenCalledOnce();
    expect(tail.running).toBe(false);
    expect(sources).toHaveLength(PROBE_AFTER_FAILURES + 1);
  });

  const quietTail = (api: Parameters<typeof setup>[0] extends never ? never : ReturnType<typeof setup>) => new LogTail({
    api: api.api, factory: api.factory, random: () => 0, filter: () => ({ level: DEFAULT_LOG_LEVEL, q: "" }),
    onLines: () => undefined, onDropped: () => undefined, onOpen: () => undefined, onFailure: () => undefined, onStatus: () => undefined,
  });

  it("keeps the delay growing when a stream opens and closes at once", async () => {
    const env = setup();
    const tail = quietTail(env);
    tail.start();
    await flush();
    for (let attempt = 0; attempt < PROBE_AFTER_FAILURES; attempt += 1) {
      env.sources.at(-1)?.open();
      env.sources.at(-1)?.fail();
      await vi.advanceTimersByTimeAsync(RETRY_BASE_MS * 2 ** attempt - 1);
      expect(env.sources, `attempt ${attempt}`).toHaveLength(attempt + 1);
      await vi.advanceTimersByTimeAsync(1);
      await flush();
    }
    expect(env.sources).toHaveLength(PROBE_AFTER_FAILURES + 1);
    tail.stop();
  });

  it("starts the backoff again after a stream stayed open 10 s or delivered a line", async () => {
    const env = setup();
    const tail = quietTail(env);
    tail.start();
    await flush();
    env.sources[0]?.fail();
    await vi.advanceTimersByTimeAsync(RETRY_BASE_MS);
    await flush();
    env.sources[1]?.open();
    await vi.advanceTimersByTimeAsync(STEADY_AFTER_MS);
    env.sources[1]?.fail();
    await vi.advanceTimersByTimeAsync(RETRY_BASE_MS);
    await flush();
    expect(env.sources).toHaveLength(3);
    env.sources[2]?.fail();
    await vi.advanceTimersByTimeAsync(2 * RETRY_BASE_MS);
    await flush();
    expect(env.sources).toHaveLength(4);
    env.sources[3]?.open();
    env.sources[3]?.send("log", line(1));
    env.sources[3]?.fail();
    await vi.advanceTimersByTimeAsync(RETRY_BASE_MS);
    await flush();
    expect(env.sources).toHaveLength(5);
    tail.stop();
  });

  it("ignores events of a connection it already closed", async () => {
    const { api, sources, factory } = setup();
    const lines = vi.fn();
    const tail = new LogTail({ api, factory, filter: () => ({ level: DEFAULT_LOG_LEVEL, q: "" }),
      onLines: lines, onDropped: () => undefined, onOpen: () => undefined, onFailure: () => undefined, onStatus: () => undefined });
    tail.start();
    await flush();
    tail.stop();
    sources[0]?.send("log", line(1));
    expect(lines).not.toHaveBeenCalled();
  });
});

describe("LogsStore", () => {
  it("adds live lines once, holds them while paused and shows them again on resume", async () => {
    const { api, sources, factory } = setup((request) => (request.path === "/v1/logs" && !request.query.get("since") ? json(200, { items: [line(1), line(2)] }) : undefined));
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility: visible });
    await store.load();
    await flush();
    sources[0]?.open();
    await flush();
    sources[0]?.send("log", line(2));
    sources[0]?.send("log", line(3));
    expect(store.lines.map((item) => item.seq)).toEqual([1, 2, 3]);
    store.pause();
    sources[0]?.send("log", line(4));
    expect(store.lines).toHaveLength(3);
    expect(store.pendingCount).toBe(1);
    store.resume();
    expect(store.lines.map((item) => item.seq)).toEqual([1, 2, 3, 4]);
    store.dispose();
    expect(sources[0]?.closed).toBe(true);
  });

  it("keeps lines after a server restart (sequence numbers start again with later times)", async () => {
    const { api, sources, factory } = setup((request) => (request.path === "/v1/logs" && !request.query.get("since") ? json(200, { items: [line(40)] }) : undefined));
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility: visible });
    await store.load();
    await flush();
    sources[0]?.open();
    await flush();
    sources[0]?.send("log", line(1, "after restart", "2026-12-12T11:00:00.5Z"));
    expect(store.lines.map((item) => item.msg)).toEqual(["line 40", "after restart"]);
    store.dispose();
  });

  it("caps the page and the pause buffer and counts what did not fit", async () => {
    const { api, sources, factory } = setup();
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility: visible });
    await store.load();
    await flush();
    sources[0]?.open();
    await flush();
    for (let seq = 1; seq <= MAX_LINES + 5; seq += 1) sources[0]?.send("log", line(seq, `l${seq}`, new Date(Date.UTC(2026, 11, 12) + seq * 1000).toISOString()));
    expect(store.lines).toHaveLength(MAX_LINES);
    expect(store.trimmed).toBe(5);
    store.pause();
    for (let seq = MAX_LINES + 6; seq <= MAX_LINES + 6 + MAX_PENDING + 2; seq += 1) {
      sources[0]?.send("log", line(seq, `l${seq}`, new Date(Date.UTC(2026, 11, 12) + seq * 1000).toISOString()));
    }
    expect(store.pending).toHaveLength(MAX_PENDING);
    expect(store.pendingCount).toBe(MAX_PENDING + 3);
    store.dispose();
  });

  /** A request the test answers when it wants. */
  function deferred() {
    let answer: (response: Response) => void = () => undefined;
    const promise = new Promise<Response>((resolve) => { answer = resolve; });
    return { promise, answer };
  }

  it("drops a late answer to 'show older' after a filter change", async () => {
    const older = deferred();
    const { api, factory } = setup((request) => {
      if (request.path !== "/v1/logs") return undefined;
      if (request.query.get("limit") === "1000") return older.promise;
      return json(200, { items: Array.from({ length: request.query.get("level") === "warn" ? 1 : 500 }, (_, i) => line(i + 600, request.query.get("level") ?? "info")) });
    });
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility: visible });
    await store.load();
    const asking = store.loadOlder();
    await flush();
    await store.setLevel("warn");
    older.answer(json(200, { items: [line(1, "old info line")] }));
    await asking;
    await flush();
    expect(store.lines.map((item) => item.msg)).toEqual(["warn"]);
    expect(store.loadingOlder).toBe(false);
    store.dispose();
  });

  it("drops a late gap read after a filter change, and caps the lines held while a gap is read", async () => {
    const gap = deferred();
    const { api, sources, factory } = setup((request) => {
      if (request.path !== "/v1/logs") return undefined;
      if (request.query.get("since")) return gap.promise;
      return json(200, { items: [line(1)] });
    });
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility: visible });
    await store.load();
    await flush();
    sources[0]?.open();
    for (let seq = 2; seq <= MAX_PENDING + 4; seq += 1) sources[0]?.send("log", line(seq, `l${seq}`, new Date(Date.UTC(2026, 11, 12) + seq * 1000).toISOString()));
    expect(store.trimmed).toBe(3);
    await store.setLevel("warn");
    gap.answer(json(200, { items: [line(9000, "gap of the old filter")] }));
    await flush();
    expect(store.lines.map((item) => item.msg)).toEqual(["line 1"]);
    store.dispose();
  });

  it("remembers Stop across filter changes", async () => {
    const { api, sources, factory } = setup();
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility: visible });
    await store.load();
    await flush();
    expect(sources).toHaveLength(1);
    store.stopTail();
    await store.setLevel("error");
    await flush();
    expect(sources).toHaveLength(1);
    expect(store.tailStatus).toBe("off");
    store.startTail();
    await flush();
    expect(sources).toHaveLength(2);
    store.dispose();
  });

  it("closes the stream while the tab is hidden and reopens it with the gap read when visible", async () => {
    let hidden = true;
    let changed: () => void = () => undefined;
    const visibility: PageVisibility = { hidden: () => hidden, subscribe: (listener) => { changed = listener; return () => { changed = () => undefined; }; } };
    const { api, requests, sources, factory } = setup((request) => (request.path === "/v1/logs" && !request.query.get("since") ? json(200, { items: [line(1)] }) : undefined));
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility });
    await store.load();
    await flush();
    expect(sources).toHaveLength(0);
    expect(store.tailStatus).toBe("hidden");
    hidden = false;
    changed();
    await flush();
    expect(sources).toHaveLength(1);
    sources[0]?.open();
    await flush();
    expect(requests.some((request) => request.query.get("since") === line(1).time)).toBe(true);
    hidden = true;
    changed();
    expect(sources[0]?.closed).toBe(true);
    expect(store.tailStatus).toBe("hidden");
    store.dispose();
  });

  it("fills the gap after a reconnect from the newest line it holds", async () => {
    const { api, requests, sources, factory } = setup((request) => {
      if (request.path !== "/v1/logs") return undefined;
      return request.query.get("since") ? json(200, { items: [line(5), line(6)] }) : json(200, { items: [line(5)] });
    });
    const store = new LogsStore(api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory, visibility: visible });
    await store.load();
    await flush();
    sources[0]?.open();
    await flush();
    expect(requests.find((request) => request.query.get("since"))?.query.get("since")).toBe(line(5).time);
    expect(store.lines.map((item) => item.seq)).toEqual([5, 6]);
    store.dispose();
  });
});
