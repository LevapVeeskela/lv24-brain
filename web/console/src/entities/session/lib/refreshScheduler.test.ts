import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fakeVisibility } from "../testing";
import { MAX_LEAD_MS, MIN_DELAY_MS, RefreshScheduler, refreshDelay } from "./refreshScheduler";

describe("refreshDelay", () => {
  it("renews a 15-minute token a minute plus jitter early", () => {
    const fifteen = 15 * 60_000;
    expect(refreshDelay(fifteen, 0)).toBe(fifteen - MAX_LEAD_MS);
    expect(refreshDelay(fifteen, 1)).toBe(fifteen - MAX_LEAD_MS - 15_000);
  });
  it("scales the lead for a short token and keeps a floor", () => {
    expect(refreshDelay(10_000, 0)).toBe(7_500);
    expect(refreshDelay(10_000, 1)).toBe(6_500);
    expect(refreshDelay(0, 0.5)).toBe(MIN_DELAY_MS);
    expect(refreshDelay(-5_000, 0.5)).toBe(MIN_DELAY_MS);
  });
});

describe("RefreshScheduler (fake time)", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(Date.parse("2026-12-12T10:00:00Z"));
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  function scheduler(visible = true) {
    const visibility = fakeVisibility(visible);
    const refresh = vi.fn();
    const instance = new RefreshScheduler({
      timers: { setTimeout: (callback, ms) => setTimeout(callback, ms), clearTimeout: (handle) => clearTimeout(handle as number) },
      visibility, now: () => Date.now(), random: () => 0, refresh,
    });
    return { instance, visibility, refresh };
  }

  it("fires shortly before expiry while visible", () => {
    const { instance, refresh } = scheduler();
    instance.schedule(Date.now() + 10_000);
    vi.advanceTimersByTime(7_499);
    expect(refresh).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("does not fire while hidden; refreshes as soon as the tab is visible again", () => {
    const { instance, visibility, refresh } = scheduler(false);
    instance.schedule(Date.now() + 10_000);
    vi.advanceTimersByTime(60_000);
    expect(refresh).not.toHaveBeenCalled();
    visibility.set(true);
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("refreshes first on becoming visible with an expired token, even before the timer", () => {
    const { instance, visibility, refresh } = scheduler(true);
    instance.schedule(Date.now() + 10_000);
    visibility.set(false);
    vi.setSystemTime(Date.now() + 20_000); // the machine slept: no timer ran
    visibility.set(true);
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("becoming visible early does nothing", () => {
    const { instance, visibility, refresh } = scheduler(true);
    instance.schedule(Date.now() + 10_000);
    visibility.set(false);
    visibility.set(true);
    expect(refresh).not.toHaveBeenCalled();
  });

  it("cancel() leaves no timer and no listener", () => {
    const { instance, visibility, refresh } = scheduler(true);
    instance.schedule(Date.now() + 10_000);
    instance.cancel();
    expect(vi.getTimerCount()).toBe(0);
    vi.setSystemTime(Date.now() + 20_000);
    visibility.set(true);
    expect(refresh).not.toHaveBeenCalled();
    expect(instance.active()).toBe(false);
  });

  it("schedule() replaces the previous plan", () => {
    const { instance, refresh } = scheduler(true);
    instance.schedule(Date.now() + 10_000);
    instance.schedule(Date.now() + 100_000);
    expect(vi.getTimerCount()).toBe(1);
    vi.advanceTimersByTime(10_000);
    expect(refresh).not.toHaveBeenCalled();
  });

  it("retry() waits the given delay, and with null only for the tab to become visible", () => {
    const { instance, visibility, refresh } = scheduler(true);
    instance.retry(Date.now() + 600_000, 5_000);
    vi.advanceTimersByTime(4_999);
    expect(refresh).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(refresh).toHaveBeenCalledTimes(1);
    instance.retry(Date.now() + 600_000, null);
    expect(vi.getTimerCount()).toBe(0);
    visibility.set(false);
    visibility.set(true);
    expect(refresh).toHaveBeenCalledTimes(2);
  });
});
