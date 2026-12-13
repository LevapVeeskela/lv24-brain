import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { LogTail, PROBE_AFTER_FAILURES, RETRY_BASE_MS, RETRY_MAX_MS, STEADY_AFTER_MS, retryDelay, type EventSourceLike, type TailStatus } from "./LogTail";
import { HISTORY_LIMIT, LogsStore, MAX_LINES, MAX_PENDING, tailStart, type PageVisibility } from "./LogsStore";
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
    const tail = new LogTail({ api, factory, random: () => 0, filter: () => ({ level: "warn", q: "disk full" }), position: () => ({ after: 41, epoch: "e1" }),
      onLines: () => undefined, onDropped: () => undefined, onEpoch: () => undefined, onGap: () => undefined, onReset: () => undefined, onFailure: () => undefined, onStatus: (s) => statuses.push(s) });
    tail.start();
    await flush();
    const first = new URL(sources[0]?.url ?? "", "http://x");
    expect(first.pathname).toBe("/v1/logs/stream");
    expect(first.searchParams.get("ticket")).toBe("t-1");
    expect(first.searchParams.get("level")).toBe("warn");
    expect(first.searchParams.get("q")).toBe("disk full");
    expect(first.searchParams.get("after")).toBe("41");
    expect(first.searchParams.get("epoch")).toBe("e1");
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
    const tail = new LogTail({ api, factory, random: () => 0, filter: () => ({ level: DEFAULT_LOG_LEVEL, q: "" }), position: () => null,
      onLines: () => undefined, onDropped: () => undefined, onEpoch: () => undefined, onGap: () => undefined, onReset: () => undefined, onFailure: failure, onStatus: () => undefined });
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
    api: api.api, factory: api.factory, random: () => 0, filter: () => ({ level: DEFAULT_LOG_LEVEL, q: "" }), position: () => null,
    onLines: () => undefined, onDropped: () => undefined, onEpoch: () => undefined, onGap: () => undefined, onReset: () => undefined, onFailure: () => undefined, onStatus: () => undefined,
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
    const tail = new LogTail({ api, factory, filter: () => ({ level: DEFAULT_LOG_LEVEL, q: "" }), position: () => null,
      onLines: lines, onDropped: () => undefined, onEpoch: () => undefined, onGap: () => undefined, onReset: () => undefined, onFailure: () => undefined, onStatus: () => undefined });
    tail.start();
    await flush();
    tail.stop();
    sources[0]?.send("log", line(1));
    expect(lines).not.toHaveBeenCalled();
  });
});

