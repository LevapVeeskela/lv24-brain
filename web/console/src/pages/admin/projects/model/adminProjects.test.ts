import { describe, expect, it } from "vitest";
import { PAGE_SIZE } from "@/shared/config";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { AdminProjectsStore } from "./AdminProjectsStore";
import { projectFiltersFromQuery } from "./filters";

const projects = (count: number, from = 0) => Array.from({ length: count }, (_, index) => ({ id: `p${from + index}`, name: `P ${from + index}`, restricted: (from + index) % 2 === 0 }));

describe("project filters", () => {
  it("drops an unknown access value from the address", () => {
    expect(projectFiltersFromQuery(new URLSearchParams("access=secret&q=x"))).toEqual({ q: "x", access: "" });
  });
});

describe("AdminProjectsStore", () => {
  it("pages on the server with q and total", async () => {
    const { api, requests } = fakeApi((request) => {
      const offset = Number(request.query.get("offset") ?? 0);
      return json(200, { items: offset === 0 ? projects(PAGE_SIZE) : projects(3, PAGE_SIZE), total: PAGE_SIZE + 3 });
    });
    const store = new AdminProjectsStore(api, { q: "p", access: "" });
    await store.load();
    expect(Object.fromEntries(requests[0]?.query ?? [])).toEqual({ q: "p", limit: String(PAGE_SIZE) });
    expect(store.total).toBe(PAGE_SIZE + 3);
    await store.list.loadMore();
    expect(store.list.items).toHaveLength(PAGE_SIZE + 3);
    expect(store.list.hasMore).toBe(false);
    store.dispose();
  });

  it("sends the access filter to the server with q and paging, and keeps its total", async () => {
    const { api, requests } = fakeApi((request) => {
      const offset = Number(request.query.get("offset") ?? 0);
      return json(200, { items: offset === 0 ? projects(PAGE_SIZE) : projects(2, PAGE_SIZE), total: PAGE_SIZE + 2 });
    });
    const store = new AdminProjectsStore(api, { q: " ap ", access: "restricted" });
    await store.load();
    expect(Object.fromEntries(requests[0]?.query ?? [])).toEqual({ q: "ap", access: "restricted", limit: String(PAGE_SIZE) });
    expect(store.total).toBe(PAGE_SIZE + 2);
    expect(store.list.hasMore).toBe(true);
    await store.list.loadMore();
    expect(Object.fromEntries(requests[1]?.query ?? [])).toEqual({ q: "ap", access: "restricted", limit: String(PAGE_SIZE), offset: String(PAGE_SIZE) });
    expect(store.list.items).toHaveLength(PAGE_SIZE + 2);
    expect(store.list.hasMore).toBe(false);
    store.dispose();
  });

  it("sends no access parameter without the filter", async () => {
    const { api, requests } = fakeApi(() => json(200, { items: projects(2), total: 2 }));
    const store = new AdminProjectsStore(api, { q: "", access: "" });
    await store.load();
    expect(requests[0]?.query.has("access")).toBe(false);
    store.dispose();
  });
});
