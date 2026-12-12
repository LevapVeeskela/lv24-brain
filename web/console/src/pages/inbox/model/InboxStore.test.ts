import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json, type FakeHandler } from "@/entities/record/testing/fakeApi";
import { DEFAULT_FILTERS, InboxStore, filtersFromQuery, queryFromFilters, type InboxFilters } from "./InboxStore";

const projects = () => json(200, { items: [{ id: "apollo", name: "Apollo" }, { id: "borealis", name: "Borealis" }] });
const proposal = (id: string, extra: Record<string, unknown> = {}) => ({
  id, projectId: "apollo", kind: "note", rule: "issue_closed", confidence: 0.7, title: `Proposal ${id}`, body: "text", status: "pending", ...extra,
});

function server(items: ReturnType<typeof proposal>[], onAction?: FakeHandler) {
  return fakeApi((request) => {
    if (request.path === "/v1/projects") return projects();
    if (request.method === "GET" && request.path === "/v1/proposals") return json(200, { items });
    return onAction?.(request);
  });
}

const store = (fake: ReturnType<typeof server>, filters: Partial<InboxFilters> = {}) => new InboxStore(fake.api, { ...DEFAULT_FILTERS, ...filters });

/** The promotion route answering a new record. */
const promotes: FakeHandler = (request) => request.path.endsWith("/promotion")
  ? json(201, { proposal: proposal("p1", { status: "promoted", promotedRecordId: "note_9" }), record: { kind: "note", id: "note_9", projectId: "apollo", reviewed: true }, already: false })
  : undefined;

describe("inbox filters in the URL", () => {
  it("round-trips project and state and refuses unknown values", () => {
    const filters = { project: "borealis", state: "all" } as const;
    expect(filtersFromQuery(new URLSearchParams(queryFromFilters(filters)))).toEqual({ valid: true, filters });
    expect(queryFromFilters(DEFAULT_FILTERS)).toEqual({});
    expect(filtersFromQuery(new URLSearchParams("state=open")).valid).toBe(false);
    expect(filtersFromQuery(new URLSearchParams("project=a%2Fb")).valid).toBe(false);
  });
});

