import { afterEach, describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json, type FakeHandler } from "@/entities/record/testing/fakeApi";
import { DEFAULT_FILTERS, FILTER_DEBOUNCE_MS, TakeawaysStore, filtersFromQuery, queryFromFilters, type TakeawayFilters } from "./TakeawaysStore";

const projects = () => json(200, { items: [{ id: "apollo", name: "Apollo" }] });
const takeaway = (id: string, status: string, extra: Record<string, unknown> = {}) => ({
  id, projectId: "apollo", status, polarity: "positive", category: "tooling", scope: "project", trigger: `when ${id}`,
  recommendation: `do ${id}`, updatedAt: "2026-12-10T10:00:00Z", createdAt: "2026-12-09T10:00:00Z", createdBy: "u-me", ...extra,
});

/** A server holding takeaways by state; actions answer from `onAction` when given. */
function server(rows: Record<string, ReturnType<typeof takeaway>[]>, onAction?: FakeHandler) {
  return fakeApi((request) => {
    if (request.path === "/v1/projects") return projects();
    if (request.method === "GET" && request.path === "/v1/takeaways") return json(200, { items: rows[request.query.get("status") ?? ""] ?? [] });
    return onAction?.(request);
  });
}

function store(handler: ReturnType<typeof server>, filters: Partial<TakeawayFilters> = {}) {
  return new TakeawaysStore(handler.api, { ...DEFAULT_FILTERS, ...filters });
}

afterEach(() => vi.useRealTimers());

describe("takeaway filters in the URL", () => {
  it("round-trips the tab, project and text and leaves defaults out", () => {
    const filters = { status: "accepted", project: "apollo", text: "cache" } as const;
    const parsed = filtersFromQuery(new URLSearchParams(queryFromFilters(filters)));
    expect(parsed).toEqual({ valid: true, filters });
    expect(queryFromFilters(DEFAULT_FILTERS)).toEqual({});
  });

  it("refuses an unknown tab and an unsafe project", () => {
    expect(filtersFromQuery(new URLSearchParams("tab=open")).valid).toBe(false);
    expect(filtersFromQuery(new URLSearchParams("project=..%2Fx")).valid).toBe(false);
  });
});

