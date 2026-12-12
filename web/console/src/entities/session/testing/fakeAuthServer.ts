import type { ChannelLike, LockManagerLike } from "../lib/refreshCoordinator";
import type { TimerLike, VisibilityLike } from "../lib/refreshScheduler";
import type { ApiSessionDeps } from "../api/ApiSessionGateway";

/**
 * Test-only: an in-memory stand-in for the server's cookie sign-in, strict
 * like the real one: a rotated refresh cookie used twice revokes the family
 * and is recorded as `refresh_reused`. One instance is one browser profile:
 * every "tab" shares its cookie jar.
 */

export const BASE = "http://console.example.test";
export const ALICE = { id: "u-alice", login: "alice", displayName: "Alice", role: "superadmin" } as const;
export const ALICE_PASSWORD = "correct horse";
export const BOB = { id: "u-bob", login: "bob", displayName: "Bob", role: "member" } as const;
export const BOB_PASSWORD = "battery staple";

interface FakeUser {
  id: string;
  login: string;
  displayName: string;
  role: string;
  capabilities: string[];
  password: string;
}

export interface FakeServerOptions {
  /** Answer the console header check with 403 (BRAIN_PUBLIC_URL mismatch). */
  consoleCheckFails?: boolean;
  /** Seconds of a 429 on login. */
  rateLimitSeconds?: number;
  /** Access token lifetime. */
  ttlMs?: number;
  oidc?: { displayName: string; loginPath: string };
  /** The fixed "server clock" (Date header). */
  now?: () => number;
}

function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(body === undefined ? null : JSON.stringify(body), {
    status, headers: { "Content-Type": "application/json", ...headers },
  });
}

const envelope = (code: string, message = code) => ({ error: { code, message } });

export class FakeAuthServer {
  /** The browser profile's cookie jar (HttpOnly: tabs never read it). */
  jar: string | null = null;
  readonly audit: string[] = [];
  readonly calls: string[] = [];
  /** Requests waiting here until `release()`; lets a test overlap two refreshes. */
  holdRefresh = false;
  #held: (() => void)[] = [];
  #counter = 0;
  #used = new Set<string>();
  #live = new Map<string, string>(); // refresh cookie -> family
  #revoked = new Set<string>();
  #tokens = new Set<string>();
  #inFlightRefresh = 0;
  maxConcurrentRefresh = 0;
  readonly seenAuthorization: (string | null)[] = [];
  readonly seenConsoleHeader: Record<string, string | null> = {};
  /** The accounts, by login; tests change a role in place. */
  readonly users = new Map<string, FakeUser>([
    [ALICE.login, { ...ALICE, capabilities: ["records.read_shared", "users.manage", "settings.manage", "admins.manage"], password: ALICE_PASSWORD }],
    [BOB.login, { ...BOB, capabilities: [], password: BOB_PASSWORD }],
  ]);
  #familyUser = new Map<string, string>(); // family -> login
  #tokenUser = new Map<string, string>(); // access token -> login

  constructor(private readonly options: FakeServerOptions = {}) {}

  /** Signs a session in directly (as if a previous page load did). */
  seedSession(login: string = ALICE.login): void {
    const family = `f${++this.#counter}`;
    this.#familyUser.set(family, login);
    this.jar = this.#newCookie(family);
  }

  /** Changes an account's role and capabilities (an admin did it). */
  setRole(login: string, role: string, capabilities: string[]): void {
    const user = this.users.get(login);
    if (user) Object.assign(user, { role, capabilities });
  }

  /** Expires every access token (the next API call answers 401). */
  expireTokens(): void {
    this.#tokens.clear();
    this.#tokenUser.clear();
  }

  release(): void {
    const held = this.#held.splice(0);
    for (const resume of held) resume();
  }

  heldCount(): number {
    return this.#held.length;
  }

