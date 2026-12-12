import type { ChannelLike, LockManagerLike } from "../lib/refreshCoordinator";
import { SESSION_CHANNEL } from "../lib/refreshCoordinator";
import type { VisibilityLike } from "../lib/refreshScheduler";
import type { ApiSessionDeps } from "./ApiSessionGateway";

function browserLocks(): LockManagerLike | null {
  const locks = typeof navigator !== "undefined" ? navigator.locks : undefined;
  if (!locks || typeof locks.request !== "function") return null;
  return {
    request: <T>(name: string, options: { signal: AbortSignal }, callback: () => Promise<T>) =>
      locks.request(name, { signal: options.signal }, () => callback()) as Promise<T>,
  };
}

function browserChannel(): ChannelLike | null {
  return typeof BroadcastChannel === "function" ? new BroadcastChannel(SESSION_CHANNEL) : null;
}

const documentVisibility: VisibilityLike = {
  visible: () => typeof document === "undefined" || document.visibilityState !== "hidden",
  subscribe: (callback) => {
    if (typeof document === "undefined") return () => undefined;
    document.addEventListener("visibilitychange", callback);
    return () => document.removeEventListener("visibilitychange", callback);
  },
};

/** The real browser: Web Locks, BroadcastChannel, window timers and page visibility. */
export function browserSessionDeps(): ApiSessionDeps {
  return {
    locks: browserLocks(),
    channel: browserChannel(),
    timers: {
      setTimeout: (callback, ms) => globalThis.setTimeout(callback, ms),
      clearTimeout: (handle) => globalThis.clearTimeout(handle as ReturnType<typeof setTimeout>),
    },
    visibility: documentVisibility,
    now: () => Date.now(),
    random: () => Math.random(),
    sleep: (ms) => new Promise((resolve) => globalThis.setTimeout(resolve, ms)),
    deadline: (ms) => AbortSignal.timeout(ms),
  };
}
