import { isObservable } from "mobx";
import { describe, expect, it, vi } from "vitest";
import { ApiError, SessionChangingError, describeError } from "../api";
import { OffsetListStore, type PageRequest } from "./OffsetListStore";

interface Row {
  id: string;
  n: number;
}

function deferred<T>() {
  let resolve: (value: T) => void = () => undefined;
  let reject: (error: unknown) => void = () => undefined;
  const promise = new Promise<T>((done, fail) => {
    resolve = done;
    reject = fail;
  });
  return { promise, resolve, reject };
}

const row = (n: number): Row => ({ id: `r${n}`, n });
const keyOf = (item: Row) => item.id;
/** Rows 0..total-1, served `limit` at a time from `offset`. */
const rows = (total: number) => vi.fn(async ({ limit, offset }: PageRequest) => ({
  items: Array.from({ length: Math.max(0, Math.min(limit, total - offset)) }, (_, index) => row(offset + index)),
}));
const list = (loader: (request: PageRequest) => Promise<{ items: Row[]; total?: number }>, pageSize = 2) =>
  new OffsetListStore<Row>(loader, { pageSize, keyOf });

describe("OffsetListStore", () => {
  it("starts in the loading view, never empty, before the first load", () => {
    expect(list(rows(0)).view).toBe("loading");
  });

  it("loads the first page, then the next ones with limit + offset, until a short page", async () => {
    const loader = rows(5);
    const store = list(loader);
    const first = store.load();
    expect(store.view).toBe("loading");
    await first;
    expect(store.view).toBe("filled");
    await store.loadMore();
    await store.loadMore();
    expect(store.items.map((item) => item.n)).toEqual([0, 1, 2, 3, 4]);
    expect(store.hasMore).toBe(false);
    expect(loader.mock.calls.map(([request]) => [request.limit, request.offset])).toEqual([[2, 0], [2, 2], [2, 4]]);
    await store.loadMore();
    expect(loader).toHaveBeenCalledTimes(3);
  });

  it("shows empty for no rows", async () => {
    const store = list(rows(0));
    await store.load();
    expect(store.view).toBe("empty");
  });

  it("holds rows by reference: no deep proxies, row identity preserved", async () => {
    const first = row(1);
    const store = list(async () => ({ items: [first] }));
    await store.load();
    expect(store.items[0]).toBe(first);
    expect(isObservable(store.items)).toBe(false);
    expect(isObservable(store.items[0])).toBe(false);
  });

  it("a failed first page is the error view; load() is the retry", async () => {
    const failure = new ApiError(503, "unavailable", "down");
    const loader = vi.fn().mockRejectedValueOnce(failure).mockResolvedValueOnce({ items: [row(1)] });
    const store = list(loader);
    await store.load();
    expect(store.view).toBe("error");
    expect(store.error).toBe(failure);
    await store.load();
    expect(store.view).toBe("filled");
    expect(store.error).toBeNull();
  });

  it("a raw Response thrown by a loader becomes an ApiError for describeError", async () => {
    const store = list(() => Promise.reject(new Response(null, { status: 404 })));
    await store.load();
    expect(store.error).toBeInstanceOf(ApiError);
    expect(describeError(store.error).kind).toBe("not_found");
  });

  it("a failed further page keeps the rows and reports moreError; loadMore() retries it", async () => {
    const failure = new Error("offline");
    const loader = vi.fn()
      .mockResolvedValueOnce({ items: [row(1), row(2)] })
      .mockRejectedValueOnce(failure)
      .mockResolvedValueOnce({ items: [row(3)] });
    const store = list(loader);
    await store.load();
    await store.loadMore();
    expect(store.view).toBe("filled");
    expect(store.items).toHaveLength(2);
    expect(store.moreError).toBe(failure);
    expect(store.loadingMore).toBe(false);
    await store.loadMore();
    expect(store.moreError).toBeNull();
    expect(store.items.map((item) => item.n)).toEqual([1, 2, 3]);
  });

  it("a row created by an action and prepended does not shift the next page", async () => {
    const server = Array.from({ length: 6 }, (_, index) => row(index));
    const store = list(async ({ limit, offset }) => ({ items: server.slice(offset, offset + limit) }));
    await store.load();
    const created = { id: "new", n: -1 };
    server.unshift(created); // the server lists the new row first
    store.prepend(created);
    await store.loadMore();
    expect(store.items.map(keyOf)).toEqual(["new", "r0", "r1", "r2", "r3"]);
  });

  it("drops rows already shown when a page arrives (rows inserted elsewhere between pages)", async () => {
    const server = Array.from({ length: 6 }, (_, index) => row(index));
    const store = list(async ({ limit, offset }) => ({ items: server.slice(offset, offset + limit) }));
    await store.load();
    server.unshift({ id: "other", n: -1 }); // another user created a row: r1 moves into the next page
    await store.loadMore();
    const keys = store.items.map(keyOf);
    expect(new Set(keys).size).toBe(keys.length);
    expect(keys).toEqual(["r0", "r1", "r2"]);
  });

  it("replace, remove and prepend change single rows and keep the paging offset right", async () => {
    const loader = rows(6);
    const store = list(loader);
    await store.load();
    store.replace("r1", { id: "r1", n: 100 });
    expect(store.items.map((item) => item.n)).toEqual([0, 100]);
    store.remove("r0");
    expect(store.items.map(keyOf)).toEqual(["r1"]);
    expect(store.offset).toBe(1);
    store.prepend({ id: "new", n: -1 });
    expect(store.items.map(keyOf)).toEqual(["new", "r1"]);
    expect(store.offset).toBe(2);
    store.remove("missing");
    expect(store.offset).toBe(2);
  });

  it("reload() refreshes in place: rows stay on screen, as many rows are reloaded, replaced at once", async () => {
    let version = 0;
    const loader = vi.fn(async ({ limit, offset }: PageRequest) => ({
      items: Array.from({ length: limit }, (_, index) => ({ id: `r${offset + index}`, n: version })),
    }));
    const store = list(loader);
    await store.load();
    await store.loadMore();
    version = 1;
    const reloading = store.reload();
    expect(store.refreshing).toBe(true);
    expect(store.view).toBe("filled");
    expect(store.items).toHaveLength(4);
    await reloading;
    expect(loader.mock.calls.at(-1)?.[0]).toMatchObject({ limit: 4, offset: 0 });
    expect(store.items.map((item) => item.n)).toEqual([1, 1, 1, 1]);
    expect(store.refreshing).toBe(false);
  });

  it("reload() asks for at most maxReloadPages pages", async () => {
    const loader = rows(100);
    const store = new OffsetListStore<Row>(loader, { pageSize: 2, keyOf, maxReloadPages: 2 });
    await store.load();
    for (let page = 0; page < 4; page += 1) await store.loadMore();
    await store.reload();
    expect(loader.mock.calls.at(-1)?.[0]).toMatchObject({ limit: 4, offset: 0 });
    expect(store.items).toHaveLength(4);
    expect(store.hasMore).toBe(true);
  });

  it("a failed reload keeps the old rows and exposes refreshError", async () => {
    const failure = new Error("offline");
    const loader = vi.fn().mockResolvedValueOnce({ items: [row(1)] }).mockRejectedValueOnce(failure);
    const store = list(loader);
    await store.load();
    const before = store.items;
    await store.reload();
    expect(store.items).toBe(before);
    expect(store.refreshError).toBe(failure);
    expect(store.view).toBe("filled");
  });

  it("dispose() aborts the request in flight and drops its late answer", async () => {
    const pending = deferred<{ items: Row[] }>();
    let signal: AbortSignal | null = null;
    const store = list((request) => {
      signal = request.signal;
      return pending.promise;
    });
    const load = store.load();
    store.dispose();
    expect(signal!.aborted).toBe(true);
    pending.resolve({ items: [row(1)] });
    await load;
    expect(store.items).toEqual([]);
    expect(store.view).toBe("loading");
    expect(store.error).toBeNull();
  });

  it("a new load cancels the previous one (latest wins)", async () => {
    const slow = deferred<{ items: Row[] }>();
    const loader = vi.fn().mockReturnValueOnce(slow.promise).mockResolvedValueOnce({ items: [row(2)] });
    const store = list(loader);
    const first = store.load();
    await store.load();
    slow.resolve({ items: [row(1)] });
    await first;
    expect(store.items.map(keyOf)).toEqual(["r2"]);
  });

  it("an abort error is not shown as an error", async () => {
    const store = list(() => Promise.reject(new DOMException("aborted", "AbortError")));
    await store.load();
    expect(store.error).toBeNull();
  });

  it("a call refused because its session ended is not shown as an error either", async () => {
    const store = list(() => Promise.reject(new SessionChangingError()));
    await store.load();
    expect(store.error).toBeNull();
    expect(store.view).toBe("loading");
  });

  it("appends rows read outside the paging at the end, without copies", async () => {
    const store = new OffsetListStore<{ id: string }>(async () => ({ items: [{ id: "a" }, { id: "b" }], total: 2 }), { pageSize: 50, keyOf: (row) => row.id });
    await store.load();
    expect(store.append([{ id: "b" }, { id: "c" }])).toBe(1);
    expect(store.items.map((row) => row.id)).toEqual(["a", "b", "c"]);
    expect(store.offset).toBe(3);
    expect(store.append([{ id: "c" }])).toBe(0);
  });
});

describe("OffsetListStore total", () => {
  it("is taken only from the page the list keeps, and follows remove and prepend", async () => {
    const answers = [deferred<{ items: Row[]; total: number }>(), deferred<{ items: Row[]; total: number }>()];
    let call = 0;
    const store = list(() => answers[call++]!.promise);
    const stale = store.load();
    const kept = store.load();
    answers[1]!.resolve({ items: [row(1), row(2)], total: 5 });
    await kept;
    answers[0]!.resolve({ items: [row(9)], total: 99 });
    await stale;
    expect(store.total).toBe(5);
    expect(store.items.map((item) => item.n)).toEqual([1, 2]);
    store.remove("r1");
    expect(store.total).toBe(4);
    store.prepend(row(7));
    expect(store.total).toBe(5);
    store.prepend(row(7));
    expect(store.total).toBe(5);
  });

  it("stays null without a server total", async () => {
    const store = list(rows(3));
    await store.load();
    store.remove("r0");
    expect(store.total).toBeNull();
  });
});