  fetch = async (request: Request): Promise<Response> => {
    const url = new URL(request.url);
    const key = `${request.method} ${url.pathname}`;
    this.calls.push(key);
    this.seenAuthorization.push(request.headers.get("Authorization"));
    if (url.pathname.startsWith("/v1/auth/") && request.method === "POST") {
      this.seenConsoleHeader[url.pathname] = request.headers.get("X-Brain-Console");
    }
    // The cookie the browser attaches at send time.
    const cookie = this.jar;
    switch (key) {
      case "POST /v1/auth/login": return this.#login(request);
      case "POST /v1/auth/refresh": return this.#refresh(request, cookie);
      case "POST /v1/auth/logout": return this.#logout(request, cookie);
      case "GET /v1/auth/methods": return json(200, { password: true, ...(this.options.oidc ? { oidc: this.options.oidc } : {}) });
      case "GET /v1/auth/me": return this.#authed(request, (user) => json(200, {
        user: this.#public(user), authSource: "jwt", capabilities: user.capabilities, expiresAt: new Date(this.#now() + this.#ttl()).toISOString(),
      }));
      default: return this.#authed(request, () => json(200, { items: [] }));
    }
  };

  #now(): number {
    return this.options.now?.() ?? Date.parse("2026-12-12T10:00:00Z");
  }

  #ttl(): number {
    return this.options.ttlMs ?? 15 * 60_000;
  }

  #consoleOk(request: Request): boolean {
    return !this.options.consoleCheckFails && request.headers.get("X-Brain-Console") === "1";
  }

  #newCookie(family: string): string {
    const cookie = `rt-${++this.#counter}`;
    this.#live.set(cookie, family);
    return cookie;
  }

  #public(user: FakeUser) {
    return { id: user.id, login: user.login, displayName: user.displayName, role: user.role };
  }

  #session(family: string): Response {
    const login = this.#familyUser.get(family) ?? ALICE.login;
    const user = this.users.get(login);
    const token = `at-${++this.#counter}`;
    this.#tokens.add(token);
    this.#tokenUser.set(token, login);
    return json(200, { accessToken: token, expiresAt: new Date(this.#now() + this.#ttl()).toISOString(), user: user && this.#public(user) },
      { Date: new Date(this.#now()).toUTCString() });
  }

  async #login(request: Request): Promise<Response> {
    const body = (await request.json()) as { login?: string; password?: string; client?: string };
    if (body.client === "web" && !this.#consoleOk(request)) return json(403, envelope("console_check_failed"));
    if (this.options.rateLimitSeconds) {
      return json(429, envelope("rate_limited"), { "Retry-After": String(this.options.rateLimitSeconds) });
    }
    const user = body.login ? this.users.get(body.login) : undefined;
    if (!user || body.password !== user.password) return json(401, envelope("invalid_credentials"));
    const family = `f${++this.#counter}`;
    this.#familyUser.set(family, user.login);
    this.jar = this.#newCookie(family);
    return this.#session(family);
  }

  async #refresh(request: Request, cookie: string | null): Promise<Response> {
    this.#inFlightRefresh += 1;
    this.maxConcurrentRefresh = Math.max(this.maxConcurrentRefresh, this.#inFlightRefresh);
    try {
      if (this.holdRefresh) await new Promise<void>((resume) => this.#held.push(resume));
      else await Promise.resolve();
      const text = await request.text();
      if (!text) return json(400, envelope("invalid_argument", "body is required"));
      if (!cookie) return json(401, envelope("invalid_refresh"));
      if (!this.#consoleOk(request)) return json(403, envelope("console_check_failed"));
      const family = this.#live.get(cookie);
      if (!family || this.#revoked.has(family)) {
        this.jar = null;
        return json(401, envelope("invalid_refresh"));
      }
      if (this.#used.has(cookie)) {
        this.audit.push("refresh_reused");
        this.#revoked.add(family);
        this.jar = null;
        return json(401, envelope("invalid_refresh"));
      }
      this.#used.add(cookie);
      this.jar = this.#newCookie(family);
      return this.#session(family);
    } finally {
      this.#inFlightRefresh -= 1;
    }
  }

  #logout(request: Request, cookie: string | null): Response {
    const bearer = request.headers.get("Authorization");
    if (bearer && !this.#tokens.has(bearer.replace(/^Bearer /, ""))) return json(401, envelope("unauthenticated"));
    if (!bearer && !cookie) return json(401, envelope("unauthenticated"));
    if (!this.#consoleOk(request)) return json(403, envelope("console_check_failed"));
    if (cookie) this.#revoked.add(this.#live.get(cookie) ?? "");
    this.jar = null;
    if (bearer) this.#tokens.delete(bearer.replace(/^Bearer /, ""));
    return new Response(null, { status: 204 });
  }

  /** The login an access token was issued to (a test checks who a call ran as). */
  userOf(authorization: string | null): string | null {
    return this.#tokenUser.get(authorization?.replace(/^Bearer /, "") ?? "") ?? null;
  }

  #authed(request: Request, ok: (user: FakeUser) => Response): Response {
    const token = request.headers.get("Authorization")?.replace(/^Bearer /, "") ?? "";
    const user = this.#tokens.has(token) ? this.users.get(this.#tokenUser.get(token) ?? "") : undefined;
    return user ? ok(user) : json(401, envelope("unauthenticated"));
  }
}

/**
 * A Web Locks double shared by the tabs of one browser: exclusive, FIFO; a
 * request whose signal aborts while it waits rejects with the signal's
 * reason and never runs, like the real one.
 */
export function fakeLocks(): LockManagerLike & { held: () => boolean } {
  let tail: Promise<unknown> = Promise.resolve();
  let holding = false;
  return {
    held: () => holding,
    request<T>(_name: string, options: { signal: AbortSignal }, callback: () => Promise<T>): Promise<T> {
      let abandoned = false;
      let started = false;
      const turn = tail.then(async () => {
        if (abandoned) throw options.signal.reason;
        started = true;
        holding = true;
        try {
          return await callback();
        } finally {
          holding = false;
        }
      });
      tail = turn.catch(() => undefined);
      if (options.signal.aborted) {
        abandoned = true;
        return Promise.reject(options.signal.reason as Error);
      }
      const gaveUp = new Promise<never>((_resolve, reject) => {
        options.signal.addEventListener("abort", () => {
          if (started) return;
          abandoned = true;
          reject(options.signal.reason as Error);
        }, { once: true });
      });
      return Promise.race([turn, gaveUp]);
    },
  };
}

/** A BroadcastChannel hub: a message reaches every other channel of the hub, never the sender. */
export function fakeChannelHub(): { channel: () => ChannelLike; sent: unknown[] } {
  const members = new Set<{ listeners: Set<(event: { data: unknown }) => void> }>();
  const sent: unknown[] = [];
  return {
    sent,
    channel: () => {
      const self = { listeners: new Set<(event: { data: unknown }) => void>() };
      members.add(self);
      return {
        postMessage(message) {
          sent.push(message);
          // Structured clone, like the real channel: the receiver never shares the sender's object.
          const data: unknown = JSON.parse(JSON.stringify(message));
          for (const member of members) if (member !== self) for (const listener of member.listeners) listener({ data });
        },
        addEventListener: (_type, listener) => void self.listeners.add(listener),
        removeEventListener: (_type, listener) => void self.listeners.delete(listener),
        close: () => void members.delete(self),
      };
    },
  };
}

/** Timers that never fire on their own (no real time in tests); `fire()` runs the pending ones. */
export function manualTimers(): TimerLike & { pending: () => number[]; fire: () => void } {
  const timers = new Map<number, { callback: () => void; ms: number }>();
  let next = 1;
  return {
    setTimeout: (callback, ms) => {
      const id = next++;
      timers.set(id, { callback, ms });
      return id;
    },
    clearTimeout: (handle) => void timers.delete(handle as number),
    pending: () => [...timers.values()].map((timer) => timer.ms),
    fire: () => {
      const due = [...timers.entries()];
      timers.clear();
      for (const [, timer] of due) timer.callback();
    },
  };
}

export function fakeVisibility(initial = true): VisibilityLike & { set: (visible: boolean) => void } {
  let visible = initial;
  const listeners = new Set<() => void>();
  return {
    visible: () => visible,
    subscribe: (callback) => {
      listeners.add(callback);
      return () => listeners.delete(callback);
    },
    set: (value) => {
      visible = value;
      for (const listener of [...listeners]) listener();
    },
  };
}

/** Deps of one "tab" against the server and the shared browser primitives. */
export function tabDeps(server: FakeAuthServer, shared: { locks: LockManagerLike | null; channel: ChannelLike | null },
  overrides: Partial<ApiSessionDeps> = {}): ApiSessionDeps {
  return {
    baseUrl: BASE,
    fetch: server.fetch,
    locks: shared.locks,
    channel: shared.channel,
    timers: manualTimers(),
    visibility: fakeVisibility(),
    now: () => Date.parse("2026-12-12T10:00:00Z"),
    random: () => 0.5,
    sleep: () => Promise.resolve(),
    deadline: () => new AbortController().signal,
    ...overrides,
  };
}
