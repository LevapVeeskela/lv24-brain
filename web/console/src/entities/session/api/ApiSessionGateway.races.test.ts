import { afterEach, describe, expect, it, vi } from "vitest";
import { NetworkError, SessionChangingError, SessionRetryError, describeError } from "@/shared/api";
import { SessionStore } from "../model/SessionStore";
import {
  ALICE, ALICE_PASSWORD, BOB, BOB_PASSWORD, FakeAuthServer, fakeChannelHub, fakeLocks, fakeVisibility, manualTimers, tabDeps,
} from "../testing";
import { AUTH_TIMEOUT_MS, ApiSessionGateway, LOCK_WAIT_MS, PROACTIVE_RETRY_MS } from "./ApiSessionGateway";

/** Races, users, timeouts: the cases where a token could outlive its session or reach the wrong user. */

const gateways: ApiSessionGateway[] = [];
function tab(server: FakeAuthServer, shared: Parameters<typeof tabDeps>[1], overrides: Parameters<typeof tabDeps>[2] = {}) {
  const gateway = new ApiSessionGateway(tabDeps(server, shared, overrides));
  gateways.push(gateway);
  return gateway;
}
afterEach(() => {
  for (const gateway of gateways.splice(0)) gateway.dispose();
});

const solo = () => ({ locks: fakeLocks(), channel: null });
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
const count = (server: FakeAuthServer, call: string) => server.calls.filter((entry) => entry === call).length;
/**
 * After a signed-in session ended: a page call is refused before it leaves
 * (SessionChangingError), so nothing of the old session, its token included,
 * reaches the server.
 */
async function expectNothingSent(gateway: ApiSessionGateway, server: FakeAuthServer): Promise<void> {
  const before = server.calls.length;
  await expect(gateway.client.GET("/v1/users")).rejects.toBeInstanceOf(SessionChangingError);
  expect(server.calls).toHaveLength(before);
}

/** A deadline the test fires by hand, like AbortSignal.timeout firing after 15 s. */
function manualDeadlines() {
  const controllers: AbortController[] = [];
  return {
    deadline: vi.fn((_ms: number) => {
      const controller = new AbortController();
      controllers.push(controller);
      return controller.signal;
    }),
    expire: () => {
      for (const controller of controllers.splice(0)) controller.abort(new DOMException("timed out", "TimeoutError"));
    },
  };
}

/** A fetch that never answers `path`; it gives up only when the request is aborted. */
function hangOn(server: FakeAuthServer, path: string) {
  let reached = false;
  const fetch = (request: Request) => {
    if (new URL(request.url).pathname !== path) return server.fetch(request);
    reached = true;
    return new Promise<Response>((_resolve, reject) => {
      request.signal.addEventListener("abort", () => reject(request.signal.reason));
    });
  };
  return { fetch, reached: () => reached };
}

describe("a refresh racing sign-out", () => {
  it("a proactive refresh is discarded: no token, no timer, exactly one logout", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const gateway = tab(server, solo(), { timers });
    const store = new SessionStore(gateway);
    await store.signIn({ login: "alice", password: ALICE_PASSWORD });
    server.holdRefresh = true;
    timers.fire();
    await vi.waitFor(() => expect(server.heldCount()).toBe(1));
    const signingOut = store.signOut();
    server.release();
    await signingOut;
    await settle();
    expect(count(server, "POST /v1/auth/logout")).toBe(1);
    expect(timers.pending()).toEqual([]);
    expect(server.jar).toBeNull();
    await expectNothingSent(gateway, server);
    expect(store.status).toBe("anonymous");
    expect(server.audit).toEqual([]);
  });

  it("a refresh after a 401 is discarded: the waiting call is not retried, no token is left", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const gateway = tab(server, solo(), { timers });
    const store = new SessionStore(gateway);
    await store.signIn({ login: "alice", password: ALICE_PASSWORD });
    server.expireTokens();
    server.holdRefresh = true;
    const call = gateway.client.GET("/v1/machines");
    await vi.waitFor(() => expect(server.heldCount()).toBe(1));
    const signingOut = store.signOut();
    server.release();
    await signingOut;
    await expect(call).rejects.toBeInstanceOf(SessionRetryError);
    expect(count(server, "GET /v1/machines")).toBe(1);
    // The bearer had expired at the server: the cookie-only fallback is the second request.
    expect(count(server, "POST /v1/auth/logout")).toBe(2);
    expect(timers.pending()).toEqual([]);
    expect(server.jar).toBeNull();
    // Nothing of the old session is left to send.
    await expectNothingSent(gateway, server);
    expect(store.status).toBe("anonymous");
    expect(server.audit).toEqual([]);
  });

  it("a proactive refresh after sign-out never runs", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const gateway = tab(server, solo(), { timers });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    await gateway.signOut();
    timers.fire();
    await settle();
    expect(count(server, "POST /v1/auth/refresh")).toBe(0);
  });
});

