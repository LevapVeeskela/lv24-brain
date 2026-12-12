import { afterEach, describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { HARNESS_DEBOUNCE_MS, SessionsListStore } from "./SessionsListStore";
import { EMPTY_SESSION_FILTERS, queryFromSessionFilters, sessionFiltersFromQuery } from "./filters";

const session = (id: string) => ({ id, harness: "claude", status: "closed", startedAt: "2026-12-12T10:00:00Z", userId: "u-member", visibility: "private" });

function store(handler: FakeHandler, userFilter = false, filters = EMPTY_SESSION_FILTERS) {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/projects") return json(200, { items: [{ id: "apollo", name: "Apollo" }] });
    if (request.path === "/v1/machines") return json(200, { items: [{ id: "m1", name: "laptop" }] });
    return handler(request);
  });
  return {
    store: new SessionsListStore(api, filters, { userFilter, viewerId: "u-member" }),
    requests: () => requests.filter((r) => r.path === "/v1/sessions"),
    machineRequests: () => requests.filter((r) => r.path === "/v1/machines"),
  };
}

afterEach(() => vi.useRealTimers());

describe("session filters in the URL", () => {
  it("round-trips the filters and leaves empty ones out", () => {
    const parsed = sessionFiltersFromQuery(new URLSearchParams("project=apollo&harness=claude&machine=m1&status=open&outcome=failed&since=2026-12-01&until=2026-12-12"));
    expect(parsed.valid).toBe(true);
    if (!parsed.valid) return;
    expect(queryFromSessionFilters(parsed.filters)).toEqual({
      project: "apollo", harness: "claude", machine: "m1", status: "open", outcome: "failed", since: "2026-12-01", until: "2026-12-12",
    });
    expect(queryFromSessionFilters(EMPTY_SESSION_FILTERS)).toEqual({});
  });

  it("treats a value that names nothing as an invalid address", () => {
    for (const query of [
      "status=done", "outcome=unknown", "since=2026-12-12&until=2026-12-01",
      "harness=Claude", "project=..", "machine=a%2Fb", "user=u1",
    ]) {
      expect(sessionFiltersFromQuery(new URLSearchParams(query)).valid, query).toBe(false);
    }
    expect(sessionFiltersFromQuery(new URLSearchParams("user=u1"), { userFilter: true }).valid).toBe(true);
  });

  it("drops an old relative day or a broken day instead of refusing the address", () => {
    for (const query of ["since=7d", "since=2026-02-30", "until=2026-1-5", "since=90d&status=open"]) {
      const parsed = sessionFiltersFromQuery(new URLSearchParams(query));
      expect(parsed.valid && parsed.dropped, query).toBe(true);
      if (parsed.valid) expect(parsed.filters.since + parsed.filters.until, query).toBe("");
    }
    const kept = sessionFiltersFromQuery(new URLSearchParams("since=2026-12-01"));
    expect(kept.valid && !kept.dropped && kept.filters.since).toBe("2026-12-01");
  });

});

