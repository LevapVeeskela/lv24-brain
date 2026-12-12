import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { getUserStats, isDisabled, searchUsers, setUserDisabled, toUser, toUserStats } from "@/entities/user";
import { AdminUserDetailStore } from "./AdminUserDetailStore";
import { AdminUsersStore, USER_SEARCH_DEBOUNCE_MS } from "./AdminUsersStore";
import { queryFromUserFilters, userFiltersFromQuery } from "./filters";
import { GENERATED_PASSWORD_LENGTH, generatePassword, passwordProblem } from "./password";
import { userRefusalKey } from "./refusal";

const user = (id: string, extra: Record<string, unknown> = {}) => toUser({ id, login: id, displayName: "", role: "member", ...extra });

describe("user filters", () => {
  it("round-trips through the address and drops an unknown role or state", () => {
    expect(userFiltersFromQuery(new URLSearchParams("q=al&role=admin"))).toEqual({ q: "al", role: "admin", state: "" });
    expect(userFiltersFromQuery(new URLSearchParams("role=owner&state=gone"))).toEqual({ q: "", role: "", state: "" });
    expect(userFiltersFromQuery(new URLSearchParams("state=disabled"))).toEqual({ q: "", role: "", state: "disabled" });
    expect(queryFromUserFilters({ q: "", role: "", state: "" })).toEqual({});
    expect(queryFromUserFilters({ q: "al", role: "viewer", state: "enabled" })).toEqual({ q: "al", role: "viewer", state: "enabled" });
  });
});

describe("user entity", () => {
  it("reads disabledAt (absent while enabled) and refuses a broken total or count", async () => {
    expect(isDisabled(user("bob"))).toBe(false);
    expect(isDisabled(user("bob", { disabledAt: "2026-12-01T10:00:00Z" }))).toBe(true);
    const { api } = fakeApi(() => json(200, { items: [], total: -1 }));
    await expect(searchUsers(api, { limit: 10, offset: 0 })).rejects.toThrow();
    expect(() => toUserStats({ records: { notes: 1, decisions: 0, attempts: 0, handoffs: "x" }, takeaways: 0, takeawaysProposed: 0, sessions: 0, machines: 0 })).toThrow();
  });

  it("sends the list query, the pinned revision on disable/enable, and the reason header on stats", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/users") return json(200, { items: [{ id: "bob", login: "bob" }], total: 7 });
      if (request.path.endsWith("/stats")) return json(200, { records: { notes: 1, decisions: 2, attempts: 3, handoffs: 4 }, takeaways: 5, takeawaysProposed: 6, sessions: 7, sessionsSince: "2026-11-01T00:00:00Z", machines: 8 });
      return json(200, { id: "bob", login: "bob", revision: 4, disabledAt: "2026-12-01T10:00:00Z" });
    });
    expect(await searchUsers(api, { q: "bo", role: "member", state: "disabled", limit: 50, offset: 50 })).toMatchObject({ total: 7 });
    expect(Object.fromEntries(requests[0]?.query ?? [])).toEqual({ q: "bo", role: "member", state: "disabled", limit: "50", offset: "50" });
    expect((await setUserDisabled(api, { id: "bob", revision: 3 }, true)).disabledAt).not.toBe("");
    expect(requests[1]).toMatchObject({ method: "POST", path: "/v1/users/bob/disable", body: { revision: 3 } });
    await setUserDisabled(api, { id: "bob", revision: 4 }, false);
    expect(requests[2]?.path).toBe("/v1/users/bob/enable");
    expect((await getUserStats(api, "bob", { "X-Access-Reason-Encoded": "a%20b" })).machines).toBe(8);
    expect(requests[3]?.headers.get("X-Access-Reason-Encoded")).toBe("a%20b");
  });
});

describe("passwords", () => {
  it("follows the server's byte rule", () => {
    expect(passwordProblem("short")).toBe("tooShort");
    expect(passwordProblem("ёёёёё")).toBeNull();
    expect(passwordProblem("x".repeat(1025))).toBe("tooLong");
  });

  it("generates from the CSPRNG without bias, at the full length", () => {
    // Bytes at or above the rejection limit are skipped, never folded into the alphabet.
    let calls = 0;
    const random = (bytes: Uint8Array) => { bytes.fill(calls++ === 0 ? 255 : 0); };
    expect(generatePassword(random)).toBe("A".repeat(GENERATED_PASSWORD_LENGTH));
    expect(calls).toBe(2);
    expect(generatePassword()).toMatch(/^[A-Za-z2-9]{20}$/);
  });
});