describe("another user signs in in another tab", () => {
  async function twoUsers(broadcast: boolean) {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    const timers = manualTimers();
    const first = tab(server, { locks, channel: broadcast ? hub.channel() : null }, { timers });
    const store = new SessionStore(first);
    await store.signIn({ login: "alice", password: ALICE_PASSWORD });
    const second = tab(server, { locks, channel: broadcast ? hub.channel() : null });
    await second.signIn({ login: "bob", password: BOB_PASSWORD });
    return { server, store, first, timers };
  }

  it.each([true, false])("the tab switches to the new user atomically (broadcast: %s)", async (broadcast) => {
    const { server, store, first, timers } = await twoUsers(broadcast);
    if (!broadcast) {
      expect(store.principal?.id).toBe(ALICE.id);
      timers.fire(); // the next proactive refresh
    }
    await vi.waitFor(() => expect(store.principal?.id).toBe(BOB.id));
    expect(store.principal?.capabilities).toEqual([]);
    expect(store.notice).toEqual({ kind: "switched", name: "Bob" });
    expect(store.switches).toBe(1);
    await first.client.GET("/v1/machines");
    expect(server.userOf(server.seenAuthorization.at(-1) ?? null)).toBe("bob");
    expect(server.audit).toEqual([]);
  });

  it("a call made for the previous user is not retried with the new user's token", async () => {
    const { server, store, first } = await twoUsers(false);
    server.expireTokens();
    // Refused locally, with the "try again" kind; never resent with the new user's token.
    await expect(first.client.GET("/v1/machines")).rejects.toBeInstanceOf(SessionRetryError);
    expect(count(server, "GET /v1/machines")).toBe(1);
    expect(store.principal?.id).toBe(BOB.id);
    expect(store.status).toBe("authenticated");
  });

  it("a role change by an admin reaches the principal at the next refresh", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const store = new SessionStore(tab(server, solo(), { timers }));
    await store.signIn({ login: "bob", password: BOB_PASSWORD });
    server.setRole("bob", "admin", ["users.manage"]);
    timers.fire();
    await vi.waitFor(() => expect(store.principal?.role).toBe("admin"));
    expect(store.principal?.capabilities).toEqual(["users.manage"]);
    expect(store.switches).toBe(0);
    expect(store.notice).toBeNull();
  });
});