describe("sessions list store", () => {
  it("reads the caller's own sessions, also for an admin, and pages", async () => {
    const { store: list, requests } = store((request) => json(200, { items: request.query.get("offset") === "0" ? Array.from({ length: 50 }, (_, i) => session(`s${i}`)) : [session("s50")] }));
    await list.load();
    expect(list.list.view).toBe("filled");
    expect(requests()[0]?.query.get("createdBy")).toBe("me");
    expect(requests()[0]?.query.has("user")).toBe(false);
    await list.list.loadMore();
    expect(list.list.items).toHaveLength(51);
    expect(requests()[1]?.query.get("offset")).toBe("50");
    expect(list.list.hasMore).toBe(false);
  });

  it("with the user filter sends user= instead (every user when empty)", async () => {
    const { store: list, requests } = store(() => json(200, { items: [] }), true);
    await list.load();
    expect(requests()[0]?.query.has("createdBy")).toBe(false);
    expect(requests()[0]?.query.has("user")).toBe(false);
    await list.setUser("u-other");
    expect(requests()[1]?.query.get("user")).toBe("u-other");
    expect(list.list.view).toBe("empty");
  });

  it("sends the filters, the outcome and the local days as instants", async () => {
    const { store: list, requests } = store(() => json(200, { items: [session("s1")] }));
    await list.load();
    await list.setProject("apollo");
    await list.setStatus("open");
    await list.setOutcome("partial");
    await list.setSince("2026-12-01");
    await list.setUntil("2026-12-12");
    await list.setMachine("m1");
    const query = requests().at(-1)?.query;
    expect(query?.get("project")).toBe("apollo");
    expect(query?.get("status")).toBe("open");
    expect(query?.get("outcome")).toBe("partial");
    expect(query?.get("since")).toBe(new Date(2026, 11, 1).toISOString());
    expect(query?.get("until")).toBe(new Date(2026, 11, 12, 23, 59, 59, 999).toISOString());
    expect(query?.get("machine")).toBe("m1");
  });

  it("cancels the previous request when a filter changes", async () => {
    let first = true;
    const { store: list, requests } = store(() => {
      if (first) { first = false; return new Promise<Response>(() => undefined); }
      return json(200, { items: [session("s2")] });
    });
    const pending = list.load();
    await vi.waitFor(() => expect(requests()).toHaveLength(1));
    await list.setStatus("open");
    await pending;
    expect(requests()[0]?.signal.aborted).toBe(true);
    expect(list.list.items.map((item) => item.id)).toEqual(["s2"]);
  });

  it("debounces the harness and never sends an invalid slug", async () => {
    vi.useFakeTimers();
    const { store: list, requests } = store(() => json(200, { items: [] }));
    await list.load();
    list.setHarness("Cl");
    list.setHarness("claude");
    expect(requests()).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(HARNESS_DEBOUNCE_MS);
    expect(requests()).toHaveLength(2);
    expect(requests()[1]?.query.get("harness")).toBe("claude");
    list.setHarness("-bad");
    expect(list.harnessInvalid).toBe(true);
    await vi.advanceTimersByTimeAsync(HARNESS_DEBOUNCE_MS * 2);
    expect(requests()).toHaveLength(2);
    list.dispose();
  });

  it("shows the server's refusal as the error state", async () => {
    const { store: list } = store(() => apiError(403, "forbidden"));
    await list.load();
    expect(list.list.view).toBe("error");
  });

  it("offers only the viewer's machines on the own list, the chosen user's on the admin list", async () => {
    const own = store(() => json(200, { items: [] }));
    await own.store.load();
    expect(own.machineRequests()[0]?.query.get("userId")).toBe("u-member");
    const admin = store(() => json(200, { items: [] }), true);
    await admin.store.load();
    expect(admin.machineRequests()[0]?.query.has("userId")).toBe(false);
    await admin.store.setUser("u-other");
    expect(admin.machineRequests()[1]?.query.get("userId")).toBe("u-other");
  });

  it("keeps the day range for Load more and sends no request for an inverted range", async () => {
    const { store: list, requests } = store(
      (request) => json(200, { items: request.query.get("offset") === "0" ? Array.from({ length: 50 }, (_, i) => session(`s${i}`)) : [] }),
      false, { ...EMPTY_SESSION_FILTERS, since: "2026-12-01" },
    );
    await list.load();
    await list.list.loadMore();
    expect(requests()[1]?.query.get("since")).toBe(requests()[0]?.query.get("since"));
    await list.setUntil("2026-11-01");
    expect(list.rangeInverted).toBe(true);
    expect(list.sendable).toBe(false);
    await list.setProject("apollo");
    expect(requests()).toHaveLength(2);
    expect(queryFromSessionFilters(list.filters)).toEqual({ project: "apollo" });
    await list.setUntil("2026-12-02");
    expect(requests()).toHaveLength(3);
  });

  it("names machines from the machines list, else from the session", async () => {
    const { store: list } = store(() => json(200, { items: [] }));
    await list.load();
    expect(list.machineName({ machineId: "m1", machine: "old" })).toBe("laptop");
    expect(list.machineName({ machineId: "m9", machine: "reported" })).toBe("reported");
    expect(list.projectName("apollo")).toBe("Apollo");
  });
});