describe("refusals", () => {
  it("names the server's refusals in the page's words", () => {
    expect(userRefusalKey(new ApiError(409, "last_superadmin", "x"), "role")).toBe("adminUsers.refused.lastSuperadmin");
    expect(userRefusalKey(new ApiError(409, "last_admin", "x"), "role")).toBe("adminUsers.refused.lastAdmin");
    expect(userRefusalKey(new ApiError(409, "conflict", "x"), "create")).toBe("adminUsers.refused.loginTaken");
    expect(userRefusalKey(new ApiError(409, "conflict", "x"), "role")).toBe("adminUsers.refused.changed");
    expect(userRefusalKey(new ApiError(403, "forbidden", "x"), "revoke")).toBe("adminUsers.refused.superadminOnly");
    expect(userRefusalKey(new ApiError(500, "internal", "x"), "role")).toBeNull();
    expect(userRefusalKey(new ApiError(403, "cannot_disable_self", "x"), "disable")).toBe("adminUsers.refused.cannotDisableSelf");
    expect(userRefusalKey(new ApiError(409, "last_superadmin", "x"), "disable")).toBe("adminUsers.refused.lastSuperadminDisable");
    expect(userRefusalKey(new ApiError(409, "last_admin", "x"), "disable")).toBe("adminUsers.refused.lastAdminDisable");
    expect(userRefusalKey(new ApiError(403, "forbidden", "x"), "enable")).toBe("adminUsers.refused.superadminOnlyState");
    expect(userRefusalKey(new ApiError(409, "conflict", "x"), "disable")).toBe("adminUsers.refused.changed");
  });
});

afterEach(() => {
  vi.useRealTimers();
});

const page = (from: number, count: number) => Array.from({ length: count }, (_, index) => {
  const id = `u${String(from + index).padStart(3, "0")}`;
  return { id, login: id, role: "member", revision: 1 };
});

describe("AdminUsersStore", () => {
  it("pages on the server with total, re-reads on a filter change, debounces the search, and merges a change in place", async () => {
    vi.useFakeTimers();
    const { api, requests } = fakeApi((request) => {
      if (request.method === "GET" && request.path === "/v1/users") {
        const offset = Number(request.query.get("offset"));
        return json(200, { items: offset === 0 ? page(0, PAGE_SIZE) : page(PAGE_SIZE, 5), total: PAGE_SIZE + 5 });
      }
      if (request.method === "POST") return json(200, { ...page(0, 1)[0], revision: 2, disabledAt: "2026-12-01T10:00:00Z" });
      return undefined;
    });
    const lists = () => requests.filter((request) => request.path === "/v1/users");
    const store = new AdminUsersStore(api, { q: "", role: "", state: "disabled" });
    await store.load();
    expect(store.list.items).toHaveLength(PAGE_SIZE);
    expect(store.total).toBe(PAGE_SIZE + 5);
    expect(store.list.hasMore).toBe(true);
    expect(lists()[0]?.query.get("state")).toBe("disabled");
    await store.list.loadMore();
    expect(store.list.items).toHaveLength(PAGE_SIZE + 5);
    expect(store.list.hasMore).toBe(false);

    await store.setFilters({ q: "", role: "admin", state: "disabled" });
    expect(lists().at(-1)?.query.get("role")).toBe("admin");
    const before = lists().length;
    store.setSearch("u0");
    store.setSearch("u00");
    expect(lists()).toHaveLength(before);
    await vi.advanceTimersByTimeAsync(USER_SEARCH_DEBOUNCE_MS);
    expect(lists()).toHaveLength(before + 1);
    expect(lists().at(-1)?.query.get("q")).toBe("u00");

    const first = store.list.items[0];
    if (!first) throw new Error("no user");
    await store.actions.setDisabled(first, true);
    expect(requests.at(-1)).toMatchObject({ path: "/v1/users/u000/disable", body: { revision: 1 } });
    // The answer is a disabled member: it still matches state=disabled but not role=admin, so it leaves the list.
    expect(store.list.items.some((item) => item.id === "u000")).toBe(false);
    await store.setFilters({ q: "u00", role: "", state: "disabled" });
    const next = store.list.items[0];
    if (!next) throw new Error("no user");
    await store.actions.setDisabled(next, true);
    expect(isDisabled(store.list.items[0] ?? user("x"))).toBe(true);
    store.dispose();
  });

  it("re-reads the account after a stale disable so the dialog can ask again", async () => {
    const { api } = fakeApi((request) => {
      if (request.method === "GET" && request.path === "/v1/users") return json(200, { items: page(0, 1), total: 1 });
      if (request.method === "POST") return apiError(409, "conflict");
      if (request.method === "GET") return json(200, { ...page(0, 1)[0], revision: 5, disabledAt: "2026-12-01T10:00:00Z" });
      return undefined;
    });
    const store = new AdminUsersStore(api);
    await store.load();
    const first = store.list.items[0];
    if (!first) throw new Error("no user");
    expect(await store.actions.setDisabled(first, true)).toBeNull();
    expect(store.actions.refreshedOf("disable", "u000")).toBe(true);
    expect(store.list.items[0]?.revision).toBe(5);
    store.dispose();
  });
});

