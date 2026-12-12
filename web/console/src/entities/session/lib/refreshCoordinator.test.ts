import { describe, expect, it, vi } from "vitest";
import { fakeChannelHub, fakeLocks } from "../testing";
import { NetworkError, describeError } from "@/shared/api";
import { FALLBACK_BACKOFF_MS, LockTimeoutError, REFRESH_LOCK, RefreshCoordinator, isSessionBroadcast, type CoordinatorDeps, type LockManagerLike } from "./refreshCoordinator";

function deferred() {
  let resolve: (value: boolean) => void = () => undefined;
  const promise = new Promise<boolean>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

function coordinator(overrides: Partial<CoordinatorDeps<boolean>> = {}) {
  return new RefreshCoordinator<boolean>({
    locks: fakeLocks(), channel: null, refresh: async () => true, renewed: (outcome) => outcome,
    lockWait: () => new AbortController().signal,
    now: () => 1_000, random: () => 0.5, sleep: () => Promise.resolve(), ...overrides,
  });
}

describe("RefreshCoordinator", () => {
  it("shares one in-flight refresh between callers of one tab", async () => {
    const pending = deferred();
    const refresh = vi.fn(() => pending.promise);
    const tab = coordinator({ refresh });
    const calls = [tab.refresh(), tab.refresh(), tab.refresh()];
    await new Promise((resolve) => setTimeout(resolve, 0));
    pending.resolve(true);
    expect(await Promise.all(calls)).toEqual([true, true, true]);
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("two tabs never run their refresh at the same time (Web Lock)", async () => {
    const locks = fakeLocks();
    let running = 0;
    let overlap = false;
    const make = () => coordinator({
      locks,
      refresh: async () => {
        running += 1;
        overlap ||= running > 1;
        await new Promise((resolve) => setTimeout(resolve, 0));
        running -= 1;
        return true;
      },
    });
    const [first, second] = [make(), make()];
    await Promise.all([first.refresh(), second.refresh(), first.refresh(), second.refresh()]);
    expect(overlap).toBe(false);
  });

  it("uses the named lock", async () => {
    const request = vi.fn((_name: string, _options: { signal: AbortSignal }, callback: () => Promise<unknown>) => callback());
    const tab = coordinator({ locks: { request } as unknown as LockManagerLike });
    await tab.refresh();
    expect(request).toHaveBeenCalledWith(REFRESH_LOCK, { signal: expect.any(AbortSignal) }, expect.any(Function));
  });

  it("announces a successful refresh to the other tabs, with no token in the message", async () => {
    const hub = fakeChannelHub();
    const first = coordinator({ channel: hub.channel() });
    const second = coordinator({ channel: hub.channel() });
    const heard = vi.fn();
    second.subscribe(heard);
    await first.refresh();
    expect(hub.sent).toEqual([{ type: "refreshed", at: 1_000 }]);
    expect(heard).toHaveBeenCalledWith({ type: "refreshed", at: 1_000 });
  });

  it("does not announce a refused refresh", async () => {
    const hub = fakeChannelHub();
    await coordinator({ channel: hub.channel(), refresh: async () => false }).refresh();
    expect(hub.sent).toEqual([]);
  });

  it("propagates signed-out and signed-in to subscribers of the other tabs", () => {
    const hub = fakeChannelHub();
    const first = coordinator({ channel: hub.channel() });
    const second = coordinator({ channel: hub.channel() });
    const heard = vi.fn();
    second.subscribe(heard);
    first.announce("signed-out");
    first.announce("signed-in");
    expect(heard.mock.calls.map(([message]) => message.type)).toEqual(["signed-out", "signed-in"]);
  });

  it("ignores malformed messages", () => {
    expect(isSessionBroadcast({ type: "refreshed", at: 1 })).toBe(true);
    for (const value of [null, "refreshed", { type: "token", at: 1 }, { type: "refreshed" }, { type: "refreshed", at: Number.NaN }]) {
      expect(isSessionBroadcast(value)).toBe(false);
    }
  });

  it("falls back to a random back-off within the bound when there are no Web Locks", async () => {
    const sleep = vi.fn(() => Promise.resolve());
    const refresh = vi.fn(async () => true);
    await coordinator({ locks: null, sleep, random: () => 0.999, refresh }).refresh();
    expect(sleep).toHaveBeenCalledTimes(1);
    const [[wait]] = sleep.mock.calls as unknown as [[number]];
    expect(wait).toBeGreaterThanOrEqual(0);
    expect(wait).toBeLessThan(FALLBACK_BACKOFF_MS);
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("without Web Locks, cookie calls of one tab still run one after another", async () => {
    let running = 0;
    let overlap = false;
    const task = async () => {
      running += 1;
      overlap ||= running > 1;
      await new Promise((resolve) => setTimeout(resolve, 0));
      running -= 1;
      return true;
    };
    const tab = coordinator({ locks: null, refresh: task });
    await Promise.all([tab.exclusive(task), tab.refresh(), tab.exclusive(task)]);
    expect(overlap).toBe(false);
  });

  it("a failed cookie call does not block the queue", async () => {
    const tab = coordinator({ locks: null });
    await expect(tab.exclusive(async () => {
      throw new Error("down");
    })).rejects.toThrow("down");
    await expect(tab.refresh()).resolves.toBe(true);
  });

  it("gives up waiting for a lock another tab holds too long, without running the task", async () => {
    const locks = fakeLocks();
    const stuck = new Promise<boolean>(() => undefined);
    void coordinator({ locks }).exclusive(() => stuck);
    const wait = new AbortController();
    const refresh = vi.fn(async () => true);
    const waiting = coordinator({ locks, refresh, lockWait: () => wait.signal }).refresh();
    wait.abort(new DOMException("timed out", "TimeoutError"));
    await expect(waiting).rejects.toBeInstanceOf(LockTimeoutError);
    expect(describeError(await waiting.catch((caught: unknown) => caught)).kind).toBe("network");
    await expect(waiting).rejects.toBeInstanceOf(NetworkError);
    expect(refresh).not.toHaveBeenCalled();
  });

  it("a deadline that fires after the lock was taken does not turn the task into a lock timeout", async () => {
    const wait = new AbortController();
    const tab = coordinator({ lockWait: () => wait.signal, refresh: async () => {
      wait.abort();
      throw new Error("server said no");
    } });
    await expect(tab.refresh()).rejects.toThrow("server said no");
  });

  it("close() stops listening", () => {
    const hub = fakeChannelHub();
    const first = coordinator({ channel: hub.channel() });
    const second = coordinator({ channel: hub.channel() });
    const heard = vi.fn();
    second.subscribe(heard);
    second.close();
    first.announce("signed-out");
    expect(heard).not.toHaveBeenCalled();
  });
});
