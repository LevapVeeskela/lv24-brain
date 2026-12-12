import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, NetworkError } from "@/shared/api";
import { SessionStore } from "../model/SessionStore";
import {
  ALICE, ALICE_PASSWORD, FakeAuthServer, fakeChannelHub, fakeLocks, fakeVisibility, manualTimers, tabDeps,
} from "../testing";
import { ApiSessionGateway, localExpiry } from "./ApiSessionGateway";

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

describe("ApiSessionGateway.current (bootstrap)", () => {
  it("is null without a cookie: 401 invalid_refresh is no session, not an error", async () => {
    const server = new FakeAuthServer();
    await expect(tab(server, solo()).current()).resolves.toBeNull();
    expect(server.calls).toEqual(["POST /v1/auth/refresh"]);
  });

  it("refreshes through the cookie, then asks who am I", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const principal = await tab(server, solo()).current();
    expect(principal).toEqual({ ...ALICE, capabilities: ["records.read_shared", "users.manage", "settings.manage", "admins.manage"] });
    expect(server.calls).toEqual(["POST /v1/auth/refresh", "GET /v1/auth/me"]);
    expect(server.seenConsoleHeader["/v1/auth/refresh"]).toBe("1");
  });

  it("sends an empty JSON object, so a cookie-less refresh is 401 and not 400", async () => {
    const server = new FakeAuthServer();
    await tab(server, solo()).current();
    expect(server.audit).toEqual([]);
  });

  it("rejects with console_check_failed (cookie untouched)", async () => {
    const server = new FakeAuthServer({ consoleCheckFails: true });
    server.seedSession();
    const before = server.jar;
    const error = await tab(server, solo()).current().catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(ApiError);
    expect((error as ApiError).code).toBe("console_check_failed");
    expect(server.jar).toBe(before);
  });

  it("rejects with a server error and with a network error", async () => {
    const failing = tab(new FakeAuthServer(), solo(), { fetch: () => Promise.resolve(new Response("{}", { status: 503 })) });
    await expect(failing.current()).rejects.toMatchObject({ status: 503 });
    const offline = tab(new FakeAuthServer(), solo(), { fetch: () => Promise.reject(new TypeError("offline")) });
    await expect(offline.current()).rejects.toBeInstanceOf(NetworkError);
  });

  it("treats an invalid /me answer as an error, never as a member", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const fetch = async (request: Request) => (new URL(request.url).pathname === "/v1/auth/me"
      ? new Response(JSON.stringify({ user: { login: "alice", role: "owner" }, capabilities: [] }), { status: 200 })
      : server.fetch(request));
    await expect(tab(server, solo(), { fetch }).current()).rejects.toMatchObject({ name: "InvalidPrincipalError" });
  });
});

describe("ApiSessionGateway.signIn", () => {
  it("signs in with client=web and the console header; the refresh token never reaches the page", async () => {
    const server = new FakeAuthServer();
    const gateway = tab(server, solo());
    const principal = await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    expect(principal.login).toBe("alice");
    expect(server.seenConsoleHeader["/v1/auth/login"]).toBe("1");
    expect(server.jar).toMatch(/^rt-/);
    expect(JSON.stringify(gateway)).not.toMatch(/rt-|at-/);
  });

  it.each([
    [{}, "wrong", 401, "invalid_credentials"],
    [{ rateLimitSeconds: 42 }, ALICE_PASSWORD, 429, "rate_limited"],
    [{ consoleCheckFails: true }, ALICE_PASSWORD, 403, "console_check_failed"],
  ] as const)("maps %o to %i %s, with no password in the error", async (options, password, status, code) => {
    const error = await tab(new FakeAuthServer(options), solo()).signIn({ login: "alice", password })
      .catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status, code });
    if (status === 429) expect((error as ApiError).retryAfterSeconds).toBe(42);
    expect(JSON.stringify(error) + String(error)).not.toContain(password === ALICE_PASSWORD ? "correct" : "wrong\"");
  });

  it("maps a 400 invalid_argument", async () => {
    const fetch = () => Promise.resolve(new Response(JSON.stringify({ error: { code: "invalid_argument", message: "login: is required" } }), { status: 400 }));
    await expect(tab(new FakeAuthServer(), solo(), { fetch }).signIn({ login: "x", password: "y" }))
      .rejects.toMatchObject({ status: 400, code: "invalid_argument" });
  });

  it("announces signed-in to the other tabs", async () => {
    const hub = fakeChannelHub();
    const server = new FakeAuthServer();
    await tab(server, { locks: fakeLocks(), channel: hub.channel() }).signIn({ login: "alice", password: ALICE_PASSWORD });
    expect(hub.sent).toContainEqual({ type: "signed-in", at: expect.any(Number) });
    expect(JSON.stringify(hub.sent)).not.toMatch(/at-\d|rt-\d/);
  });
});