describe("timeouts and back-off", () => {
  it("every cookie call and /me carry the 15 s deadline; a lock wait is bounded longer (20 s)", async () => {
    const server = new FakeAuthServer();
    const deadlines = manualDeadlines();
    const gateway = tab(server, solo(), { deadline: deadlines.deadline });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    await gateway.signOut();
    // sign-in: lock wait + login, /me; sign-out: lock wait + logout
    expect(deadlines.deadline).toHaveBeenCalledTimes(5);
    expect(deadlines.deadline.mock.calls.map(([ms]) => ms)).toEqual([LOCK_WAIT_MS, AUTH_TIMEOUT_MS, AUTH_TIMEOUT_MS, LOCK_WAIT_MS, AUTH_TIMEOUT_MS]);
    expect(LOCK_WAIT_MS).toBeGreaterThan(AUTH_TIMEOUT_MS);
  });

  it.each(["/v1/auth/refresh", "/v1/auth/me"])("a hung %s during bootstrap ends as a network error and frees the lock", async (path) => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    const deadlines = manualDeadlines();
    const hung = hangOn(server, path);
    const store = new SessionStore(tab(server, { locks, channel: null }, { fetch: hung.fetch, deadline: deadlines.deadline }));
    const bootstrap = store.bootstrap();
    await vi.waitFor(() => expect(hung.reached()).toBe(true));
    expect(store.status).toBe("unknown");
    deadlines.expire();
    await bootstrap;
    expect(store.status).toBe("error");
    expect(store.error).toBeInstanceOf(NetworkError);
    expect(locks.held()).toBe(false);
  });

  it("a tab whose lock is held by a stuck tab gives up after the deadline instead of loading for ever", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    void locks.request("lv24-brain-console:refresh", { signal: new AbortController().signal }, () => new Promise(() => undefined));
    const deadlines = manualDeadlines();
    const store = new SessionStore(tab(server, { locks, channel: null }, { deadline: deadlines.deadline }));
    const bootstrap = store.bootstrap();
    await settle();
    expect(store.status).toBe("unknown");
    deadlines.expire();
    await bootstrap;
    expect(store.status).toBe("error");
    expect(store.error).toBeInstanceOf(NetworkError);
    expect(count(server, "POST /v1/auth/refresh")).toBe(0);
  });

  it("a hung sign-in releases the lock, so the other tab is not blocked", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    const deadlines = manualDeadlines();
    const gateway = tab(server, { locks, channel: null }, { fetch: hangOn(server, "/v1/auth/login").fetch, deadline: deadlines.deadline });
    const signIn = gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    await settle();
    expect(locks.held()).toBe(true);
    const other = tab(server, { locks, channel: null }).current();
    deadlines.expire();
    await expect(signIn).rejects.toBeInstanceOf(NetworkError);
    await expect(other).resolves.not.toBeNull();
    expect(locks.held()).toBe(false);
  });

  it("a proactive refresh that cannot reach the server retries after 5 s, 15 s, 60 s, then on visibility", async () => {
    const server = new FakeAuthServer({ ttlMs: 10 * 60_000 });
    let down = false;
    const fetch = (request: Request) => (down && new URL(request.url).pathname === "/v1/auth/refresh"
      ? Promise.reject(new TypeError("offline")) : server.fetch(request));
    const timers = manualTimers();
    const visibility = fakeVisibility(true);
    const gateway = tab(server, solo(), { fetch, timers, visibility });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    down = true;
    const waits: number[][] = [];
    for (let attempt = 0; attempt < 4; attempt += 1) {
      timers.fire();
      await settle();
      waits.push(timers.pending());
    }
    expect(waits).toEqual([[PROACTIVE_RETRY_MS[0]], [PROACTIVE_RETRY_MS[1]], [PROACTIVE_RETRY_MS[2]], []]);
    down = false;
    visibility.set(false);
    visibility.set(true);
    // The four failed tries never reached the server; this one does.
    await vi.waitFor(() => expect(count(server, "POST /v1/auth/refresh")).toBe(1));
    await settle();
    // Back to normal: one planned refresh before expiry.
    expect(timers.pending()).toHaveLength(1);
    expect(timers.pending()[0]).toBeGreaterThan(60_000);
  });

  it("a 429 on refresh waits at least Retry-After", async () => {
    const server = new FakeAuthServer({ ttlMs: 10 * 60_000 });
    let limited = false;
    const fetch = (request: Request) => (limited && new URL(request.url).pathname === "/v1/auth/refresh"
      ? Promise.resolve(new Response(JSON.stringify({ error: { code: "rate_limited", message: "slow" } }), { status: 429, headers: { "Retry-After": "30" } }))
      : server.fetch(request));
    const timers = manualTimers();
    const gateway = tab(server, solo(), { fetch, timers });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    limited = true;
    timers.fire();
    await settle();
    expect(timers.pending()).toEqual([30_000]);
  });
});

