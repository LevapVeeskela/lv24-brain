import { isObservable } from "mobx";
import { describe, expect, it, vi } from "vitest";
import { ApiError, SessionChangingError, describeError } from "../api";
import { ResourceStore } from "./ResourceStore";

interface Item {
  id: string;
  name: string;
}

function deferred<T>() {
  let resolve: (value: T) => void = () => undefined;
  const promise = new Promise<T>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

describe("ResourceStore", () => {
  it("is loading before and during the first load, ready after; the value is held by reference", async () => {
    const item: Item = { id: "a", name: "A" };
    const store = new ResourceStore<Item>(async () => item);
    expect(store.view).toBe("loading");
    const load = store.load();
    expect(store.view).toBe("loading");
    await load;
    expect(store.view).toBe("ready");
    expect(store.value).toBe(item);
    expect(isObservable(store.value)).toBe(false);
  });

  it("a 404 or 403 is the error view, ready for describeError", async () => {
    const store = new ResourceStore<Item>(() => Promise.reject(new ApiError(404, "not_found", "no such item")));
    await store.load();
    expect(store.view).toBe("error");
    expect(describeError(store.error).kind).toBe("not_found");
    const forbidden = new ResourceStore<Item>(() => Promise.reject(new Response(null, { status: 403 })));
    await forbidden.load();
    expect(describeError(forbidden.error).kind).toBe("forbidden");
  });

  it("a call refused because its session ended shows no error: the page is being replaced", async () => {
    const store = new ResourceStore<Item>(() => Promise.reject(new SessionChangingError()));
    await store.load();
    expect(store.view).toBe("loading");
    expect(store.error).toBeNull();
  });

  it("reload() keeps the value on screen; a failure keeps it and sets refreshError", async () => {
    const loader = vi.fn()
      .mockResolvedValueOnce({ id: "a", name: "A" })
      .mockResolvedValueOnce({ id: "a", name: "A2" })
      .mockRejectedValueOnce(new Error("offline"));
    const store = new ResourceStore<Item>(loader);
    await store.load();
    const reloading = store.reload();
    expect(store.refreshing).toBe(true);
    expect(store.view).toBe("ready");
    await reloading;
    expect(store.value?.name).toBe("A2");
    await store.reload();
    expect(store.value?.name).toBe("A2");
    expect(store.refreshError).toBeInstanceOf(Error);
    expect(store.view).toBe("ready");
  });

  it("set() takes an action's answer and cancels a load in flight", async () => {
    const pending = deferred<Item>();
    const store = new ResourceStore<Item>(() => pending.promise);
    const load = store.load();
    store.set({ id: "a", name: "saved" });
    pending.resolve({ id: "a", name: "stale" });
    await load;
    expect(store.value?.name).toBe("saved");
    expect(store.view).toBe("ready");
  });

  it("dispose() aborts the load and drops its late answer; a new load cancels the old one", async () => {
    const first = deferred<Item>();
    let signal: AbortSignal | null = null;
    const store = new ResourceStore<Item>((given) => {
      signal = given;
      return first.promise;
    });
    const load = store.load();
    store.dispose();
    expect(signal!.aborted).toBe(true);
    first.resolve({ id: "a", name: "late" });
    await load;
    expect(store.value).toBeNull();

    const slow = deferred<Item>();
    const loader = vi.fn().mockReturnValueOnce(slow.promise).mockResolvedValueOnce({ id: "b", name: "B" });
    const latest = new ResourceStore<Item>(loader);
    const old = latest.load();
    await latest.load();
    slow.resolve({ id: "a", name: "A" });
    await old;
    expect(latest.value?.id).toBe("b");
  });
});
