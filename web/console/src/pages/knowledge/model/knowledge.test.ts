import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/shared/api";
import { apiError, fakeApi, json } from "@/entities/record/testing/fakeApi";
import { EMPTY_FILTERS, FILTER_DEBOUNCE_MS, KnowledgeStore, filtersFromQuery, queryFromFilters } from "./KnowledgeStore";
import { RecordStore } from "./RecordStore";
import { needsAccessReason } from "@/shared/api";

const PROJECTS = { items: [{ id: "apollo", name: "Apollo" }, { id: "borealis", name: "Borealis" }] };
const note = (id: string, extra: Record<string, unknown> = {}) => ({ id, projectId: "apollo", title: `Note ${id}`, createdBy: "u1", visibility: "project", revision: 1, ...extra });

const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

afterEach(() => {
  vi.useRealTimers();
});

describe("knowledge filters in the URL", () => {
  it("round-trips project, kind, text and scope; the default scope stays out of the URL", () => {
    const filters = { project: "apollo", kind: "decision" as const, text: "queue retry", scope: "all" as const };
    const query = new URLSearchParams(queryFromFilters(filters));
    expect(query.toString()).toBe("project=apollo&kind=decision&q=queue+retry&scope=all");
    expect(filtersFromQuery(query)).toEqual({ valid: true, filters });
    expect(queryFromFilters(EMPTY_FILTERS)).toEqual({});
    expect(filtersFromQuery(new URLSearchParams("scope=weird"))).toEqual({ valid: true, filters: EMPTY_FILTERS });
  });

  it.each(["kind=state", "kind=", "project=", "project=.", "project=..", "project=%2E%2E", "project=%252e%252e", "project=a%2Fb", "project=a/b"])(
    "rejects %s before any request", (search) => {
      expect(filtersFromQuery(new URLSearchParams(search)).valid).toBe(false);
    });
});

describe("KnowledgeStore", () => {
  it("browses the first project's notes by default, a page at a time", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/projects") return json(200, PROJECTS);
      if (request.path === "/v1/projects/apollo/notes") {
        const offset = Number(request.query.get("offset"));
        return json(200, { items: offset === 0 ? Array.from({ length: 50 }, (_, index) => note(`n${index}`)) : [note("last")] });
      }
      return undefined;
    });
    const store = new KnowledgeStore(api, EMPTY_FILTERS);
    await store.load();
    expect(store.query).toMatchObject({ mode: "browse", project: "apollo", kind: "note" });
    expect(store.list.view).toBe("filled");
    expect(store.list.hasMore).toBe(true);
    await store.list.loadMore();
    expect(store.list.items).toHaveLength(51);
    expect(store.list.hasMore).toBe(false);
    const pages = requests.filter((request) => request.path.endsWith("/notes"));
    expect(pages.map((request) => request.query.toString())).toEqual(["limit=50&offset=0", "limit=50&offset=50"]);
  });

  it("is empty (not 'no results') when the project has no records of the kind", async () => {
    const { api } = fakeApi((request) => request.path === "/v1/projects" ? json(200, PROJECTS) : json(200, { items: [] }));
    const store = new KnowledgeStore(api, { ...EMPTY_FILTERS, kind: "attempt" });
    await store.load();
    expect(store.list.view).toBe("empty");
    expect(store.query.mode).toBe("browse");
  });

  it("cancels the previous load when a filter changes", async () => {
    // The apollo answer never comes; the fake rejects it with AbortError once its signal aborts, like fetch.
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/projects") return json(200, PROJECTS);
      if (request.path === "/v1/projects/apollo/notes") return new Promise<Response>(() => undefined);
      return json(200, { items: [note("b1", { projectId: "borealis" })] });
    });
    const store = new KnowledgeStore(api, EMPTY_FILTERS);
    await store.projects.load();
    const first = store.list.load();
    const second = store.setProject("borealis");
    await Promise.all([first, second]);
    const apollo = requests.filter((request) => request.path === "/v1/projects/apollo/notes");
    expect(apollo).toHaveLength(1);
    expect(apollo[0]?.signal.aborted).toBe(true);
    expect(store.list.view).toBe("filled");
    expect(store.list.items.map((row) => row.id)).toEqual(["b1"]);
  });

  it("searches after the debounce, keeps the server's order and reports no tier when the server gives none", async () => {
    vi.useFakeTimers();
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/projects") return json(200, PROJECTS);
      if (request.path === "/v1/search") {
        return json(200, { items: [
          { id: "d2", projectId: "apollo", kind: "decision", title: "B", snippet: "b", score: 1, tier: "" },
          { id: "n1", projectId: "apollo", kind: "note", title: "A", snippet: "a", score: 2, tier: "" },
        ] });
      }
      return json(200, { items: [] });
    });
    const store = new KnowledgeStore(api, EMPTY_FILTERS);
    await store.load();
    store.setText("q");
    store.setText("queue");
    await vi.advanceTimersByTimeAsync(FILTER_DEBOUNCE_MS + 10);
    await vi.waitFor(() => expect(store.list.view).toBe("filled"));
    const searches = requests.filter((request) => request.path === "/v1/search");
    expect(searches).toHaveLength(1);
    expect(searches[0]?.query.get("q")).toBe("queue");
    expect(searches[0]?.query.has("projectId")).toBe(false);
    expect(store.list.items.map((row) => row.id)).toEqual(["d2", "n1"]);
    expect(store.list.items.every((row) => row.tier === "")).toBe(true);
    expect(store.list.hasMore).toBe(false);
    store.dispose();
  });

  it("shows an error state when the search fails", async () => {
    const { api } = fakeApi((request) => request.path === "/v1/projects" ? json(200, PROJECTS) : apiError(500, "internal"));
    const store = new KnowledgeStore(api, { ...EMPTY_FILTERS, text: "x" });
    await store.load();
    expect(store.list.view).toBe("error");
    expect(store.list.error).toBeInstanceOf(ApiError);
  });
});

