import { observable, reaction, runInAction } from "mobx";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, type FakeHandler } from "@/entities/record/testing/fakeApi";
import { ApiError } from "@/shared/api";
import { SAMPLE } from "../testing/fakes";
import { EMPTY_QUERY, type GraphQuery } from "./query";
import { GraphStore, REFETCH_DEBOUNCE_MS, SEARCH_URL_DEBOUNCE_MS, type GraphStoreOptions } from "./GraphStore";
import { MINE_KINDS } from "./types";

const text = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });

function storeWith(handler: FakeHandler, scope = "", options: Partial<GraphStoreOptions> = {}, query: Partial<GraphQuery> = {}) {
  const { api, requests } = fakeApi(handler);
  const store = new GraphStore(api, { ...EMPTY_QUERY, ...query, scope }, { defaultScope: "me", kinds: MINE_KINDS, ...options });
  return { store, requests };
}

/** Admin-like: another user's scope waits for an explicit confirmation. */
const heldUsers = { defaultScope: "org", needsConfirmation: (scope: string) => scope.startsWith("user:") && scope !== "user:u-self" };

describe("GraphStore", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("loads the graph of the default scope with the node limit", async () => {
    const { store, requests } = storeWith(() => text(SAMPLE));
    expect(store.graph.view).toBe("loading");
    await store.load();
    expect(store.graph.view).toBe("ready");
    expect(store.model?.nodes).toHaveLength(7);
    expect(requests[0]?.query.get("scope")).toBe("me");
    expect(requests[0]?.query.get("limit")).toBe("5000");
    expect(requests[0]?.query.has("kinds")).toBe(false);
  });

  it("reports an empty answer, a truncated one and an error", async () => {
    const empty = storeWith(() => text({ nodes: [], edges: [], truncated: false, stats: { nodes: 0, edges: 0 } })).store;
    await empty.load();
    expect(empty.model?.nodes).toEqual([]);
    const cut = storeWith(() => text({ ...SAMPLE, truncated: true, stats: { ...SAMPLE.stats, total_nodes: 9000 } })).store;
    await cut.load();
    expect(cut.graph.value?.truncated).toBe(true);
    expect(cut.graph.value?.stats.totalNodes).toBe(9000);
    const failed = storeWith(() => apiError(500, "internal")).store;
    await failed.load();
    expect(failed.graph.view).toBe("error");
    expect(failed.graph.error).toBeInstanceOf(ApiError);
    expect(failed.reasonRequired).toBe(false);
  });

  it("refetches server filters after the debounce and cancels the request before", async () => {
    const pending: Array<(response: Response) => void> = [];
    const { store, requests } = storeWith(() => new Promise<Response>((resolve) => pending.push(resolve)));
    void store.load();
    await vi.advanceTimersByTimeAsync(0);
    store.toggleKind("tag");
    store.setSince("2026-11-01");
    expect(requests).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS);
    expect(requests).toHaveLength(2);
    expect(requests[0]?.signal.aborted).toBe(true);
    expect(requests[1]?.query.get("kinds")).toBe(MINE_KINDS.filter((kind) => kind !== "tag").join(","));
    // The start of that day in the browser's time zone, sent as a UTC instant.
    expect(requests[1]?.query.get("since")).toBe(new Date(2026, 10, 1).toISOString());
    pending[1]?.(text(SAMPLE));
    await vi.advanceTimersByTimeAsync(0);
    expect(store.graph.view).toBe("ready");
  });

  it("changes visual filters without a request", async () => {
    const { store, requests } = storeWith(() => text(SAMPLE));
    await store.load();
    store.setSearch("use");
    store.setProject("apollo");
    store.setDepth(7);
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS * 2);
    expect(requests).toHaveLength(1);
    expect(store.query.depth).toBe(3);
    expect(store.matches.map((node) => node.id)).toEqual(["d1", "d0"]);
  });

  it("never unchecks the last kind and sends no kinds when all are checked", () => {
    const { store } = storeWith(() => text(SAMPLE));
    for (const kind of MINE_KINDS.slice(1)) store.toggleKind(kind);
    expect(store.query.kinds).toEqual([MINE_KINDS[0]]);
    store.toggleKind(MINE_KINDS[0] ?? "");
    expect(store.query.kinds).toEqual([MINE_KINDS[0]]);
    for (const kind of MINE_KINDS.slice(1)) store.toggleKind(kind);
    expect(store.query.kinds).toEqual([]);
  });

  it("switches scope, forgets the reason and sends it as a header when given", async () => {
    const { store, requests } = storeWith((request) => request.headers.get("X-Access-Reason-Encoded")
      ? text(SAMPLE) : apiError(400, "access_reason_required"), "org");
    await store.load();
    expect(store.reasonRequired).toBe(true);
    await store.readWithReason("Разбор инцидента 42");
    expect(store.graph.view).toBe("ready");
    expect(decodeURIComponent(requests[1]?.headers.get("X-Access-Reason-Encoded") ?? "")).toBe("Разбор инцидента 42");
    expect(requests[1]?.headers.get("X-Access-Reason")).toBeNull();
    store.setScope("user:u-erin");
    expect(store.reason).toBe("");
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS);
    expect(requests[2]?.query.get("scope")).toBe("user:u-erin");
    expect(requests[2]?.headers.get("X-Access-Reason-Encoded")).toBeNull();
  });

  it("resets the selection when a new answer arrives and focuses by counter", async () => {
    const { store } = storeWith(() => text(SAMPLE));
    await store.load();
    store.focus(1);
    store.focus(1);
    expect(store.selectedNode?.id).toBe("d1");
    expect(store.focusRequest).toEqual({ index: 1, seq: 2 });
    store.select(99);
    expect(store.selected).toBeNull();
    store.focus(2);
    await store.load();
    expect(store.selected).toBeNull();
    expect(store.focusRequest).toBeNull();
  });

  it("cancels the pending refetch on dispose", async () => {
    const { store, requests } = storeWith(() => text(SAMPLE));
    await store.load();
    store.setUntil("2026-12-01");
    store.dispose();
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS * 2);
    expect(requests).toHaveLength(1);
  });

  it("forgets the reason when the URL moves to another scope (back, forward, a link)", async () => {
    const { store, requests } = storeWith((request) => request.headers.get("X-Access-Reason-Encoded")
      ? text(SAMPLE) : apiError(400, "access_reason_required"), "org");
    await store.load();
    await store.readWithReason("Incident review");
    store.syncFrom({ ...store.query, scope: "project:apollo" });
    expect(store.reason).toBe("");
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS);
    expect(requests[2]?.query.get("scope")).toBe("project:apollo");
    expect(requests[2]?.headers.get("X-Access-Reason-Encoded")).toBeNull();
    // The same scope again (a filter change) keeps it.
    await store.readWithReason("Incident review");
    store.syncFrom({ ...store.query, since: "2026-11-01" });
    expect(store.reason).toBe("Incident review");
  });

  it("keeps only the kinds the scope offers, from the start and from the URL", async () => {
    const { store, requests } = storeWith(() => text(SAMPLE), "", {}, { kinds: ["note", "user", "comet"] });
    expect(store.query.kinds).toEqual(["note"]);
    await store.load();
    expect(requests[0]?.query.get("kinds")).toBe("note");
    store.syncFrom({ ...store.query, kinds: ["machine", "decision"] });
    expect(store.query.kinds).toEqual(["decision"]);
    store.syncFrom({ ...store.query, kinds: ["machine"] });
    expect(store.query.kinds).toEqual([]);
  });

  it("holds another user's scope until it is confirmed, also after a URL change", async () => {
    const { store, requests } = storeWith(() => text(SAMPLE), "user:u-erin", heldUsers);
    await store.load();
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS * 2);
    expect(store.held).toBe(true);
    expect(requests).toHaveLength(0);
    // Back to another user: still nothing read.
    store.syncFrom({ ...store.query, scope: "user:u-dave" });
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS * 2);
    expect(requests).toHaveLength(0);
    await store.confirmScope();
    expect(requests).toHaveLength(1);
    expect(requests[0]?.query.get("scope")).toBe("user:u-dave");
    expect(store.held).toBe(false);
    // Forward to the first user: held again, nothing sent until confirmed.
    store.syncFrom({ ...store.query, scope: "user:u-erin" });
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS * 2);
    expect(store.held).toBe(true);
    expect(requests).toHaveLength(1);
  });

  it("reads the organisation, a project and the admin's own id without a confirmation", async () => {
    const { store, requests } = storeWith(() => text(SAMPLE), "user:u-self", heldUsers);
    await store.load();
    expect(store.held).toBe(false);
    store.setScope("project:apollo");
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS);
    store.setScope("");
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS);
    expect(requests.map((request) => request.query.get("scope"))).toEqual(["user:u-self", "project:apollo", "org"]);
  });

  it("never sends an impossible day or an inverted range and says why at the field", async () => {
    const { store, requests } = storeWith(() => text(SAMPLE));
    await store.load();
    store.setSince("2026-02-30");
    expect(store.dateErrors).toEqual({ since: "invalid", until: null });
    store.setSince("2026-12-10");
    store.setUntil("2026-12-01");
    expect(store.dateErrors).toEqual({ since: null, until: "inverted" });
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS * 2);
    expect(requests).toHaveLength(1);
    store.setUntil("2026-12-31");
    await vi.advanceTimersByTimeAsync(REFETCH_DEBOUNCE_MS);
    expect(requests).toHaveLength(2);
    expect(requests[1]?.query.get("until")).toBe(new Date(2026, 11, 31, 23, 59, 59, 999).toISOString());
  });

  it("keeps the visible set while typing in the search and writes the URL once typing pauses", async () => {
    const { store } = storeWith(() => text(SAMPLE));
    await store.load();
    const recomputed = vi.fn();
    const stop = reaction(() => store.visible, recomputed);
    const settled = vi.fn();
    store.setSearch("u", settled);
    store.setSearch("us", settled);
    store.setSearch("use", settled);
    expect(recomputed).not.toHaveBeenCalled();
    store.setDepth(1);
    store.select(1);
    expect(recomputed).toHaveBeenCalledTimes(1);
    stop();
    expect(store.matches.map((node) => node.id)).toEqual(["d1", "d0"]);
    expect(settled).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(SEARCH_URL_DEBOUNCE_MS);
    expect(settled).toHaveBeenCalledTimes(1);
    store.setSearch("usex", settled);
    store.dispose();
    await vi.advanceTimersByTimeAsync(SEARCH_URL_DEBOUNCE_MS);
    expect(settled).toHaveBeenCalledTimes(1);
  });

  it("does nothing on freeze or resume once the worker failed, and remembers whether positions existed", async () => {
    const { store } = storeWith(() => text(SAMPLE));
    await store.load();
    const view = { freeze: vi.fn(), resume: vi.fn(), fit: vi.fn(), toPng: vi.fn() };
    store.attachView(view);
    store.setLayout("running", 40);
    store.setLayout("failed");
    store.toggleFreeze();
    expect(view.freeze).not.toHaveBeenCalled();
    expect(view.resume).not.toHaveBeenCalled();
    expect(store.failedWithPositions).toBe(true);
    await store.load();
    store.setLayout("failed");
    expect(store.failedWithPositions).toBe(false);
  });

  it("clears the project filter with a notice when the focused node is in another project", async () => {
    const { store } = storeWith(() => text(SAMPLE));
    await store.load();
    store.setProject("apollo");
    const borealis = store.model?.nodes.findIndex((node) => node.id === "n2") ?? -1;
    store.focus(borealis);
    expect(store.query.project).toBe("");
    expect(store.notice).toBe("projectCleared");
    expect(store.focusRequest?.index).toBe(borealis);
    store.setProject("apollo");
    expect(store.notice).toBeNull();
    store.focus(1);
    expect(store.query.project).toBe("apollo");
    expect(store.notice).toBeNull();
  });

  it("clears the shown answer the moment the scope changes", async () => {
    const pending: Array<(response: Response) => void> = [];
    const { store, requests } = storeWith((request) => request.query.get("scope") === "user:u-erin"
      ? text(SAMPLE) : new Promise<Response>((resolve) => pending.push(resolve)), "user:u-erin");
    await store.load();
    expect(store.graph.view).toBe("ready");
    store.setScope("project:apollo");
    // No debounce for a scope: the old answer is gone at once and the new one is requested.
    expect(store.graph.value).toBeNull();
    expect(store.graph.view).toBe("loading");
    expect(requests.at(-1)?.query.get("scope")).toBe("project:apollo");
    store.syncFrom({ ...store.query, scope: "" });
    expect(store.graph.value).toBeNull();
    expect(requests.at(-1)?.query.get("scope")).toBe("me");
    expect(requests).toHaveLength(3);
  });

  it("reads a held scope once it stops being held without a user action, and only once", async () => {
    const self = observable.box("");
    const { store, requests } = storeWith(() => text(SAMPLE), "user:u-admin", {
      defaultScope: "org", needsConfirmation: (scope) => scope.startsWith("user:") && scope !== `user:${self.get()}`,
    });
    await store.load();
    expect(requests).toHaveLength(0);
    // The session's principal arrives: the URL's user is the admin themself.
    runInAction(() => self.set("u-admin"));
    await vi.advanceTimersByTimeAsync(0);
    expect(requests).toHaveLength(1);
    expect(store.graph.view).toBe("ready");
    // A confirmation reads once (the release reaction does not repeat it).
    store.setScope("user:u-erin");
    await store.confirmScope();
    expect(requests).toHaveLength(2);
    store.dispose();
  });
});