describe("signIn and /me", () => {
  it("a sign-in whose /me fails drops the token and the timer and reports the error", async () => {
    const server = new FakeAuthServer();
    const timers = manualTimers();
    const fetch = (request: Request) => (new URL(request.url).pathname === "/v1/auth/me"
      ? Promise.resolve(new Response("{}", { status: 503 })) : server.fetch(request));
    const gateway = tab(server, solo(), { fetch, timers });
    await expect(gateway.signIn({ login: "alice", password: ALICE_PASSWORD })).rejects.toMatchObject({ status: 503 });
    expect(timers.pending()).toEqual([]);
    await expectNothingSent(gateway, server);
  });

  it("a 401 from /me never starts a second refresh or a broadcast sign-out", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const fetch = (request: Request) => (new URL(request.url).pathname === "/v1/auth/me"
      ? Promise.resolve(new Response(JSON.stringify({ error: { code: "unauthenticated", message: "no" } }), { status: 401 }))
      : server.fetch(request));
    const hub = fakeChannelHub();
    await expect(tab(server, { locks: fakeLocks(), channel: hub.channel() }, { fetch }).current()).rejects.toMatchObject({ status: 401 });
    expect(count(server, "POST /v1/auth/refresh")).toBe(1);
    expect(hub.sent.filter((message) => (message as { type: string }).type === "signed-out")).toEqual([]);
  });
});

/** Holds requests that `match` until `release()`; the rest go straight to the server. */
function gate(server: FakeAuthServer, match: (request: Request) => boolean) {
  const held: (() => void)[] = [];
  let active = true;
  const fetch = async (request: Request) => {
    if (active && match(request)) await new Promise<void>((resume) => held.push(resume));
    return server.fetch(request);
  };
  return {
    fetch,
    reached: () => held.length > 0,
    release: () => {
      active = false;
      for (const resume of held.splice(0)) resume();
    },
  };
}
const pathOf = (request: Request) => new URL(request.url).pathname;

describe("the switch window (another user's cookie, /me not answered yet)", () => {
  it("no request made for the previous user is ever sent with the new user's token", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const locks = fakeLocks();
    let switching = false;
    const meForNext = gate(server, (request) => switching && pathOf(request) === "/v1/auth/me");
    const first = tab(server, { locks, channel: null }, { timers, fetch: meForNext.fetch });
    const store = new SessionStore(first);
    await store.signIn({ login: "alice", password: ALICE_PASSWORD });
    await tab(server, { locks, channel: null }).signIn({ login: "bob", password: BOB_PASSWORD });
    const events: string[] = [];
    let principalAt = -1;
    first.subscribe((event) => {
      events.push(event.type);
      if (event.type === "switching") switching = true;
      if (event.type === "principal") principalAt = server.calls.length;
    });
    timers.fire(); // the planned refresh meets bob's cookie
    await vi.waitFor(() => expect(meForNext.reached()).toBe(true));
    expect(events).toEqual(["switching"]);
    expect(store.switching).toBe(true);
    // A page of alice's (a click, "load more") during the window: refused locally, never sent.
    const sentBefore = server.calls.length;
    const click = first.client.GET("/v1/machines");
    await expect(click).rejects.toBeInstanceOf(SessionChangingError);
    expect(describeError(await click.catch((caught: unknown) => caught))).toMatchObject({ kind: "session_retry", retryable: true });
    expect(server.calls.length).toBe(sentBefore);
    expect(timers.pending()).toEqual([]);
    meForNext.release();
    await vi.waitFor(() => expect(store.principal?.id).toBe(BOB.id));
    expect(events).toEqual(["switching", "principal"]);
    expect(store.switching).toBe(false);
    // Before the principal event, bob's token went out only to name its user.
    const beforeEvent = server.calls.slice(0, principalAt).map((call, index) => ({ call, user: server.userOf(server.seenAuthorization[index] ?? null) }));
    expect(beforeEvent.filter((entry) => entry.user === "bob" && entry.call !== "GET /v1/auth/me")).toEqual([]);
    expect(beforeEvent.some((entry) => entry.call === "GET /v1/machines")).toBe(false);
    await first.client.GET("/v1/machines");
    expect(server.userOf(server.seenAuthorization.at(-1) ?? null)).toBe("bob");
  });

  it("a sign-out during the window ends it: the held token is never published", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const locks = fakeLocks();
    let switching = false;
    const meForNext = gate(server, (request) => switching && pathOf(request) === "/v1/auth/me");
    const first = tab(server, { locks, channel: null }, { timers, fetch: meForNext.fetch });
    const store = new SessionStore(first);
    await store.signIn({ login: "alice", password: ALICE_PASSWORD });
    await tab(server, { locks, channel: null }).signIn({ login: "bob", password: BOB_PASSWORD });
    first.subscribe((event) => {
      if (event.type === "switching") switching = true;
    });
    timers.fire();
    await vi.waitFor(() => expect(meForNext.reached()).toBe(true));
    await store.signOut();
    meForNext.release();
    await settle();
    await settle();
    expect(store.status).toBe("anonymous");
    expect(store.principal).toBeNull();
    expect(timers.pending()).toEqual([]);
    await expectNothingSent(first, server);
  });
});