describe("RecordStore", () => {
  const record = note("n1", { createdBy: "u1", visibility: "private", revision: 4 });

  it("loads the record, then its relations in both directions", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/notes/n1") return json(200, record);
      if (request.path === "/v1/relations") {
        return json(200, { items: request.query.get("source") ? [{ id: 1, fromKind: "note", fromId: "n1", toKind: "decision", toId: "d1", relation: "relates_to", status: "pending" }] : [] });
      }
      return undefined;
    });
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    expect(store.record.value?.visibility).toBe("private");
    expect(store.relations.value?.outgoing).toHaveLength(1);
    expect(store.relations.value?.incoming).toHaveLength(0);
    const relationQueries = requests.filter((request) => request.path === "/v1/relations").map((request) => request.query.toString()).sort();
    expect(relationQueries).toEqual(["project=apollo&source=n1&limit=200", "project=apollo&target=n1&limit=200"]);
  });

  it("shares with the record's revision and shows the stored answer in place", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/notes/n1") return json(200, record);
      if (request.path === "/v1/relations") return json(200, { items: [] });
      if (request.path === "/v1/records/note/n1/share") return json(200, { ...record, visibility: "project", revision: 5, changed: true });
      return undefined;
    });
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    expect(await store.share("project")).toBe(true);
    expect(store.record.value).toMatchObject({ visibility: "project", revision: 5 });
    expect(requests.find((request) => request.method === "POST")?.body).toEqual({ visibility: "project", revision: 4 });
    expect(requests.filter((request) => request.path === "/v1/notes/n1")).toHaveLength(1);
  });

  it.each([[403, "forbidden"], [409, "conflict"]])("keeps the record and shows the mapped error on %i", async (status, code) => {
    const { api } = fakeApi((request) => {
      if (request.path === "/v1/notes/n1") return json(200, record);
      if (request.path === "/v1/relations") return json(200, { items: [] });
      return apiError(status, code);
    });
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    expect(await store.share("org")).toBe(false);
    expect(store.record.value?.visibility).toBe("private");
    expect(store.shareError).toBeInstanceOf(ApiError);
    expect((store.shareError as ApiError).status).toBe(status);
    expect(store.sharing).toBe(false);
  });

  it("asks for a reason when the server requires one, then sends it encoded (and only encoded)", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/notes/n1") {
        return request.headers.get("X-Access-Reason-Encoded") ? json(200, { ...record, createdBy: "u9" }) : apiError(400, "access_reason_required");
      }
      if (request.path === "/v1/relations") return json(200, { items: [] });
      return undefined;
    });
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    expect(store.reasonRequired).toBe(true);
    expect(needsAccessReason(store.record.error)).toBe(true);
    await store.readWithReason("support request 17");
    expect(store.record.view).toBe("ready");
    expect(store.reasonRequired).toBe(false);
    const reads = requests.filter((request) => request.path === "/v1/notes/n1");
    expect(reads.map((request) => request.headers.get("X-Access-Reason-Encoded"))).toEqual([null, "support%20request%2017"]);
    expect(requests.every((request) => request.headers.get("X-Access-Reason") === null)).toBe(true);
    expect(requests.filter((request) => request.path === "/v1/relations").every((request) => request.headers.get("X-Access-Reason-Encoded") === "support%20request%2017")).toBe(true);
  });

  it("shows a refused read (404) as an error, not as a reason prompt", async () => {
    const { api } = fakeApi(() => apiError(404, "not_found"));
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    expect(store.record.view).toBe("error");
    expect(store.reasonRequired).toBe(false);
    await settle();
  });
});