describe("AdminUsersStore under filters (a write that moves a row out)", () => {
  const DISABLED = "2026-12-01T10:00:00Z";
  /** The server as filters see it: the rows of `all` that are enabled, paged, with total. */
  function enabledServer(all: { id: string; login: string; role: string; revision: number; disabledAt?: string }[]) {
    return fakeApi((request) => {
      if (request.method === "GET" && request.path === "/v1/users") {
        const rows = all.filter((row) => request.query.get("state") !== "enabled" || !row.disabledAt);
        const offset = Number(request.query.get("offset"));
        const limit = Number(request.query.get("limit"));
        return json(200, { items: rows.slice(offset, offset + limit), total: rows.length });
      }
      const disable = /^\/v1\/users\/([^/]+)\/disable$/.exec(request.path);
      if (disable) {
        const row = all.find((item) => item.id === disable[1]);
        if (!row) return undefined;
        row.disabledAt = DISABLED;
        return json(200, row);
      }
      if (request.method === "PATCH") return json(200, { ...all[1], role: "viewer" });
      if (request.method === "POST" && request.path === "/v1/users") return json(201, { id: `id-${String((request.body as { login: string }).login)}`, ...(request.body as object) });
      return undefined;
    });
  }

  it("disabling under state=enabled removes the row, lowers total, and the next page skips no one", async () => {
    const all = page(0, PAGE_SIZE + 2);
    const { api, requests } = enabledServer(all);
    const store = new AdminUsersStore(api, { q: "", role: "", state: "enabled" });
    await store.load();
    expect(store.total).toBe(PAGE_SIZE + 2);
    const first = store.list.items[0];
    if (!first) throw new Error("no user");
    await store.actions.setDisabled(first, true);
    expect(store.list.items.some((item) => item.id === first.id)).toBe(false);
    expect(store.total).toBe(PAGE_SIZE + 1);
    await store.list.loadMore();
    // The server's list shrank by one: the next page starts one row earlier and brings both remaining users.
    expect(requests.filter((request) => request.path === "/v1/users").at(-1)?.query.get("offset")).toBe(String(PAGE_SIZE - 1));
    expect(store.list.items.map((item) => item.id)).toEqual(all.slice(1).map((item) => item.id));
    expect(store.list.hasMore).toBe(false);
    store.dispose();
  });

  it("a role change that leaves the role filter removes the row; one that still matches replaces it", async () => {
    const { api } = enabledServer(page(0, 3));
    const store = new AdminUsersStore(api, { q: "", role: "member", state: "" });
    await store.load();
    const second = store.list.items[1];
    if (!second) throw new Error("no user");
    await store.actions.changeRole(second, "viewer");
    expect(store.list.items.map((item) => item.id)).toEqual(["u000", "u002"]);
    expect(store.total).toBe(2);
    store.dispose();
    const open = new AdminUsersStore(enabledServer(page(0, 3)).api);
    await open.load();
    const row = open.list.items[1];
    if (!row) throw new Error("no user");
    await open.actions.changeRole(row, "viewer");
    expect(open.list.items[1]?.role).toBe("viewer");
    expect(open.total).toBe(3);
    open.dispose();
  });

  it("a created account is shown (and counted) only when it matches the filters", async () => {
    const { api } = enabledServer(page(0, 2));
    const store = new AdminUsersStore(api, { q: "new", role: "", state: "" });
    await store.load();
    expect(store.total).toBe(2);
    await store.actions.create({ login: "newbie", displayName: "", role: "member", authSource: "oidc" });
    expect(store.list.items[0]?.login).toBe("newbie");
    expect(store.total).toBe(3);
    await store.setFilters({ q: "new", role: "admin", state: "" });
    const total = store.total;
    await store.actions.create({ login: "newer", displayName: "", role: "member", authSource: "oidc" });
    expect(store.list.items.some((item) => item.login === "newer")).toBe(false);
    expect(store.total).toBe(total);
    store.dispose();
  });

  it("a stale search answer never writes its rows or its total (fast double search)", async () => {
    vi.useFakeTimers();
    const pending: { q: string; resolve: (response: Response) => void }[] = [];
    const { api } = fakeApi((request) => new Promise<Response>((resolve) => { pending.push({ q: request.query.get("q") ?? "", resolve }); }));
    const store = new AdminUsersStore(api);
    void store.load();
    pending.shift()?.resolve(json(200, { items: page(0, 3), total: 3 }));
    await vi.advanceTimersByTimeAsync(0);
    store.setSearch("a");
    await vi.advanceTimersByTimeAsync(USER_SEARCH_DEBOUNCE_MS);
    store.setSearch("ab");
    await vi.advanceTimersByTimeAsync(USER_SEARCH_DEBOUNCE_MS);
    // "ab" answers first, then the cancelled "a" answers late.
    pending.find((call) => call.q === "ab")?.resolve(json(200, { items: page(10, 1), total: 1 }));
    await vi.advanceTimersByTimeAsync(0);
    pending.find((call) => call.q === "a")?.resolve(json(200, { items: page(20, 2), total: 99 }));
    await vi.advanceTimersByTimeAsync(0);
    expect(store.total).toBe(1);
    expect(store.list.items.map((item) => item.id)).toEqual(["u010"]);
    store.dispose();
  });
});

