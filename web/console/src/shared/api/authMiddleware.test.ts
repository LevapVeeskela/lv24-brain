import { describe, expect, it, vi } from "vitest";
import type { MergedOptions, MiddlewareCallbackParams } from "openapi-fetch";
import { MAX_REPLAY_BYTES, authMiddleware, replayableCopy, type AuthBridge, type RefreshOutcome } from "./authMiddleware";
import { createApiClient } from "./client";
import { SessionChangingError, SessionRetryError, describeError } from "./errors";

const BASE = "http://console.example.test";

interface Seen {
  url: string;
  path: string;
  authorization: string | null;
  console: string | null;
  body: string;
}

/** A server that accepts exactly one token; `valid` changes when the bridge refreshes. */
function setup(options: { outcome?: RefreshOutcome; refreshFails?: boolean; alwaysUnauthorized?: boolean } = {}) {
  let token: string | null = "old";
  let generation = 1;
  let switching = false;
  let ended = false;
  const valid = "new";
  const seen: Seen[] = [];
  const fetch = vi.fn(async (request: Request) => {
    const url = new URL(request.url);
    seen.push({
      url: url.href, path: url.pathname, authorization: request.headers.get("Authorization"),
      console: request.headers.get("X-Brain-Console"), body: await request.text(),
    });
    const ok = !options.alwaysUnauthorized && request.headers.get("Authorization") === `Bearer ${valid}`;
    return new Response(JSON.stringify(ok ? { items: [] } : { error: { code: "unauthenticated", message: "no" } }),
      { status: ok ? 200 : 401, headers: { "Content-Type": "application/json" } });
  });
  let release: () => void = () => undefined;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  let renewals = 0;
  let inFlight: Promise<RefreshOutcome> | null = null;
  const bridge: AuthBridge = {
    accessToken: () => token,
    generation: () => generation,
    switching: () => switching,
    ended: () => ended,
    // Single flight, like the session layer's coordinator.
    refresh: vi.fn(() => (inFlight ??= (async (): Promise<RefreshOutcome> => {
      await gate;
      renewals += 1;
      if (options.refreshFails) throw new Error("server down");
      const outcome = options.outcome ?? "renewed";
      if (outcome === "renewed") token = valid;
      if (outcome === "abandoned") {
        generation += 1;
        token = valid;
      }
      return outcome;
    })().finally(() => {
      inFlight = null;
    }))),
    sessionLost: vi.fn(() => {
      token = null;
    }),
  };
  const client = createApiClient({ baseUrl: BASE, fetch, auth: bridge });
  return {
    client, bridge, fetch, seen, release, renewals: () => renewals,
    endSession: () => {
      generation += 1;
      token = null;
    },
    /** Sign-out (or a refused refresh) of a signed-in session: a new generation, no token, `ended`. */
    endSignedIn: () => {
      generation += 1;
      token = null;
      ended = true;
    },
    /** The next sign-in: a token again, no longer ended. */
    signInAgain: () => {
      generation += 1;
      token = valid;
      ended = false;
    },
    /** A tab that was never signed in: no token, not ended. */
    neverSignedIn: () => {
      token = null;
    },
    setSwitching: (value: boolean) => {
      switching = value;
      if (value) generation += 1;
    },
  };
}

function middlewareParams(request: Request, fetch = vi.fn()) {
  return {
    request, schemaPath: "/v1/tokens", params: {}, id: "r1",
    options: { fetch } as unknown as MergedOptions,
  } as MiddlewareCallbackParams;
}