describe("KnowledgeStore scope", () => {
  const server = () => fakeApi((request) => request.path === "/v1/projects" ? json(200, PROJECTS) : json(200, { items: [note("n1")] }));

  it("asks an admin's browse for createdBy=me by default and for everything in scope all, with the audit notice", async () => {
    const { api, requests } = server();
    const store = new KnowledgeStore(api, EMPTY_FILTERS, { readsOthersPrivate: true });
    await store.load();
    expect(store.readsAudited).toBe(false);
    await store.setScope("all");
    expect(store.list.view).toBe("filled");
    expect(store.readsAudited).toBe(true);
    const lists = requests.filter((request) => request.path.endsWith("/notes"));
    expect(lists.map((request) => request.query.get("createdBy"))).toEqual(["me", null]);
  });

  it("says an admin's search is audited even in scope mine (the console omits createdBy)", async () => {
    const { api } = server();
    const store = new KnowledgeStore(api, { ...EMPTY_FILTERS, text: "x" }, { readsOthersPrivate: true });
    expect(store.readsAudited).toBe(true);
    expect(store.query.mine).toBe(false);
    await store.setScope("all");
    expect(store.filters.scope).toBe("mine");
  });

  it("keeps a browse-only scope from history without sending a second audited search", async () => {
    const { api, requests } = fakeApi((request) => request.path === "/v1/projects" ? json(200, PROJECTS) : json(200, { items: [] }));
    const store = new KnowledgeStore(api, { ...EMPTY_FILTERS, text: "queue" }, { readsOthersPrivate: true });
    await store.load();
    await store.syncFrom({ ...store.filters, scope: "all" });
    expect(requests.map(({ path }) => path)).toEqual(["/v1/projects", "/v1/search"]);
    expect(store.filters.scope).toBe("all");
  });

  it("waits for the project directory and searches once with the latest project and text", async () => {
    vi.useFakeTimers();
    let answer!: (response: Response) => void;
    const directory = new Promise<Response>((resolve) => { answer = resolve; });
    const { api, requests } = fakeApi((request) => request.path === "/v1/projects" ? directory : json(200, { items: [] }));
    const store = new KnowledgeStore(api, EMPTY_FILTERS, { readsOthersPrivate: true });
    const load = store.load();
    store.setText("queue");
    await store.setProject("borealis");
    await vi.advanceTimersByTimeAsync(FILTER_DEBOUNCE_MS);
    expect(requests.map(({ path }) => path)).toEqual(["/v1/projects"]);
    answer(json(200, PROJECTS));
    await load;
    expect(requests.map(({ path }) => path)).toEqual(["/v1/projects", "/v1/search"]);
    expect(requests[1]?.query.get("projectId")).toBe("borealis");
    expect(requests[1]?.query.get("q")).toBe("queue");
  });

  it("never sends createdBy or an audit notice for a member (the API gives them only what they may read)", async () => {
    const { api, requests } = server();
    const store = new KnowledgeStore(api, { ...EMPTY_FILTERS, scope: "mine" });
    await store.load();
    expect(store.readsAudited).toBe(false);
    expect(requests.find((request) => request.path.endsWith("/notes"))?.query.has("createdBy")).toBe(false);
  });

  it("treats a short page as the end of the list", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/projects") return json(200, PROJECTS);
      const offset = Number(request.query.get("offset"));
      const size = offset < 100 ? 50 : 7;
      return json(200, { items: Array.from({ length: size }, (_, index) => note(`n${offset + index}`)) });
    });
    const store = new KnowledgeStore(api, EMPTY_FILTERS);
    await store.load();
    await store.list.loadMore();
    expect(store.list.hasMore).toBe(true);
    await store.list.loadMore();
    expect(store.list.items).toHaveLength(107);
    expect(store.list.hasMore).toBe(false);
    expect(requests.filter((request) => request.path.endsWith("/notes"))).toHaveLength(3);
  });
});

