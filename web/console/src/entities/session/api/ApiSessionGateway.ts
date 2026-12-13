import {
  ApiError, SessionChangingError, createApiClient, toApiError, type ApiClient, type ClientFetch, type RefreshOutcome,
} from "@/shared/api";
import { isOidcStartPath } from "../lib/oidc";
import { RefreshCoordinator, type ChannelLike, type LockManagerLike, type SessionBroadcast } from "../lib/refreshCoordinator";
import { RefreshScheduler, type TimerLike, type VisibilityLike } from "../lib/refreshScheduler";
import { AccessTokenHolder } from "../model/AccessTokenHolder";
import type { Credentials, Principal, SessionEvent, SessionGateway, SignInMethods } from "../model/types";
import { samePrincipal, toPrincipal } from "./principal";

/** The browser (or test doubles) the gateway runs against. */
export interface ApiSessionDeps {
  baseUrl?: string;
  fetch?: ClientFetch;
  locks: LockManagerLike | null;
  channel: ChannelLike | null;
  timers: TimerLike;
  visibility: VisibilityLike;
  now: () => number;
  random: () => number;
  sleep: (ms: number) => Promise<void>;
  /** A signal that aborts after `ms` (the browser: `AbortSignal.timeout`). */
  deadline: (ms: number) => AbortSignal;
}

/** Every cookie call and `/me` gives up after this long, so no lock is held forever. */
export const AUTH_TIMEOUT_MS = 15_000;
/**
 * How long a tab waits for the lock. Longer than one holder may keep it
 * (only the cookie call runs inside, bounded by AUTH_TIMEOUT_MS), so a
 * waiter gives up only when a holder is stuck, not merely slow.
 */
export const LOCK_WAIT_MS = 20_000;
/**
 * Waits before retrying a failed proactive refresh; after the last one the
 * next try is when the tab becomes visible again or the next call meets a 401.
 */
export const PROACTIVE_RETRY_MS: readonly number[] = [5_000, 15_000, 60_000];
/** The server's Date header has whole seconds; count the token a second shorter. */
const DATE_PRECISION_MS = 1_000;

/**
 * Local expiry of an access token. The lifetime is taken against the
 * server's own Date header, so a skewed browser clock does not make a fresh
 * token look expired (or immortal); without that header, against the local
 * clock. `null` when `expiresAt` is not a time.
 */
export function localExpiry(expiresAt: unknown, serverDate: string | null, now: number): number | null {
  const expiry = typeof expiresAt === "string" ? Date.parse(expiresAt) : Number.NaN;
  if (!Number.isFinite(expiry)) return null;
  const server = serverDate ? Date.parse(serverDate) : Number.NaN;
  const lifetime = Number.isFinite(server) ? expiry - server - DATE_PRECISION_MS : expiry - now;
  return now + Math.max(0, lifetime);
}

function toMethods(data: unknown): SignInMethods {
  if (typeof data !== "object" || data === null) return { password: true };
  const record = data as Record<string, unknown>;
  const methods: SignInMethods = { password: record.password !== false };
  const oidc = record.oidc as Record<string, unknown> | undefined;
  if (typeof oidc === "object" && oidc !== null && typeof oidc.displayName === "string" && oidc.displayName.trim() &&
    typeof oidc.loginPath === "string" && isOidcStartPath(oidc.loginPath)) {
    methods.oidc = { displayName: oidc.displayName.trim(), loginPath: oidc.loginPath };
  }
  return methods;
}

/** The `user` of a session answer, as far as the switch check needs it. */
function sessionUser(data: unknown): { id: unknown; role: unknown } {
  const user = typeof data === "object" && data !== null ? (data as Record<string, unknown>).user : undefined;
  return typeof user === "object" && user !== null ? (user as { id: unknown; role: unknown }) : { id: undefined, role: undefined };
}

/**
 * The session over the API (S5 §4.1). The access token lives in a private
 * AccessTokenHolder inside this object and nowhere else; the refresh token
 * is an HttpOnly cookie the console never sees. Every call that uses or
 * replaces the cookie goes through the RefreshCoordinator and has a timeout.
 *
 * The generation counts sessions: it changes on sign-in, sign-out, a refused
 * refresh and a switch to another user. After every await the gateway checks
 * that the generation is still its own before it stores a token, sets the
 * principal, arms a timer or tells the app; a request is sent and retried
 * only in the generation it was made in. So a token never outlives a
 * sign-out, and no request made for one user carries another user's token.
 */