describe("ApiSessionGateway.signOut", () => {
  it("ends bearer and cookie session and tells the other tabs", async () => {
    const hub = fakeChannelHub();
    const server = new FakeAuthServer();
    const gateway = tab(server, { locks: fakeLocks(), channel: hub.channel() });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    await gateway.signOut();
    expect(server.jar).toBeNull();
    expect(server.seenConsoleHeader["/v1/auth/logout"]).toBe("1");
    expect(hub.sent.at(-1)).toEqual({ type: "signed-out", at: expect.any(Number) });
    await expect(gateway.current()).resolves.toBeNull();
  });

  it("falls back to the cookie when the bearer is no longer accepted", async () => {
    const server = new FakeAuthServer();
    const gateway = tab(server, solo());
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    server.expireTokens();
    await gateway.signOut();
    expect(server.jar).toBeNull();
    expect(server.calls.filter((call) => call === "POST /v1/auth/logout")).toHaveLength(2);
  });

  it("clears local state even when the server call fails, then rejects", async () => {
    const server = new FakeAuthServer();
    let offline = false;
    const fetch = (request: Request) => (offline ? Promise.reject(new TypeError("offline")) : server.fetch(request));
    const gateway = tab(server, solo(), { fetch });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    offline = true;
    await expect(gateway.signOut()).rejects.toBeInstanceOf(NetworkError);
    offline = false;
    // The token is gone: an API call goes out without a bearer, and nothing renews it.
    const { response } = await gateway.client.GET("/v1/machines");
    expect(response.status).toBe(401);
    expect(server.seenAuthorization.at(-1)).toBeNull();
    expect(server.calls.at(-1)).toBe("GET /v1/machines");
  });
});

describe("ApiSessionGateway.methods", () => {
  it("passes OIDC through only with a display name and an in-app start path", async () => {
    const oidc = { displayName: "Example SSO", loginPath: "/v1/auth/oidc/login" };
    await expect(tab(new FakeAuthServer({ oidc }), solo()).methods()).resolves.toEqual({ password: true, oidc });
    const hostile = { displayName: "Evil", loginPath: "https://evil.example.test/login" };
    await expect(tab(new FakeAuthServer({ oidc: hostile }), solo()).methods()).resolves.toEqual({ password: true });
  });

  it("falls back to the password form when the server cannot answer", async () => {
    const gateway = tab(new FakeAuthServer(), solo(), { fetch: () => Promise.reject(new TypeError("offline")) });
    await expect(gateway.methods()).resolves.toEqual({ password: true });
  });
});