describe("RecordStore reason and relation states", () => {
  const record = note("n1", { createdBy: "u9", visibility: "private" });

  it.each([["Разбор инцидента 42"], ["事故复盘 第四十二号"], ["support 🚑 request"], ["100% needed, a+b=c"]])(
    "sends the reason %s percent-encoded without throwing", async (reason) => {
      const { api, requests } = fakeApi((request) => {
        if (request.path === "/v1/notes/n1") return request.headers.get("X-Access-Reason-Encoded") ? json(200, record) : apiError(400, "access_reason_required");
        if (request.path === "/v1/relations") return json(200, { items: [] });
        return undefined;
      });
      const store = new RecordStore(api, "note", "n1");
      await store.load();
      await store.readWithReason(reason);
      expect(store.record.view).toBe("ready");
      const sent = requests.filter((request) => request.path === "/v1/notes/n1")[1]?.headers.get("X-Access-Reason-Encoded") ?? "";
      expect(/^[\x20-\x7e]+$/.test(sent)).toBe(true);
      expect(decodeURIComponent(sent)).toBe(reason);
    });

  it("keeps the reason dialog with the mapped error when the read with a reason fails, and leaves it on a refusal", async () => {
    let answer: () => Response = () => apiError(400, "access_reason_required");
    const { api } = fakeApi((request) => {
      if (request.path === "/v1/notes/n1") {
        if (!request.headers.get("X-Access-Reason-Encoded")) return apiError(400, "access_reason_required");
        return answer();
      }
      return json(200, { items: [] });
    });
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    answer = () => { throw new TypeError("Failed to fetch"); };
    await store.readWithReason("a long enough reason");
    expect(store.reasonRequired).toBe(true);
    expect(store.reasonError).not.toBeNull();
    answer = () => apiError(404, "not_found");
    await store.readWithReason("a long enough reason");
    expect(store.reasonRequired).toBe(false);
    expect(store.record.view).toBe("error");
  });

  it.each([[403], [404]])("shows relations refused with %i as unavailable, not as an error", async (status) => {
    const { api } = fakeApi((request) => request.path === "/v1/notes/n1" ? json(200, record) : apiError(status, "forbidden"));
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    expect(store.relationsUnavailable).toBe(true);
  });

  it("keeps a relations failure other than 403/404 an error", async () => {
    const { api } = fakeApi((request) => request.path === "/v1/notes/n1" ? json(200, record) : apiError(500, "internal"));
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    expect(store.relations.view).toBe("error");
    expect(store.relationsUnavailable).toBe(false);
  });

  it("clears a share error when the record is loaded again", async () => {
    const { api } = fakeApi((request) => {
      if (request.path === "/v1/notes/n1") return json(200, record);
      if (request.path === "/v1/relations") return json(200, { items: [] });
      return apiError(409, "conflict");
    });
    const store = new RecordStore(api, "note", "n1");
    await store.load();
    await store.share("project");
    expect(store.shareError).not.toBeNull();
    await store.load();
    expect(store.shareError).toBeNull();
  });
});