export class ApiSessionGateway implements SessionGateway {
  /** The typed client every page uses: bearer token, console header, one refresh and retry on 401. */
  readonly client: ApiClient;
  #tokens = new AccessTokenHolder();
  #listeners = new Set<(event: SessionEvent) => void>();
  #coordinator: RefreshCoordinator<RefreshOutcome>;
  #scheduler: RefreshScheduler;
  #deps: ApiSessionDeps;
  #generation = 0;
  /** A session may be renewed: false before bootstrap, after sign-out and after the session ended. */
  #live = false;
  /**
   * Another user's session is being taken over: their token is held back
   * until `/me` names them, and no API request may go out meanwhile.
   */
  #switching = false;
  /** Who `/me` last said is signed in (the switch and role checks compare with it). */
  #principal: Principal | null = null;
  /** Re-read `/me` after the next refresh (planned refreshes, to pick up capability changes). */
  #wantMe = false;
  #failures = 0;
  /** Counts deliberate ends (sign-out, dispose): a sign-in in flight yields to them. */
  #cancels = 0;
  /**
   * A session that had a user, a token or a switch in progress was ended
   * (sign-out here or in another tab, a refused refresh, a failed `/me` or
   * switch), and no new session has started since. Not the same as "not
   * live": a tab that was never signed in is not live but has not ended, so
   * nothing it sends is held back. Set in `#end`, cleared when a new
   * session's token is taken (`#accept`, a completed switch).
   */
  #ended = false;