describe("AdminUserDetailStore stats", () => {
  const stats = { records: { notes: 1, decisions: 0, attempts: 0, handoffs: 0 }, takeaways: 0, takeawaysProposed: 0, sessions: 0, sessionsSince: "2026-11-01T00:00:00Z", machines: 0 };
  const handler = (answer: () => Response) => (request: { path: string }) => {
    if (request.path.endsWith("/stats")) return answer();
    if (request.path === "/v1/machines") return json(200, { items: [] });
    return json(200, { id: "erin", login: "erin" });
  };

  it("reads another user's counts only after the admin asks, then with a reason when required", async () => {
    let asks = 0;
    const { api, requests } = fakeApi(handler(() => (asks++ === 0 ? apiError(400, "access_reason_required") : json(200, stats))));
    const statsReads = () => requests.filter((request) => request.path.endsWith("/stats"));
    const store = new AdminUserDetailStore(api, "erin", false);
    await store.load();
    expect(statsReads()).toHaveLength(0);
    await store.showStats();
    expect(store.statsReasonPending).toBe(true);
    await store.readStatsWithReason("support ticket");
    expect(statsReads()).toHaveLength(2);
    expect(statsReads()[1]?.headers.get("X-Access-Reason-Encoded")).toBe("support%20ticket");
    expect(store.stats.value?.notes).toBe(1);
    store.dispose();
  });

  it("reads the viewer's own counts at once", async () => {
    const { api, requests } = fakeApi(handler(() => json(200, stats)));
    const store = new AdminUserDetailStore(api, "alice", true);
    await store.load();
    expect(requests.filter((request) => request.path.endsWith("/stats"))).toHaveLength(1);
    store.dispose();
  });
});