describe("authMiddleware", () => {
  it("adds the bearer token, and the console header only on login, refresh and logout", async () => {
    const { client, seen, release } = setup();
    release();
    await client.GET("/v1/machines");
    await client.POST("/v1/auth/refresh", { body: {} });
    await client.POST("/v1/auth/logout");
    await client.POST("/v1/auth/login", { body: { login: "alice", password: "pw", client: "web" } });
    const byPath = Object.fromEntries(seen.map((entry) => [entry.path, entry.console]));
    expect(byPath["/v1/machines"]).toBeNull();
    expect(byPath["/v1/auth/refresh"]).toBe("1");
    expect(byPath["/v1/auth/logout"]).toBe("1");
    expect(byPath["/v1/auth/login"]).toBe("1");
    expect(seen[0]?.authorization).toMatch(/^Bearer /);
  });

  it("sends nothing of ours to another origin or outside /v1/", async () => {
    const { client, bridge, seen, release } = setup();
    release();
    await client.GET("/v1/machines", { baseUrl: "http://elsewhere.example.test" });
    await client.POST("/v1/auth/login", { baseUrl: "http://elsewhere.example.test", body: { login: "alice", password: "pw", client: "web" } });
    await client.GET("/v1/machines", { baseUrl: `${BASE}/proxy` });
    expect(seen.map((entry) => [entry.authorization, entry.console])).toEqual([[null, null], [null, null], [null, null]]);
    expect(bridge.refresh).not.toHaveBeenCalled();
  });

  it("on a 401 refreshes once and retries the request once with the new token", async () => {
    const { client, bridge, seen, release } = setup();
    release();
    const { response } = await client.GET("/v1/machines");
    expect(response.status).toBe(200);
    expect(bridge.refresh).toHaveBeenCalledTimes(1);
    expect(seen.map((entry) => entry.authorization)).toEqual(["Bearer old", "Bearer new"]);
  });

  it("replays a JSON body on the retry", async () => {
    const { client, seen, release } = setup();
    release();
    await client.POST("/v1/tokens", { body: { name: "ci" } });
    expect(seen.map((entry) => entry.body)).toEqual(['{"name":"ci"}', '{"name":"ci"}']);
  });

  it("replays a FormData body on the retry", async () => {
    const { client, seen, release } = setup();
    release();
    const form = new FormData();
    form.set("note", "hello");
    await client.POST("/v1/tokens", { body: form as never, bodySerializer: (body: unknown) => body as FormData });
    expect(seen).toHaveLength(2);
    expect(seen[1]?.body).toBe(seen[0]?.body);
    expect(seen[1]?.body).toContain("hello");
  });

  it("shares one refresh between concurrent 401s", async () => {
    const { client, renewals, release } = setup();
    const calls = Promise.all([client.GET("/v1/machines"), client.GET("/v1/users"), client.GET("/v1/tokens")]);
    await new Promise((resolve) => setTimeout(resolve, 0));
    release();
    const results = await calls;
    expect(results.map((result) => result.response.status)).toEqual([200, 200, 200]);
    expect(renewals()).toBe(1);
  });

  it("does not refresh again when another call already renewed the token", async () => {
    const { client, bridge, release } = setup();
    release();
    await client.GET("/v1/machines");
    expect(bridge.refresh).toHaveBeenCalledTimes(1);
    await client.GET("/v1/users");
    expect(bridge.refresh).toHaveBeenCalledTimes(1);
  });

  it("never loops: a retry that is still 401 ends the session", async () => {
    const { client, bridge, fetch, release } = setup({ alwaysUnauthorized: true });
    release();
    const { response } = await client.GET("/v1/machines");
    expect(response.status).toBe(401);
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(bridge.refresh).toHaveBeenCalledTimes(1);
    expect(bridge.sessionLost).toHaveBeenCalledTimes(1);
  });

  it("invalid_refresh: no retry, the session becomes anonymous", async () => {
    const { client, bridge, fetch, release } = setup({ outcome: "ended" });
    release();
    const { response } = await client.GET("/v1/machines");
    expect(response.status).toBe(401);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(bridge.sessionLost).toHaveBeenCalledTimes(1);
  });

  it("an abandoned refresh (signed out, or another user) is not used: the call rejects with session_retry", async () => {
    const { client, bridge, fetch, release } = setup({ outcome: "abandoned" });
    release();
    const failure = await client.GET("/v1/machines").catch((caught: unknown) => caught);
    expect(failure).toBeInstanceOf(SessionRetryError);
    expect(describeError(failure).kind).toBe("session_retry");
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(bridge.sessionLost).not.toHaveBeenCalled();
  });

  it("a request made for a session that ended before it left is never sent", async () => {
    const { client, bridge, fetch, endSession, release } = setup();
    const call = client.GET("/v1/machines");
    endSession();
    release();
    await expect(call).rejects.toBeInstanceOf(SessionChangingError);
    expect(bridge.refresh).not.toHaveBeenCalled();
    expect(fetch).not.toHaveBeenCalled();
  });

  it("while the session changes hands no API request goes out; the session calls still do", async () => {
    const { client, fetch, setSwitching, release } = setup();
    release();
    setSwitching(true);
    await expect(client.GET("/v1/machines")).rejects.toBeInstanceOf(SessionChangingError);
    await expect(client.GET("/v1/auth/me")).rejects.toBeInstanceOf(SessionChangingError);
    expect(fetch).not.toHaveBeenCalled();
    await client.GET("/v1/auth/me", { headers: { Authorization: "Bearer next" } });
    expect(fetch).toHaveBeenCalledTimes(1);
    setSwitching(false);
    // A request made while switching stays refused afterwards too (older generation).
    await client.GET("/v1/machines");
    expect(fetch).toHaveBeenCalledTimes(3);
  });

  it("after a signed-in session ended, a page call is refused and nothing is sent; the session calls still go out", async () => {
    const { client, fetch, endSignedIn, release } = setup();
    release();
    endSignedIn();
    await expect(client.GET("/v1/projects")).rejects.toBeInstanceOf(SessionChangingError);
    await expect(client.GET("/v1/auth/me")).rejects.toBeInstanceOf(SessionChangingError);
    expect(fetch).not.toHaveBeenCalled();
    await client.POST("/v1/auth/logout");
    await client.GET("/v1/auth/methods");
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it("before any session a page call goes out (a tab that was never signed in is not an ended one)", async () => {
    // As the gateway answers without a session: the refresh is "ended", the 401 is the answer.
    const { client, seen, neverSignedIn, release } = setup({ outcome: "ended" });
    release();
    neverSignedIn();
    const { response } = await client.GET("/v1/machines");
    expect(seen.map((entry) => entry.authorization)).toEqual([null]);
    expect(response.status).toBe(401);
  });

  it("after the next sign-in the first page calls go out again, with the new token", async () => {
    const { client, seen, endSignedIn, signInAgain, release } = setup();
    release();
    endSignedIn();
    await expect(client.GET("/v1/machines")).rejects.toBeInstanceOf(SessionChangingError);
    signInAgain();
    const { response } = await client.GET("/v1/auth/me");
    expect(response.status).toBe(200);
    expect(seen.map((entry) => entry.authorization)).toEqual(["Bearer new"]);
  });

  it("a 401 whose refresh finishes after the session changed is not retried with the new token", async () => {
    const { client, fetch, seen, endSession, release, renewals } = setup();
    const call = client.GET("/v1/machines");
    await vi.waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
    await new Promise((resolve) => setTimeout(resolve, 0));
    endSession();
    release();
    await expect(call).rejects.toBeInstanceOf(SessionRetryError);
    expect(renewals()).toBe(1);
    expect(seen.filter((entry) => entry.authorization === "Bearer new")).toEqual([]);
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it("never refreshes on a 401 of the auth calls themselves, /me and /methods included", async () => {
    const { client, bridge, release } = setup();
    release();
    await client.POST("/v1/auth/login", { body: { login: "alice", password: "wrong", client: "web" } });
    await client.POST("/v1/auth/refresh", { body: {} });
    await client.POST("/v1/auth/logout");
    await client.GET("/v1/auth/me");
    await client.GET("/v1/auth/methods");
    expect(bridge.refresh).not.toHaveBeenCalled();
  });

  it("a refresh that cannot reach the server rejects the call instead of signing out", async () => {
    const { client, bridge, release } = setup({ refreshFails: true });
    release();
    await expect(client.GET("/v1/machines")).rejects.toThrow("server down");
    expect(bridge.sessionLost).not.toHaveBeenCalled();
  });

  it("an aborted call is not replayed after the refresh", async () => {
    const { client, fetch, release } = setup();
    const controller = new AbortController();
    const call = client.GET("/v1/machines", { signal: controller.signal });
    await new Promise((resolve) => setTimeout(resolve, 0));
    controller.abort();
    release();
    await expect(call).rejects.toThrow();
    expect(fetch).toHaveBeenCalledTimes(1);
  });

  it("does not retry a request whose body cannot be replayed, but still refreshes", async () => {
    const bridge: AuthBridge = {
      accessToken: () => "old", generation: () => 1, switching: () => false, ended: () => false, refresh: vi.fn(async (): Promise<RefreshOutcome> => "renewed"), sessionLost: vi.fn(),
    };
    const middleware = authMiddleware(bridge, BASE);
    const request = new Request(`${BASE}/v1/tokens`, { method: "POST", body: new Blob([new Uint8Array(MAX_REPLAY_BYTES + 1)]) });
    const fetch = vi.fn();
    const params = middlewareParams(request, fetch);
    await middleware.onRequest?.(params);
    await expect(middleware.onResponse?.({ ...params, response: new Response(null, { status: 401 }) })).rejects.toBeInstanceOf(SessionRetryError);
    expect(bridge.refresh).toHaveBeenCalledTimes(1);
    expect(bridge.sessionLost).not.toHaveBeenCalled();
    expect(fetch).not.toHaveBeenCalled();
  });
});

describe("replayableCopy", () => {
  it("copies an unread request and refuses a consumed one", async () => {
    const fresh = new Request(`${BASE}/v1/tokens`, { method: "POST", body: "x", headers: { "Content-Type": "application/json" } });
    expect(await (await replayableCopy(fresh))?.text()).toBe("x");
    await fresh.text();
    expect(await replayableCopy(fresh)).toBeNull();
  });

  it("bounds a JSON body like any other: over the limit, no copy", async () => {
    const big = new Request(`${BASE}/v1/tokens`, { method: "POST", body: JSON.stringify({ text: "x".repeat(MAX_REPLAY_BYTES) }), headers: { "Content-Type": "application/json" } });
    expect(await replayableCopy(big)).toBeNull();
    expect(big.bodyUsed).toBe(false);
  });

  it("copies URLSearchParams and a request without a body", async () => {
    const form = new Request(`${BASE}/v1/tokens`, { method: "POST", body: new URLSearchParams({ a: "1" }) });
    expect(await (await replayableCopy(form))?.text()).toBe("a=1");
    expect(await replayableCopy(new Request(`${BASE}/v1/tokens`))).not.toBeNull();
  });

  it("keeps a binary body up to the limit and refuses a larger one", async () => {
    const small = new Request(`${BASE}/v1/files`, { method: "POST", body: new Blob([new Uint8Array(1024)]) });
    const copy = await replayableCopy(small);
    expect((await copy?.arrayBuffer())?.byteLength).toBe(1024);
    const large = new Request(`${BASE}/v1/files`, { method: "POST", body: new Blob([new Uint8Array(MAX_REPLAY_BYTES + 1)]) });
    expect(await replayableCopy(large)).toBeNull();
    // The original is still sendable after the size check.
    expect(large.bodyUsed).toBe(false);
  });

  it("never hands the original to the Request constructor and leaves it sendable", async () => {
    const original = new Request(`${BASE}/v1/tokens`, { method: "POST", body: JSON.stringify({ name: "ci" }), headers: { "Content-Type": "application/json" } });
    const Native = globalThis.Request;
    const inputs: unknown[] = [];
    // Chromium marks a Request used when it is the constructor's input, even with init.body.
    class Watched extends Native {
      constructor(input: RequestInfo | URL, init?: RequestInit) {
        inputs.push(input);
        super(input, init);
      }
    }
    vi.stubGlobal("Request", Watched);
    let copy: Request | null;
    try {
      copy = await replayableCopy(original);
    } finally {
      vi.unstubAllGlobals();
    }
    expect(inputs.some((input) => input instanceof Native)).toBe(false);
    expect(original.bodyUsed).toBe(false);
    // What a browser fetch does with the original: it must still be usable, and carry its body.
    expect(await new Request(original).text()).toBe(`{"name":"ci"}`);
    expect(copy?.method).toBe("POST");
    expect(copy?.headers.get("Content-Type")).toBe("application/json");
    expect(await copy?.text()).toBe(`{"name":"ci"}`);
  });

  it("keeps the replay's signal tied to the original's", async () => {
    const controller = new AbortController();
    const original = new Request(`${BASE}/v1/tokens`, { method: "POST", body: "x", signal: controller.signal });
    const copy = await replayableCopy(original);
    controller.abort();
    expect(copy?.signal.aborted).toBe(true);
  });
});
