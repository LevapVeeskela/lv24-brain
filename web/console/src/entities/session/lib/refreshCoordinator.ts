import { NetworkError } from "@/shared/api";

/** Web Locks name: one refresh at a time per browser profile. */
export const REFRESH_LOCK = "lv24-brain-console:refresh";
/** BroadcastChannel name for session news between tabs. */
export const SESSION_CHANNEL = "lv24-brain-console:session";
/** Longest random wait before a cookie call when the browser has no Web Locks. */
export const FALLBACK_BACKOFF_MS = 400;

/** What tabs tell each other. Never a token: only the kind and the time. */
export interface SessionBroadcast {
  type: "refreshed" | "signed-out" | "signed-in";
  at: number;
}

const BROADCAST_TYPES: ReadonlySet<string> = new Set(["refreshed", "signed-out", "signed-in"]);

/** Validates a message from another tab at the boundary. */
export function isSessionBroadcast(value: unknown): value is SessionBroadcast {
  if (typeof value !== "object" || value === null) return false;
  const { type, at } = value as Record<string, unknown>;
  return typeof type === "string" && BROADCAST_TYPES.has(type) && typeof at === "number" && Number.isFinite(at);
}

/** The part of `navigator.locks` used here; `signal` gives up waiting for the lock. */
export interface LockManagerLike {
  request<T>(name: string, options: { signal: AbortSignal }, callback: () => Promise<T>): Promise<T>;
}

/**
 * Waiting for the lock took too long: another tab (or a stuck one) holds it.
 * Shown like a network error: the session could not be checked, try again.
 */
export class LockTimeoutError extends NetworkError {
  constructor() {
    super("another tab holds the session lock");
    this.name = "LockTimeoutError";
  }
}

/** The part of `BroadcastChannel` used here. */
export interface ChannelLike {
  postMessage(message: unknown): void;
  addEventListener(type: "message", listener: (event: { data: unknown }) => void): void;
  removeEventListener(type: "message", listener: (event: { data: unknown }) => void): void;
  close(): void;
}

export interface CoordinatorDeps<Outcome> {
  /** `navigator.locks`, or `null` when the browser has none (the fallback). */
  locks: LockManagerLike | null;
  /** The session channel, or `null` when the browser has no BroadcastChannel. */
  channel: ChannelLike | null;
  /** The refresh call itself. */
  refresh: () => Promise<Outcome>;
  /** Whether an outcome is a renewal worth announcing as `refreshed`. */
  renewed: (outcome: Outcome) => boolean;
  now: () => number;
  random: () => number;
  sleep: (ms: number) => Promise<void>;
  /** A fresh signal that ends the wait for the lock (the session layer: 15 s). */
  lockWait: () => AbortSignal;
}

/**
 * Serialises the calls that use or replace the refresh cookie. The server
 * revokes the whole session on a second use of a rotated cookie, so two
 * tabs (or two parallel retries in one tab) must never refresh at once:
 *
 * - in a tab, one refresh is in flight at a time and every caller shares it,
 *   and every cookie call (refresh, sign-in, sign-out) waits for the one
 *   before it on an in-tab queue;
 * - across tabs, each cookie call runs inside the Web Lock `REFRESH_LOCK`;
 * - a tab that waited while another refreshed still refreshes: tokens are
 *   per tab, and the shared cookie jar already holds the rotated cookie, so
 *   this is no replay;
 * - without Web Locks: the in-tab queue plus a short random wait, which
 *   narrows but cannot close the window between tabs.
 *
 * A cookie call must end (the session layer gives each a timeout), and the
 * wait for the lock is bounded too (`lockWait`): a tab whose lock is held
 * by a stuck tab gives up with LockTimeoutError instead of hanging.
 */
export class RefreshCoordinator<Outcome> {
  #inFlight: Promise<Outcome> | null = null;
  #queue: Promise<unknown> = Promise.resolve();
  #listeners = new Set<(message: SessionBroadcast) => void>();
  #onMessage = (event: { data: unknown }): void => {
    if (!isSessionBroadcast(event.data)) return;
    for (const listener of this.#listeners) listener(event.data);
  };
  #deps: CoordinatorDeps<Outcome>;

  constructor(deps: CoordinatorDeps<Outcome>) {
    this.#deps = deps;
    deps.channel?.addEventListener("message", this.#onMessage);
  }

  /** One refresh for every caller in this tab; serialised with the other cookie calls and tabs. */
  refresh(): Promise<Outcome> {
    if (!this.#inFlight) {
      this.#inFlight = this.exclusive(() => this.#refreshOnce()).finally(() => {
        this.#inFlight = null;
      });
    }
    return this.#inFlight;
  }

  /** Runs `task` after this tab's earlier cookie calls and while no other tab runs one. */
  exclusive<T>(task: () => Promise<T>): Promise<T> {
    const run = this.#queue.then(() => this.#acrossTabs(task));
    this.#queue = run.catch(() => undefined);
    return run;
  }

  announce(type: SessionBroadcast["type"]): void {
    this.#deps.channel?.postMessage({ type, at: this.#deps.now() } satisfies SessionBroadcast);
  }

  /** Messages from other tabs; returns the unsubscribe. */
  subscribe(listener: (message: SessionBroadcast) => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  close(): void {
    this.#deps.channel?.removeEventListener("message", this.#onMessage);
    this.#deps.channel?.close();
    this.#listeners.clear();
  }

  #acrossTabs<T>(task: () => Promise<T>): Promise<T> {
    const { locks } = this.#deps;
    if (locks) {
      const signal = this.#deps.lockWait();
      let started = false;
      const run = () => {
        started = true;
        return task();
      };
      return locks.request(REFRESH_LOCK, { signal }, run).catch((failure: unknown) => {
        // Aborted while waiting: the lock was never ours. A failure of the task itself passes through.
        if (!started && signal.aborted) throw new LockTimeoutError();
        throw failure;
      });
    }
    return this.#deps.sleep(Math.floor(this.#deps.random() * FALLBACK_BACKOFF_MS)).then(task);
  }

  async #refreshOnce(): Promise<Outcome> {
    const outcome = await this.#deps.refresh();
    if (this.#deps.renewed(outcome)) this.announce("refreshed");
    return outcome;
  }
}