describe("InboxStore", () => {
  it("reads the caller's own waiting proposals (user=me) of the first project when none is named", async () => {
    const fake = server([proposal("p1")]);
    const page = store(fake);
    await page.load();
    const list = fake.requests.find((request) => request.path === "/v1/proposals");
    expect(list?.query.get("user")).toBe("me");
    expect(list?.query.get("project")).toBe("apollo");
    expect(list?.query.get("status")).toBe("pending,stale");
    expect(page.list.view).toBe("filled");
  });

  it("asks for no state on All, and shows loading, error and empty", async () => {
    let fail = true;
    const fake = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      return fail ? apiError(500, "internal") : json(200, { items: [] });
    });
    const page = new InboxStore(fake.api, { project: "borealis", state: "all" });
    const loading = page.load();
    expect(page.list.view).toBe("loading");
    await loading;
    expect(page.list.view).toBe("error");
    fail = false;
    await page.list.reload();
    expect(page.list.view).toBe("empty");
    expect(fake.requests.at(-1)?.query.has("status")).toBe(false);
    expect(fake.requests.at(-1)?.query.get("project")).toBe("borealis");
  });

  it("cancels the read of a project left before it answered", async () => {
    const fake = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      if (request.query.get("project") === "apollo") return new Promise<Response>(() => undefined);
      return json(200, { items: [proposal("p2", { projectId: "borealis" })] });
    });
    const page = new InboxStore(fake.api, DEFAULT_FILTERS);
    const first = page.load();
    await new Promise((resolve) => setTimeout(resolve, 0));
    const apollo = fake.requests.find((request) => request.query.get("project") === "apollo");
    await page.setProject("borealis");
    expect(apollo?.signal.aborted).toBe(true);
    await first;
    expect(page.list.items.map((item) => item.id)).toEqual(["p2"]);
  });

  it("pages by offset", async () => {
    const full = Array.from({ length: 50 }, (_, index) => proposal(`p${index}`));
    const fake = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      return json(200, { items: request.query.get("offset") === "50" ? [proposal("p50")] : full });
    });
    const page = new InboxStore(fake.api, DEFAULT_FILTERS);
    await page.load();
    await page.list.loadMore();
    expect(page.list.items).toHaveLength(51);
    expect(fake.requests.at(-1)?.query.get("offset")).toBe("50");
  });

  it("promotes in one call: the row leaves the waiting list and the page names the new record", async () => {
    const fake = server([proposal("p1"), proposal("p2")], promotes);
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await expect(page.promote(row, { visibility: "project" })).resolves.toBe("left");
    expect(page.list.items.map((item) => item.id)).toEqual(["p2"]);
    expect(page.event).toEqual({ kind: "promoted", record: { kind: "note", id: "note_9", projectId: "apollo", reviewed: true }, title: "Proposal p1", already: false, recordMissing: false, memory: false });
    const posts = fake.requests.filter((request) => request.method === "POST");
    expect(posts.map((request) => request.path)).toEqual(["/v1/proposals/p1/promotion"]);
    expect(posts[0]?.body).toEqual({ projectId: "apollo", visibility: "project" });
  });

  it("sends one request on a double click", async () => {
    const fake = server([proposal("p1")], promotes);
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    const [first, second] = await Promise.all([page.promote(row), page.promote(row)]);
    expect([first, second]).toEqual(["left", "stayed"]);
    expect(fake.requests.filter((request) => request.method === "POST")).toHaveLength(1);
  });

  it("keeps a promoted row in place on All, showing its new state", async () => {
    const fake = server([proposal("p1")], promotes);
    const page = store(fake, { state: "all" });
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await expect(page.promote(row)).resolves.toBe("stayed");
    expect(page.list.items[0]?.status).toBe("promoted");
  });

  it("treats an earlier promotion as success with the existing record", async () => {
    const fake = server([proposal("p1")], () => json(200, {
      proposal: proposal("p1", { status: "promoted" }), record: { kind: "decision", id: "decision_1", projectId: "apollo" }, already: true,
    }));
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await expect(page.promote(row)).resolves.toBe("left");
    expect(page.event).toMatchObject({ kind: "promoted", already: true, record: { id: "decision_1" } });
  });

  it("keeps each refusal on the row with the choices it was sent with", async () => {
    const codes: Record<string, [number, string]> = {
      p1: [409, "proposal_claimed"], p2: [409, "proposal_stale"], p3: [409, "duplicate_record"],
      p4: [409, "proposal_imported_elsewhere"], p5: [422, "proposal_kind_unsupported"], p6: [409, "proposal_changed"],
    };
    const fake = server(Object.keys(codes).map((id) => proposal(id)), (request) => {
      const id = request.path.split("/")[3] ?? "";
      const code = codes[id];
      return code ? apiError(code[0], code[1], `server says ${code[1]}`) : undefined;
    });
    const page = store(fake);
    await page.load();
    for (const row of [...page.list.items]) await page.promote(row, { visibility: "private" });
    expect(Object.fromEntries(Object.entries(page.notices).map(([id, notice]) => [id, notice.kind === "refused" ? notice.refusal.reason : notice.kind])))
      .toEqual({ p1: "claimed", p2: "stale", p3: "duplicate", p4: "importedElsewhere", p5: "unsupported", p6: "changed" });
    expect(page.notices.p2).toEqual({ kind: "refused", refusal: { reason: "stale", message: "server says proposal_stale" }, options: { visibility: "private" } });
    expect(page.list.items).toHaveLength(6);
  });

  it("promotes a stale proposal with force and a duplicate with allowDuplicate after the second confirmation", async () => {
    const fake = server([proposal("p1"), proposal("p2")], (request) => {
      const body = request.body as Record<string, unknown>;
      if (request.path === "/v1/proposals/p1/promotion" && !body.force) return apiError(409, "proposal_stale", "issue reopened");
      if (request.path === "/v1/proposals/p2/promotion" && !body.allowDuplicate) return apiError(409, "duplicate_record", "note_7 says the same");
      return promotes({ ...request, path: "/v1/proposals/x/promotion" });
    });
    const page = store(fake, { state: "all" });
    await page.load();
    const [p1, p2] = page.list.items;
    if (!p1 || !p2) throw new Error("no rows");
    await page.promote(p1, { visibility: "private" });
    await page.promote(p2);
    await page.promote(p1, { visibility: "private", force: true });
    await page.promote(p2, { allowDuplicate: true });
    const bodies = fake.requests.filter((request) => request.method === "POST").map((request) => request.body);
    expect(bodies).toEqual([
      { projectId: "apollo", visibility: "private" }, { projectId: "apollo" },
      { projectId: "apollo", visibility: "private", force: true }, { projectId: "apollo", allowDuplicate: true },
    ]);
    expect(page.notices).toEqual({});
  });

  it("re-reads a proposal dismissed meanwhile: it leaves the waiting list", async () => {
    const fake = server([proposal("p1")], (request) => {
      if (request.path.endsWith("/promotion")) return apiError(409, "proposal_dismissed", "dismissed");
      if (request.path === "/v1/proposals/p1") return json(200, proposal("p1", { status: "dismissed" }));
      return undefined;
    });
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await expect(page.promote(row)).resolves.toBe("left");
    expect(page.event).toEqual({ kind: "dismissed", title: "Proposal p1" });
    expect(fake.requests.at(-1)?.query.get("user")).toBe("me");
  });

  it("names the existing record of a duplicate refusal when the server does", async () => {
    const existing = { kind: "note", id: "note_4", projectId: "apollo" };
    const fake = server([proposal("p1")], () => json(409, { error: { code: "duplicate_record", message: "same text as note_4", details: { record: existing } } }));
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await page.promote(row);
    expect(page.notices.p1).toEqual({ kind: "refused", refusal: { reason: "duplicate", message: "same text as note_4", record: existing }, options: {} });
  });

  it("sends a decision's status only for a decision", async () => {
    const fake = server([proposal("p1", { kind: "decision" }), proposal("p2")], (request) => request.method === "POST"
      ? json(201, { proposal: proposal("x", { status: "promoted" }), record: { kind: "decision", id: "decision_1", projectId: "apollo" }, already: false })
      : undefined);
    const page = store(fake, { state: "all" });
    await page.load();
    const [decision, note] = page.list.items;
    if (!decision || !note) throw new Error("no rows");
    await page.promote(decision, { status: "accepted" });
    await page.promote(note, { status: "accepted" });
    expect(fake.requests.filter((request) => request.method === "POST").map((request) => request.body))
      .toEqual([{ projectId: "apollo", status: "accepted" }, { projectId: "apollo" }]);
  });

  it("puts a visibility_not_allowed 403 at the choice; any other 403 stays on the row, a chosen visibility or not", async () => {
    let code = "visibility_not_allowed";
    const fake = server([proposal("p1")], () => apiError(403, code, code === "forbidden" ? "insufficient project role" : "your role cannot give a record visibility org"));
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await expect(page.promote(row, { visibility: "org" })).resolves.toBe("visibility");
    expect(page.visibilityRefusal).toEqual({ id: "p1", message: "your role cannot give a record visibility org" });
    expect(page.notices.p1).toBeUndefined();
    page.clearVisibilityRefusal();
    expect(page.visibilityRefusal).toBeNull();
    code = "forbidden";
    await expect(page.promote(row, { visibility: "org" })).resolves.toBe("stayed");
    expect(page.notices.p1).toMatchObject({ kind: "error" });
    expect(page.visibilityRefusal).toBeNull();
  });

  it("keeps a 403 on the row and removes a proposal that is gone (404)", async () => {
    const fake = server([proposal("p1"), proposal("p2"), proposal("p3")], (request) => {
      if (request.path === "/v1/proposals/p1/promotion") return apiError(403, "forbidden");
      if (request.path === "/v1/proposals/p2/promotion") return apiError(404, "not_found");
      if (request.path === "/v1/proposals/p3/reject") return apiError(400, "invalid_request", "reason is too long");
      return undefined;
    });
    const page = store(fake);
    await page.load();
    const [p1, p2, p3] = page.list.items;
    if (!p1 || !p2 || !p3) throw new Error("no rows");
    await page.promote(p1);
    await expect(page.promote(p2)).resolves.toBe("left");
    await page.dismiss(p3, "x");
    expect(page.notices.p1).toMatchObject({ kind: "error" });
    expect(page.notices.p3).toMatchObject({ kind: "error" });
    expect(page.list.items.map((item) => item.id)).toEqual(["p1", "p3"]);
  });

  it("dismisses with a reason; a proposal gone (404) leaves the list", async () => {
    const fake = server([proposal("p1"), proposal("p2")], (request) => {
      if (request.path === "/v1/proposals/p1/reject") return json(200, proposal("p1", { status: "dismissed", dismissReason: "noise" }));
      if (request.path === "/v1/proposals/p2/reject") return apiError(404, "not_found");
      return undefined;
    });
    const page = store(fake);
    await page.load();
    const [p1, p2] = page.list.items;
    if (!p1 || !p2) throw new Error("no rows");
    await expect(page.dismiss(p1, "noise")).resolves.toBe("left");
    expect(fake.requests.at(-1)?.body).toEqual({ projectId: "apollo", reason: "noise" });
    expect(page.event).toEqual({ kind: "dismissed", title: "Proposal p1" });
    await expect(page.dismiss(p2, "")).resolves.toBe("left");
    expect(page.event).toEqual({ kind: "gone" });
    expect(page.list.items).toEqual([]);
  });

  it("sends a multi-line, non-ASCII dismissal reason on one line", async () => {
    const fake = server([proposal("p1")], (request) =>
      request.path === "/v1/proposals/p1/reject" ? json(200, proposal("p1", { status: "dismissed" })) : undefined);
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    await page.dismiss(row, "Шум\r\nне 有用");
    expect(fake.requests.at(-1)?.body).toEqual({ projectId: "apollo", reason: "Шум не 有用" });
  });

  it("opens the detail from the row and reads it in full with user=me", async () => {
    const fake = server([proposal("p1")], (request) =>
      request.path === "/v1/proposals/p1" ? json(200, proposal("p1", { body: "the whole text" })) : undefined);
    const page = store(fake);
    await page.load();
    const row = page.list.items[0];
    if (!row) throw new Error("no row");
    page.openDetail(row);
    expect(page.detailOf?.id).toBe("p1");
    await page.detail?.load();
    expect(page.detail?.value?.body).toBe("the whole text");
    expect(fake.requests.at(-1)?.query.get("user")).toBe("me");
    page.closeDetail();
    expect(page.detail).toBeNull();
  });
});