describe("LogsStore", () => {
  const page = (items: ReturnType<typeof line>[], extra: Record<string, unknown> = {}) =>
    json(200, { items, epoch: "e1", oldestSeq: 1, latestSeq: items.at(-1)?.seq ?? 0, missed: 0, reset: false, ...extra });
  const store = (env: ReturnType<typeof setup>, options: { visibility?: PageVisibility; now?: () => number } = {}) =>
    new LogsStore(env.api, { level: DEFAULT_LOG_LEVEL, q: "" }, { factory: env.factory, visibility: options.visibility ?? visible, now: options.now });
  const msgs = (logs: LogsStore) => logs.entries.map((entry) => (entry.kind === "line" ? entry.line.msg : `gap ${entry.missed}`));
  const streamUrl = (source: FakeSource | undefined) => new URL(source?.url ?? "", "http://x").searchParams;

  it("adds live lines once, holds them while paused and shows them again on resume", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(1)]) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    const source = env.sources[0];
    expect(streamUrl(source).get("after")).toBe("1");
    expect(streamUrl(source).get("epoch")).toBe("e1");
    source?.open();
    source?.send("epoch", { epoch: "e1", oldestSeq: 1, latestSeq: 1 });
    source?.send("log", line(1));
    source?.send("log", line(2));
    expect(msgs(logs)).toEqual(["line 1", "line 2"]);
    logs.pause();
    source?.send("log", line(3));
    expect(msgs(logs)).toEqual(["line 1", "line 2"]);
    expect(logs.pendingCount).toBe(1);
    logs.resume();
    expect(msgs(logs)).toEqual(["line 1", "line 2", "line 3"]);
    logs.dispose();
  });

  it("resumes after a disconnect from the last seq and epoch, and marks a gap where it belongs", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(1)]) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    env.sources[0]?.open();
    env.sources[0]?.send("log", line(2));
    env.sources[0]?.fail();
    // The store's backoff has up to 20 % jitter.
    await vi.advanceTimersByTimeAsync(RETRY_BASE_MS * 1.2);
    await flush();
    const again = env.sources[1];
    expect(streamUrl(again).get("after")).toBe("2");
    expect(streamUrl(again).get("epoch")).toBe("e1");
    again?.open();
    again?.send("epoch", { epoch: "e1", oldestSeq: 9, latestSeq: 12 });
    again?.send("gap", { after: 2, oldestSeq: 9, missed: 6 });
    again?.send("log", line(9));
    expect(msgs(logs)).toEqual(["line 1", "line 2", "gap 6", "line 9"]);
    expect(logs.text((missed) => `[${missed} not kept]`)).toContain("[6 not kept]");
    logs.dispose();
  });

  it("on an empty ring subscribes from the ring's start, shows the first record, and reconnects from the start again", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([]) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    expect(streamUrl(env.sources[0]).get("after")).toBe("0");
    expect(streamUrl(env.sources[0]).get("epoch")).toBe("e1");
    env.sources[0]?.open();
    env.sources[0]?.fail();
    await vi.advanceTimersByTimeAsync(RETRY_BASE_MS * 1.2);
    await flush();
    const again = env.sources[1];
    expect(streamUrl(again).get("after")).toBe("0");
    expect(streamUrl(again).get("epoch")).toBe("e1");
    again?.open();
    again?.send("epoch", { epoch: "e1", oldestSeq: 1, latestSeq: 1 });
    again?.send("log", line(1));
    again?.send("log", line(1));
    expect(msgs(logs)).toEqual(["line 1"]);
    logs.dispose();
  });

  it("puts a gap from the ring's start (after 0) at the top", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([], { oldestSeq: 0, latestSeq: 0 }) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    const source = env.sources[0];
    source?.open();
    source?.send("epoch", { epoch: "e1", oldestSeq: 5, latestSeq: 6 });
    source?.send("gap", { after: 0, oldestSeq: 5, missed: 4 });
    source?.send("log", line(5));
    source?.send("log", line(6));
    expect(msgs(logs)).toEqual(["gap 4", "line 5", "line 6"]);
    logs.dispose();
  });

  it("replays from the list's position without duplicating the seam", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(1), line(2)]) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    expect(streamUrl(env.sources[0]).get("after")).toBe("2");
    env.sources[0]?.open();
    env.sources[0]?.send("log", line(2));
    env.sources[0]?.send("log", line(3));
    expect(msgs(logs)).toEqual(["line 1", "line 2", "line 3"]);
    logs.dispose();
  });

  it("starts over with a notice when the stream says the server restarted, never mixing two processes", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(7, "old process")]) : undefined));
    const logs = store(env, { now: () => 1_000 });
    await logs.load();
    await flush();
    const source = env.sources[0];
    source?.open();
    source?.send("epoch", { epoch: "e2", oldestSeq: 1, latestSeq: 3 });
    source?.send("reset", { after: 7, epoch: "e2", oldestSeq: 1, latestSeq: 3 });
    expect(logs.entries).toEqual([]);
    expect(logs.restartedAt).toBe(1_000);
    expect(logs.epoch).toBe("e2");
    source?.send("log", line(1, "new process"));
    expect(msgs(logs)).toEqual(["new process"]);
    logs.dispose();
  });

  it("starts over when a reset comes alone (the position was beyond the newest record)", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(7)]) : undefined));
    const logs = store(env, { now: () => 5 });
    await logs.load();
    await flush();
    env.sources[0]?.send("epoch", { epoch: "e1", oldestSeq: 1, latestSeq: 2 });
    env.sources[0]?.send("reset", { after: 7, epoch: "e1", oldestSeq: 1, latestSeq: 2 });
    expect(logs.entries).toEqual([]);
    expect(logs.restartedAt).toBe(5);
    env.sources[0]?.send("log", line(1, "replayed"));
    expect(msgs(logs)).toEqual(["replayed"]);
    logs.dispose();
  });

  it("pages older lines backwards with before= and the epoch", async () => {
    const newest = Array.from({ length: HISTORY_LIMIT }, (_, index) => line(index + 501));
    const env = setup((request) => {
      if (request.path !== "/v1/logs") return undefined;
      if (request.query.get("before") === "501") return page([line(499), line(500)], { latestSeq: 1000 });
      return page(newest);
    });
    const logs = store(env);
    await logs.load();
    expect(logs.olderAvailable).toBe(true);
    await logs.loadOlder();
    const older = env.requests.find((request) => request.query.get("before"));
    expect(older?.query.get("epoch")).toBe("e1");
    expect(msgs(logs).slice(0, 3)).toEqual(["line 499", "line 500", "line 501"]);
    expect(logs.olderAvailable).toBe(false);
    logs.dispose();
  });

  it("an older page answered with reset shows the new process's page with the notice", async () => {
    const env = setup((request) => {
      if (request.path !== "/v1/logs") return undefined;
      if (request.query.get("before")) return page([line(1, "after restart")], { epoch: "e2", reset: true, latestSeq: 1 });
      return page(Array.from({ length: HISTORY_LIMIT }, (_, index) => line(index + 10)));
    });
    const logs = store(env, { now: () => 9 });
    await logs.load();
    await flush();
    await logs.loadOlder();
    await flush();
    expect(msgs(logs)).toEqual(["after restart"]);
    expect(logs.epoch).toBe("e2");
    expect(logs.restartedAt).toBe(9);
    expect(streamUrl(env.sources.at(-1)).get("epoch")).toBe("e2");
    logs.dispose();
  });

  it("caps the page and the pause buffer and counts what did not fit", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([]) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    const source = env.sources[0];
    for (let seq = 1; seq <= MAX_LINES + 5; seq += 1) source?.send("log", line(seq));
    expect(logs.entries).toHaveLength(MAX_LINES);
    expect(logs.trimmed).toBe(5);
    logs.pause();
    for (let seq = MAX_LINES + 6; seq <= MAX_LINES + 5 + MAX_PENDING + 3; seq += 1) source?.send("log", line(seq));
    expect(logs.pending).toHaveLength(MAX_PENDING);
    expect(logs.pendingOverflow).toBe(3);
    logs.dispose();
  });

  it("on resume marks the lines that did not fit while paused at the seam, not as trimmed", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(1)], { latestSeq: 1 }) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    const source = env.sources[0];
    logs.pause();
    for (let seq = 2; seq <= MAX_PENDING + 4; seq += 1) source?.send("log", line(seq));
    expect(logs.pendingOverflow).toBe(3);
    logs.resume();
    const gap = logs.entries.at(-1);
    expect(gap).toMatchObject({ kind: "gap", missed: 3, cause: "paused" });
    expect(logs.entries.at(-2)).toMatchObject({ kind: "line", line: { seq: MAX_PENDING + 1 } });
    expect(logs.trimmed).toBe(0);
    source?.send("log", line(MAX_PENDING + 5));
    expect(logs.entries.at(-1)).toMatchObject({ kind: "line", line: { seq: MAX_PENDING + 5 } });
    expect(logs.text((missed, cause) => `[${cause} ${missed}]`).split("\n").at(-2)).toBe("[paused 3]");
    logs.dispose();
  });

  it("refuses older lines once the view is full", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([]) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    const source = env.sources[0];
    for (let seq = 1; seq <= MAX_LINES + 1; seq += 1) source?.send("log", line(seq));
    expect(logs.olderAvailable).toBe(true);
    expect(logs.full).toBe(true);
    const before = env.requests.length;
    await logs.loadOlder();
    expect(env.requests).toHaveLength(before);
    logs.dispose();
  });

  it("decides the first connection's position in one place", () => {
    expect(tailStart("", 5)).toBeNull();
    expect(tailStart("e1", 5)).toEqual({ after: 5, epoch: "e1" });
    expect(tailStart("e1", 0)).toEqual({ after: 0, epoch: "e1" });
  });

  /** A request the test answers when it wants. */
  function deferred() {
    let answer: (response: Response) => void = () => undefined;
    const promise = new Promise<Response>((resolve) => { answer = resolve; });
    return { promise, answer };
  }

  it("drops a late answer to 'show older' after a filter change", async () => {
    const older = deferred();
    const env = setup((request) => {
      if (request.path !== "/v1/logs") return undefined;
      if (request.query.get("before")) return older.promise;
      return request.query.get("level") === "warn" ? page([line(900, "warn")]) : page(Array.from({ length: HISTORY_LIMIT }, (_, i) => line(i + 600)));
    });
    const logs = store(env);
    await logs.load();
    const asking = logs.loadOlder();
    await flush();
    await logs.setLevel("warn");
    older.answer(page([line(1, "old info line")]));
    await asking;
    await flush();
    expect(msgs(logs)).toEqual(["warn"]);
    expect(logs.loadingOlder).toBe(false);
    logs.dispose();
  });

  it("remembers Stop across filter changes", async () => {
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(1)]) : undefined));
    const logs = store(env);
    await logs.load();
    await flush();
    expect(env.sources).toHaveLength(1);
    logs.stopTail();
    await logs.setLevel("error");
    await flush();
    expect(env.sources).toHaveLength(1);
    expect(logs.tailStatus).toBe("off");
    logs.startTail();
    await flush();
    expect(env.sources).toHaveLength(2);
    logs.dispose();
  });

  it("closes the stream while the tab is hidden and resumes from its position when visible", async () => {
    let hidden = true;
    let changed: () => void = () => undefined;
    const visibility: PageVisibility = { hidden: () => hidden, subscribe: (listener) => { changed = listener; return () => { changed = () => undefined; }; } };
    const env = setup((request) => (request.path === "/v1/logs" ? page([line(4)]) : undefined));
    const logs = store(env, { visibility });
    await logs.load();
    await flush();
    expect(env.sources).toHaveLength(0);
    expect(logs.tailStatus).toBe("hidden");
    hidden = false;
    changed();
    await flush();
    expect(streamUrl(env.sources[0]).get("after")).toBe("4");
    env.sources[0]?.send("log", line(5));
    hidden = true;
    changed();
    expect(env.sources[0]?.closed).toBe(true);
    hidden = false;
    changed();
    await flush();
    expect(streamUrl(env.sources[1]).get("after")).toBe("5");
    logs.dispose();
  });
});
