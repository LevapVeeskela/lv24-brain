/** Refresh at most this long before the access token expires. */
export const MAX_LEAD_MS = 60_000;
/** Upper bound of the random spread, so tabs do not refresh in step. */
export const MAX_JITTER_MS = 15_000;
/** Never schedule sooner than this. */
export const MIN_DELAY_MS = 1_000;

/**
 * Milliseconds until the proactive refresh of a token that is valid for
 * `remainingMs`: a lead of a quarter of the lifetime (at most a minute)
 * plus jitter of up to a tenth (at most 15 s), so a 15-minute token is
 * renewed about a minute early and a 10-second one about 3 s early.
 */
export function refreshDelay(remainingMs: number, random: number): number {
  const lead = Math.min(MAX_LEAD_MS, remainingMs * 0.25);
  const jitter = Math.min(MAX_JITTER_MS, remainingMs * 0.1) * Math.min(Math.max(random, 0), 1);
  return Math.max(MIN_DELAY_MS, Math.floor(remainingMs - lead - jitter));
}

export interface TimerLike {
  setTimeout(callback: () => void, ms: number): unknown;
  clearTimeout(handle: unknown): void;
}

export interface VisibilityLike {
  visible(): boolean;
  /** Calls back on every visibility change; returns the unsubscribe. */
  subscribe(callback: () => void): () => void;
}

export interface SchedulerDeps {
  timers: TimerLike;
  visibility: VisibilityLike;
  now: () => number;
  random: () => number;
  /** The proactive refresh; it schedules the next one itself on success. */
  refresh: () => void;
}

/**
 * Renews the access token shortly before it expires, only while the tab is
 * visible. A tab that was hidden when the time came refreshes as soon as it
 * becomes visible again (first, before anything else needs the token).
 */
export class RefreshScheduler {
  #handle: unknown = null;
  #expiresAt: number | null = null;
  #due = false;
  #unsubscribe: (() => void) | null = null;

  constructor(private readonly deps: SchedulerDeps) {}

  /** Plans the refresh of a token that expires at `expiresAt` (local ms). */
  schedule(expiresAt: number): void {
    this.#plan(expiresAt, refreshDelay(expiresAt - this.deps.now(), this.deps.random()));
  }

  /**
   * After a failed refresh: try again in `delayMs`, or with `null` only when
   * the tab next becomes visible (the next user action renews through a 401).
   */
  retry(expiresAt: number, delayMs: number | null): void {
    this.#plan(expiresAt, delayMs);
    if (delayMs === null) this.#due = true;
  }

  #plan(expiresAt: number, delayMs: number | null): void {
    this.cancel();
    this.#expiresAt = expiresAt;
    this.#unsubscribe = this.deps.visibility.subscribe(() => this.#onVisibility());
    if (delayMs !== null) this.#handle = this.deps.timers.setTimeout(() => this.#onTimer(), Math.max(0, delayMs));
  }

  /** Stops every timer and listener (sign-out, session end). */
  cancel(): void {
    if (this.#handle !== null) this.deps.timers.clearTimeout(this.#handle);
    this.#handle = null;
    this.#unsubscribe?.();
    this.#unsubscribe = null;
    this.#expiresAt = null;
    this.#due = false;
  }

  /** Whether a refresh is planned. */
  active(): boolean {
    return this.#expiresAt !== null;
  }

  #onTimer(): void {
    this.#handle = null;
    if (this.deps.visibility.visible()) this.#fire();
    else this.#due = true;
  }

  #onVisibility(): void {
    if (!this.deps.visibility.visible() || this.#expiresAt === null) return;
    if (this.#due || this.#expired()) this.#fire();
  }

  #expired(): boolean {
    return this.#expiresAt !== null && this.deps.now() >= this.#expiresAt;
  }

  #fire(): void {
    this.cancel();
    this.deps.refresh();
  }
}