describe("every await re-checks the session", () => {
  it("sign-out while a planned refresh re-reads /me: never authenticated again, no stale principal", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    let armed = false;
    const me = gate(server, (request) => armed && pathOf(request) === "/v1/auth/me");
    const gateway = tab(server, solo(), { timers, fetch: me.fetch });
    const store = new SessionStore(gateway);
    await store.signIn({ login: "alice", password: ALICE_PASSWORD });
    server.setRole("alice", "admin", []); // the refresh sees a new role and re-reads /me
    armed = true;
    timers.fire();
    await vi.waitFor(() => expect(me.reached()).toBe(true));
    await store.signOut();
    me.release();
    await settle();
    await settle();
    expect(store.status).toBe("anonymous");
    expect(store.principal).toBeNull();
    expect(timers.pending()).toEqual([]);
  });

  it.each(["signOut", "dispose"] as const)("%s during sign-in: no token, no timer, the sign-in rejects", async (end) => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const login = gate(server, (request) => pathOf(request) === "/v1/auth/login");
    const gateway = tab(server, solo(), { timers, fetch: login.fetch });
    const signingIn = gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    await vi.waitFor(() => expect(login.reached()).toBe(true));
    const ending = end === "signOut" ? gateway.signOut() : (gateway.dispose(), Promise.resolve());
    login.release();
    await expect(signingIn).rejects.toBeInstanceOf(SessionChangingError);
    await ending.catch(() => undefined);
    expect(timers.pending()).toEqual([]);
    expect(count(server, "GET /v1/auth/me")).toBe(0);
    if (end === "signOut") {
      await gateway.client.GET("/v1/users");
      expect(server.seenAuthorization.at(-1)).toBeNull();
    }
  });

  it("a bootstrap whose /me fails keeps no token and no timer; the retry bootstraps again", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    server.seedSession();
    const timers = manualTimers();
    let failMe = true;
    const fetch = (request: Request) =>
      failMe && pathOf(request) === "/v1/auth/me" ? Promise.resolve(new Response(null, { status: 503 })) : server.fetch(request);
    const gateway = tab(server, solo(), { timers, fetch });
    const store = new SessionStore(gateway);
    await store.bootstrap();
    expect(store.status).toBe("error");
    expect(timers.pending()).toEqual([]);
    await expectNothingSent(gateway, server);
    failMe = false;
    await store.bootstrap();
    expect(store.status).toBe("authenticated");
    expect(count(server, "POST /v1/auth/refresh")).toBe(2);
  });
});