  constructor(deps: ApiSessionDeps) {
    this.#deps = deps;
    this.client = createApiClient({
      baseUrl: deps.baseUrl,
      fetch: deps.fetch,
      auth: {
        accessToken: () => (this.#switching ? null : this.#tokens.read()),
        generation: () => this.#generation,
        switching: () => this.#switching,
        // Pages still mounted for an ended session send nothing more (the session layer's own calls are not affected).
        ended: () => this.#ended,
        // No session (signed out, never signed in): a 401 is the answer, nothing renews behind the user's back.
        refresh: () => {
          if (!this.#live) return Promise.resolve("ended");
          return this.#switching ? Promise.resolve("abandoned") : this.#coordinator.refresh();
        },
        sessionLost: () => this.#lose("expired"),
      },
    });
    this.#coordinator = new RefreshCoordinator<RefreshOutcome>({
      locks: deps.locks, channel: deps.channel, refresh: () => this.#refreshCall(),
      renewed: (outcome) => outcome === "renewed", now: deps.now, random: deps.random, sleep: deps.sleep,
      lockWait: () => deps.deadline(LOCK_WAIT_MS),
    });
    this.#coordinator.subscribe((message) => this.#onBroadcast(message));
    this.#scheduler = new RefreshScheduler({
      timers: deps.timers, visibility: deps.visibility, now: deps.now, random: deps.random,
      refresh: () => this.#proactive(),
    });
  }

  /**
   * Refresh through the cookie (inside the lock), then "who am I" (outside
   * it); `null` without a session. A failed `/me` drops the session again and
   * rejects: the app shows the error, and its retry starts over.
   */
  async current(): Promise<Principal | null> {
    this.#live = true;
    const outcome = await this.#coordinator.refresh();
    if (outcome === "ended") {
      this.#end();
      return null;
    }
    // Abandoned: signed out or switching meanwhile; the events tell the app.
    if (!this.#live || this.#switching) return null;
    if (this.#principal) return this.#principal;
    const generation = this.#generation;
    const principal = await this.#readMe().catch((failure: unknown) => {
      if (generation === this.#generation) this.#end();
      throw failure;
    });
    if (generation !== this.#generation || !this.#live) return null;
    this.#principal = principal;
    return principal;
  }

  async methods(): Promise<SignInMethods> {
    try {
      const { data, response } = await this.client.GET("/v1/auth/methods", { signal: this.#deadline() });
      return response.ok ? toMethods(data) : { password: true };
    } catch {
      // The form still works; a failed sign-in then shows the real error.
      return { password: true };
    }
  }

  /**
   * The password never leaves this call: not stored, not logged, not in an
   * error. Only the login call runs inside the lock; `/me` follows outside it.
   * A sign-out or dispose meanwhile wins: the result is dropped.
   */
  async signIn(credentials: Credentials): Promise<Principal> {
    const cancels = this.#cancels;
    await this.#coordinator.exclusive(async () => {
      const { data, error, response } = await this.client.POST("/v1/auth/login", {
        body: { login: credentials.login, password: credentials.password, client: "web" },
        signal: this.#deadline(),
      });
      if (!response.ok || !data) throw toApiError(response.status, error, response.headers.get("Retry-After"));
      if (cancels !== this.#cancels) throw new SessionChangingError();
      this.#end();
      this.#live = true;
      this.#accept(data.accessToken, data.expiresAt, response);
    });
    const generation = this.#generation;
    const principal = await this.#readMe().catch((failure: unknown) => {
      if (generation === this.#generation) this.#end();
      throw failure;
    });
    if (generation !== this.#generation || !this.#live) throw new SessionChangingError();
    this.#principal = principal;
    this.#coordinator.announce("signed-in");
    return principal;
  }

  /**
   * Ends the session on the server (bearer and cookie) and in every tab.
   * Local state is cleared first, so it is gone even when the call fails, and
   * a refresh still in flight is discarded. One logout per lock turn: an
   * expired bearer gets a second, cookie-only turn.
   */
  async signOut(): Promise<void> {
    const token = this.#tokens.read();
    const expiresAt = this.#tokens.expiresAt();
    this.#cancels += 1;
    this.#end();
    try {
      const bearer = token && expiresAt !== null && expiresAt > this.#deps.now() ? token : null;
      let answer = await this.#coordinator.exclusive(() => this.#logout(bearer));
      if (answer.response.status === 401 && bearer) answer = await this.#coordinator.exclusive(() => this.#logout(null));
      // 401 without a bearer: there was no session left to end.
      const { response, error } = answer;
      if (!response.ok && response.status !== 401) throw toApiError(response.status, error);
    } finally {
      this.#coordinator.announce("signed-out");
    }
  }

  subscribe(listener: (event: SessionEvent) => void): () => void {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  /** Stops timers and the channel (tests, teardown). */
  dispose(): void {
    this.#cancels += 1;
    this.#end();
    this.#coordinator.close();
    this.#listeners.clear();
  }

  #deadline(): AbortSignal {
    return this.#deps.deadline(AUTH_TIMEOUT_MS);
  }

  async #logout(bearer: string | null): Promise<{ response: Response; error: unknown }> {
    const headers = bearer ? { Authorization: `Bearer ${bearer}` } : undefined;
    const { response, error } = await this.client.POST("/v1/auth/logout", { headers, signal: this.#deadline() });
    return { response, error };
  }

  /**
   * The refresh request itself; only ever called by the coordinator, inside
   * the lock. Follow-up reads of `/me` run after it, outside the lock.
   */
  async #refreshCall(): Promise<RefreshOutcome> {
    const generation = this.#generation;
    // An empty object, not an empty body: without a cookie the server then
    // answers 401 invalid_refresh instead of 400 for a missing body.
    const { data, error, response } = await this.client.POST("/v1/auth/refresh", { body: {}, signal: this.#deadline() });
    // Signed out (or replaced) while the request ran: its result is not ours to use.
    if (generation !== this.#generation || !this.#live || this.#switching) return "abandoned";
    if (response.status === 401) return "ended";
    if (!response.ok || !data) throw toApiError(response.status, error, response.headers.get("Retry-After"));
    const user = sessionUser(data);
    const known = this.#principal;
    if (known && user.id !== known.id) {
      this.#beginSwitch(data.accessToken, data.expiresAt, response);
      return "abandoned";
    }
    this.#accept(data.accessToken, data.expiresAt, response);
    // Bootstrap reads /me itself; afterwards a new role (or a due capability check) re-reads it.
    if (known && (user.role !== known.role || this.#wantMe)) void this.#reread(known, this.#generation);
    return "renewed";
  }

  /**
   * The cookie now belongs to another user (signed in in another tab). A new
   * generation starts at once, so nothing made for the previous user is sent
   * any more; the app is told first (it unmounts the signed-in area), and the
   * new token stays unpublished until `/me` names its user.
   */
  #beginSwitch(accessToken: unknown, expiresAt: unknown, response: Response): void {
    const expiry = localExpiry(expiresAt, response.headers.get("Date"), this.#deps.now());
    if (typeof accessToken !== "string" || accessToken === "" || expiry === null) throw invalidSession();
    this.#generation += 1;
    this.#switching = true;
    this.#principal = null;
    this.#tokens.clear();
    this.#scheduler.cancel();
    this.#emit({ type: "switching" });
    void this.#completeSwitch(accessToken, expiry, this.#generation);
  }

  async #completeSwitch(token: string, expiry: number, generation: number): Promise<void> {
    let principal: Principal;
    try {
      principal = await this.#readMe(token);
    } catch {
      if (generation === this.#generation) this.#lose("expired");
      return;
    }
    if (generation !== this.#generation || !this.#live) return;
    this.#switching = false;
    this.#ended = false;
    this.#principal = principal;
    this.#tokens.set(token, expiry);
    this.#failures = 0;
    this.#scheduler.schedule(expiry);
    // Token and principal are published together, before anything can mount for the new user.
    this.#emit({ type: "principal", principal });
  }

  /** A role or capability change reaches the menu without a reload. A failed read keeps the old principal. */
  async #reread(known: Principal, generation: number): Promise<void> {
    this.#wantMe = false;
    let principal: Principal;
    try {
      principal = await this.#readMe();
    } catch {
      // The next refresh tries again; the server still enforces every call.
      if (generation === this.#generation) this.#wantMe = true;
      return;
    }
    if (generation !== this.#generation || !this.#live || this.#switching) return;
    this.#principal = principal;
    if (!samePrincipal(known, principal)) this.#emit({ type: "principal", principal });
  }

  /** `/v1/auth/me`, with the published token or the one given; changes no state. */
  async #readMe(token?: string): Promise<Principal> {
    const headers = token ? { Authorization: `Bearer ${token}` } : undefined;
    const { data, error, response } = await this.client.GET("/v1/auth/me", { headers, signal: this.#deadline() });
    if (!response.ok) throw toApiError(response.status, error, response.headers.get("Retry-After"));
    return toPrincipal(data);
  }

  #accept(accessToken: unknown, expiresAt: unknown, response: Response): void {
    const expiry = localExpiry(expiresAt, response.headers.get("Date"), this.#deps.now());
    if (typeof accessToken !== "string" || accessToken === "" || expiry === null) throw invalidSession();
    this.#tokens.set(accessToken, expiry);
    this.#ended = false;
    this.#failures = 0;
    this.#scheduler.schedule(expiry);
  }

  #proactive(): void {
    if (!this.#live || this.#switching) return;
    this.#wantMe = true;
    void this.#coordinator.refresh().then(
      (outcome) => {
        if (outcome === "ended") this.#lose("expired");
      },
      (failure: unknown) => this.#retryLater(failure),
    );
  }

  /** A proactive refresh got no usable answer: back off (5 s, 15 s, 60 s, then on visibility), honouring Retry-After. */
  #retryLater(failure: unknown): void {
    const expiresAt = this.#tokens.expiresAt();
    if (!this.#live || this.#switching || expiresAt === null) return;
    const planned = PROACTIVE_RETRY_MS[this.#failures] ?? null;
    this.#failures += 1;
    const retryAfter = failure instanceof ApiError && failure.retryAfterSeconds !== undefined ? failure.retryAfterSeconds * 1000 : 0;
    this.#scheduler.retry(expiresAt, planned === null ? null : Math.max(planned, retryAfter));
  }

  #onBroadcast(message: SessionBroadcast): void {
    if (message.type === "signed-out") {
      if (!this.#live) return;
      this.#end();
      this.#emit({ type: "ended", reason: "elsewhere" });
    } else if (message.type === "signed-in") {
      // Signed in here too: refresh now, which shows whether the cookie is another user's.
      if (this.#live) this.#proactive();
      else this.#emit({ type: "signed-in-elsewhere" });
    }
  }

  /**
   * The session cannot be renewed: drop it and tell the app. Other tabs find
   * out at their own next refresh (the cookie is gone), so they show the
   * expiry notice, not "signed out in another tab".
   */
  #lose(reason: "expired" | "elsewhere"): void {
    if (!this.#live) return;
    this.#end();
    this.#emit({ type: "ended", reason });
  }

  /** No session in this tab any more: a new generation, no token, no timer. */
  #end(): void {
    if (this.#principal !== null || this.#tokens.read() !== null || this.#switching) this.#ended = true;
    this.#live = false;
    this.#switching = false;
    this.#generation += 1;
    this.#principal = null;
    this.#wantMe = false;
    this.#failures = 0;
    this.#tokens.clear();
    this.#scheduler.cancel();
  }

  #emit(event: SessionEvent): void {
    for (const listener of this.#listeners) listener(event);
  }
}

function invalidSession(): ApiError {
  return toApiError(502, { error: { code: "invalid_session", message: "the server sent no usable session" } });
}