describe("TakeawaysStore", () => {
  it("reads only the caller's own takeaways (createdBy=me) of the shown tab", async () => {
    const fake = server({ proposed: [takeaway("t1", "proposed")] });
    const page = store(fake, { project: "apollo", text: " cache " });
    await page.load();
    const list = fake.requests.filter((request) => request.path === "/v1/takeaways");
    expect(list).toHaveLength(1);
    expect(list[0]?.query.get("createdBy")).toBe("me");
    expect(list[0]?.query.get("status")).toBe("proposed");
    expect(list[0]?.query.get("project")).toBe("apollo");
    expect(list[0]?.query.get("query")).toBe("cache");
    expect(page.list.view).toBe("filled");
  });

  it("shows loading, empty and error, and recovers on retry", async () => {
    let fail = true;
    const fake = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      return fail ? apiError(500, "internal") : json(200, { items: [] });
    });
    const page = new TakeawaysStore(fake.api, DEFAULT_FILTERS);
    const loading = page.load();
    expect(page.list.view).toBe("loading");
    await loading;
    expect(page.list.view).toBe("error");
    fail = false;
    await page.list.reload();
    expect(page.list.view).toBe("empty");
  });

  it("reads a tab once per filters; a filter change cancels the read of a tab left meanwhile", async () => {
    const fake = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      if (request.query.get("status") === "accepted") return new Promise<Response>(() => undefined);
      return json(200, { items: [takeaway("t1", "proposed")] });
    });
    const page = new TakeawaysStore(fake.api, DEFAULT_FILTERS);
    await page.load();
    const pending = page.setStatus("accepted");
    const accepted = fake.requests.at(-1);
    await page.setStatus("proposed");
    expect(fake.requests.filter((request) => request.query.get("status") === "proposed")).toHaveLength(1);
    await page.setProject("apollo");
    expect(accepted?.signal.aborted).toBe(true);
    await expect(pending).resolves.toBeUndefined();
    const reads = fake.requests.filter((request) => request.query.get("status") === "proposed");
    expect(reads).toHaveLength(2);
    expect(reads[1]?.query.get("project")).toBe("apollo");
    expect(page.list.view).toBe("filled");
  });

  it("counts a tab as read only after a successful read: a failed tab is read again and gets no moved row", async () => {
    let failAccepted = true;
    const fake = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      if (request.path === "/v1/takeaways/t1/status") return json(200, takeaway("t1", "accepted"));
      if (request.query.get("status") === "accepted") return failAccepted ? apiError(500, "internal") : json(200, { items: [takeaway("t0", "accepted")] });
      return json(200, { items: [takeaway("t1", "proposed")] });
    });
    const page = new TakeawaysStore(fake.api, DEFAULT_FILTERS);
    await page.load();
    await page.setStatus("accepted");
    expect(page.list.view).toBe("error");
    await page.setStatus("proposed");
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await page.change(row, "accept");
    expect(page.lists.accepted.items).toEqual([]);
    failAccepted = false;
    await page.setStatus("accepted");
    expect(fake.requests.filter((request) => request.query.get("status") === "accepted")).toHaveLength(2);
    expect(page.list.items.map((item) => item.id)).toEqual(["t0"]);
  });

  it("debounces the text filter and cancels the earlier read", async () => {
    vi.useFakeTimers();
    const fake = server({ proposed: [] });
    const page = store(fake);
    await page.load();
    page.setText("ca");
    page.setText("cache");
    expect(fake.requests.filter((request) => request.path === "/v1/takeaways")).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(FILTER_DEBOUNCE_MS);
    const reads = fake.requests.filter((request) => request.path === "/v1/takeaways");
    expect(reads.map((request) => request.query.get("query"))).toEqual([null, "cache"]);
  });

  it("pages by offset", async () => {
    const first = Array.from({ length: 50 }, (_, index) => takeaway(`t${index}`, "proposed"));
    const fake = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      return json(200, { items: request.query.get("offset") === "50" ? [takeaway("t50", "proposed")] : first });
    });
    const page = new TakeawaysStore(fake.api, DEFAULT_FILTERS);
    await page.load();
    expect(page.list.hasMore).toBe(true);
    await page.list.loadMore();
    expect(page.list.items).toHaveLength(51);
    expect(fake.requests.at(-1)?.query.get("offset")).toBe("50");
  });

  it("accepts: the row moves to the top of a loaded Accepted tab, with the version it was read at", async () => {
    const fake = server({ proposed: [takeaway("t1", "proposed")], accepted: [takeaway("t0", "accepted")] }, (request) =>
      request.path === "/v1/takeaways/t1/status" ? json(200, takeaway("t1", "accepted", { updatedAt: "2026-12-11T10:00:00Z" })) : undefined);
    const page = store(fake);
    await page.load();
    await page.setStatus("accepted");
    await page.setStatus("proposed");
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await expect(page.change(row, "accept")).resolves.toBe("left");
    expect(fake.requests.at(-1)?.body).toEqual({ status: "accepted", expectedUpdatedAt: "2026-12-10T10:00:00Z" });
    expect(page.lists.proposed.items).toEqual([]);
    expect(page.lists.accepted.items.map((item) => item.id)).toEqual(["t1", "t0"]);
    expect(page.event).toEqual({ kind: "moved", status: "accepted", changedElsewhere: false });
  });

  it("rejects with a reason and retires; a tab not read yet reads the row when opened", async () => {
    const rows = { proposed: [takeaway("t1", "proposed")], accepted: [takeaway("t2", "accepted")], rejected: [] as ReturnType<typeof takeaway>[] };
    const fake = server(rows, (request) => {
      if (request.path === "/v1/takeaways/t1/status") return json(200, takeaway("t1", "rejected"));
      if (request.path === "/v1/takeaways/t2/status") return json(200, takeaway("t2", "retired"));
      return undefined;
    });
    const page = store(fake);
    await page.load();
    const proposed = page.list.items[0];
    if (!proposed) throw new Error("no row");
    await page.change(proposed, "reject", "  duplicate  ");
    expect(fake.requests.at(-1)?.body).toMatchObject({ status: "rejected", reason: "duplicate" });
    expect(page.lists.rejected.status).toBe("idle");
    await page.setStatus("accepted");
    const accepted = page.list.items[0];
    if (!accepted) throw new Error("no row");
    await expect(page.change(accepted, "retire")).resolves.toBe("left");
    expect(fake.requests.at(-1)?.body).toMatchObject({ status: "retired" });
  });

  it("on 409 takeaway_stale reads the takeaway again and shows it as stored (moving it if its state changed)", async () => {
    let stored = takeaway("t1", "proposed", { recommendation: "edited elsewhere", updatedAt: "2026-12-11T00:00:00Z" });
    const fake = server({ proposed: [takeaway("t1", "proposed"), takeaway("t2", "proposed")] }, (request) => {
      if (request.method === "POST") return apiError(409, "takeaway_stale");
      if (request.path === "/v1/takeaways/t1" || request.path === "/v1/takeaways/t2") return json(200, stored);
      return undefined;
    });
    const page = store(fake);
    await page.load();
    const [first, second] = page.list.items;
    if (!first || !second) throw new Error("no rows");
    await expect(page.change(first, "accept")).resolves.toBe("stayed");
    expect(page.list.items[0]?.recommendation).toBe("edited elsewhere");
    expect(page.notices.t1).toEqual({ kind: "changed" });
    stored = takeaway("t2", "accepted");
    await expect(page.change(second, "reject")).resolves.toBe("left");
    expect(page.event).toEqual({ kind: "moved", status: "accepted", changedElsewhere: true });
  });

  it("keeps a 403 and a 400 on the row and removes a row that is gone (404)", async () => {
    const fake = server({ proposed: [takeaway("t1", "proposed"), takeaway("t2", "proposed"), takeaway("t3", "proposed")] }, (request) => {
      if (request.path === "/v1/takeaways/t1/status") return apiError(403, "forbidden");
      if (request.path === "/v1/takeaways/t2/status") return apiError(400, "invalid_request", "reason is too long");
      if (request.path === "/v1/takeaways/t3/status") return apiError(404, "not_found");
      return undefined;
    });
    const page = store(fake);
    await page.load();
    const [t1, t2, t3] = page.list.items;
    if (!t1 || !t2 || !t3) throw new Error("no rows");
    await page.change(t1, "accept");
    await page.change(t2, "reject", "x");
    expect(page.notices.t1).toMatchObject({ kind: "error" });
    expect(page.notices.t2).toMatchObject({ kind: "error" });
    await expect(page.change(t3, "accept")).resolves.toBe("left");
    expect(page.list.items.map((item) => item.id)).toEqual(["t1", "t2"]);
    expect(page.event).toEqual({ kind: "gone" });
  });

  it("votes once: the answer replaces the counts; a second vote says it was already counted", async () => {
    let voted = false;
    const fake = server({ proposed: [takeaway("t1", "proposed")] }, (request) => {
      if (request.path !== "/v1/takeaways/t1/feedback") return undefined;
      if (voted) return apiError(409, "already_voted");
      voted = true;
      return json(200, takeaway("t1", "proposed", { helpful: { up: 1, down: 0 } }));
    });
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await page.vote(row, true);
    expect(fake.requests.at(-1)?.body).toEqual({ helpful: true });
    expect(page.list.items[0]?.helpfulUp).toBe(1);
    const updated = page.list.items[0];
    if (!updated) throw new Error("no row");
    await page.vote(updated, false);
    expect(page.notices.t1).toEqual({ kind: "voted" });
  });

  it("ignores a second action on a row while one is in flight", async () => {
    let release: (() => void) | undefined;
    const fake = server({ proposed: [takeaway("t1", "proposed")] }, (request) =>
      request.method === "POST" ? new Promise((resolve) => { release = () => resolve(json(200, takeaway("t1", "accepted"))); }) : undefined);
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    const first = page.change(row, "accept");
    await expect(page.change(row, "reject")).resolves.toBe("stayed");
    expect(page.busy.t1).toBe(true);
    release?.();
    await first;
    expect(fake.requests.filter((request) => request.method === "POST")).toHaveLength(1);
  });
});