describe("two tabs of one browser", () => {
  it("never refresh concurrently: no refresh_reused, neither is signed out", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    const first = tab(server, { locks, channel: hub.channel() });
    const second = tab(server, { locks, channel: hub.channel() });
    server.holdRefresh = true;
    const both = Promise.all([first.current(), second.current()]);
    await new Promise((resolve) => setTimeout(resolve, 0));
    // Both tabs want to refresh; only one request is at the server, the other waits for the lock.
    expect(server.heldCount()).toBe(1);
    expect(locks.held()).toBe(true);
    server.release();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(server.heldCount()).toBe(1);
    server.release();
    const [one, two] = await both;
    expect(one?.login).toBe("alice");
    expect(two?.login).toBe("alice");
    expect(server.maxConcurrentRefresh).toBe(1);
    expect(server.audit).toEqual([]);
  });

  it("without Web Locks still serialise refreshes inside one tab", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const gateway = tab(server, { locks: null, channel: null });
    await gateway.current();
    server.expireTokens();
    await Promise.all([gateway.client.GET("/v1/machines"), gateway.client.GET("/v1/users"), gateway.client.GET("/v1/tokens")]);
    expect(server.calls.filter((call) => call === "POST /v1/auth/refresh")).toHaveLength(2);
    expect(server.audit).toEqual([]);
  });

  it("a strict server catches two tabs that refresh at once without coordination (the hazard)", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const unlocked = { locks: null, channel: null };
    const [first, second] = [tab(server, unlocked), tab(server, unlocked)];
    const results = await Promise.all([first.current(), second.current()]);
    expect(results.filter((principal) => principal === null)).toHaveLength(1);
    expect(server.audit).toEqual(["refresh_reused"]);
  });

  it("sign-out in one tab ends the session in the other", async () => {
    const server = new FakeAuthServer();
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    const first = tab(server, { locks, channel: hub.channel() });
    const second = tab(server, { locks, channel: hub.channel() });
    await first.signIn({ login: "alice", password: ALICE_PASSWORD });
    const store = new SessionStore(second);
    await store.bootstrap();
    expect(store.status).toBe("authenticated");
    await first.signOut();
    expect(store.status).toBe("anonymous");
    expect(store.notice).toEqual({ kind: "elsewhere" });
    expect(store.keepReturnTo).toBe(false);
  });

  it("a tab on the sign-in page bootstraps when another tab signs in", async () => {
    const server = new FakeAuthServer();
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    const first = tab(server, { locks, channel: hub.channel() });
    const store = new SessionStore(tab(server, { locks, channel: hub.channel() }));
    await store.bootstrap();
    expect(store.status).toBe("anonymous");
    await first.signIn({ login: "alice", password: ALICE_PASSWORD });
    await vi.waitFor(() => expect(store.status).toBe("authenticated"));
    expect(server.audit).toEqual([]);
  });

  it("without the broadcast, a tab on the sign-in page stays there (it learns on its next action)", async () => {
    const server = new FakeAuthServer();
    const locks = fakeLocks();
    const first = tab(server, { locks, channel: null });
    const store = new SessionStore(tab(server, { locks, channel: null }));
    await store.bootstrap();
    await first.signIn({ login: "alice", password: ALICE_PASSWORD });
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(store.status).toBe("anonymous");
  });
});

describe("proactive refresh", () => {
  it("is scheduled before expiry, runs when the tab is visible, and reschedules", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const gateway = tab(server, solo(), { timers });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    expect(timers.pending()).toHaveLength(1);
    expect(timers.pending()[0]).toBeLessThan(9_000);
    timers.fire();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(server.calls.filter((call) => call === "POST /v1/auth/refresh")).toHaveLength(1);
    expect(timers.pending()).toHaveLength(1);
  });

  it("waits while hidden and refreshes first on becoming visible", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const visibility = fakeVisibility(true);
    const gateway = tab(server, solo(), { timers, visibility });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    visibility.set(false);
    timers.fire();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(server.calls).not.toContain("POST /v1/auth/refresh");
    visibility.set(true);
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(server.calls.filter((call) => call === "POST /v1/auth/refresh")).toHaveLength(1);
  });

  it("ends the session when the cookie is refused", async () => {
    const server = new FakeAuthServer({ ttlMs: 10_000 });
    const timers = manualTimers();
    const store = new SessionStore(tab(server, solo(), { timers }));
    await store.signIn({ login: "alice", password: ALICE_PASSWORD });
    server.jar = null;
    timers.fire();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(store.status).toBe("anonymous");
    expect(store.notice).toEqual({ kind: "expired" });
    expect(store.keepReturnTo).toBe(true);
    expect(timers.pending()).toEqual([]);
  });

  it("stops on sign-out: no timer is left", async () => {
    const server = new FakeAuthServer();
    const timers = manualTimers();
    const gateway = tab(server, solo(), { timers });
    await gateway.signIn({ login: "alice", password: ALICE_PASSWORD });
    await gateway.signOut();
    expect(timers.pending()).toEqual([]);
  });
});

describe("localExpiry", () => {
  const now = Date.parse("2026-12-12T10:00:00Z");
  it("measures the lifetime against the server's Date header, not the local clock", () => {
    const skewedNow = now + 3_600_000;
    expect(localExpiry("2026-12-12T10:15:00Z", new Date(now).toUTCString(), skewedNow)).toBe(skewedNow + 15 * 60_000 - 1_000);
  });
  it("uses the local clock without a Date header and refuses a non-time", () => {
    expect(localExpiry("2026-12-12T10:15:00Z", null, now)).toBe(now + 15 * 60_000);
    expect(localExpiry("soon", null, now)).toBeNull();
    expect(localExpiry(undefined, null, now)).toBeNull();
  });
});
