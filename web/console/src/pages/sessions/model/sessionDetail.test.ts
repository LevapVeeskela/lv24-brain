import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { EVENTS_PAGE_SIZE, SessionDetailStore, TAKEAWAY_LIMIT } from "./SessionDetailStore";

const MEMBER = { id: "u-member", capabilities: ["records.share_own"] };
const ADMIN = { id: "u-admin", capabilities: ["records.read_others_private", "projects.manage"] };
const session = (extra: Record<string, unknown> = {}) => ({
  id: "s1", session: "native-1", projectId: "apollo", harness: "claude", status: "closed", userId: "u-member", visibility: "private",
  startedAt: "2026-12-12T10:00:00Z", updatedAt: "2026-12-12T10:10:00Z", ...extra,
});
const events = (from: number, count: number) => ({ items: Array.from({ length: count }, (_, i) => ({ seq: from + i, e: "tool", tool: "Bash" })) });

function detail(handler: FakeHandler, viewer = MEMBER) {
  const { api, requests } = fakeApi((request) => {
    const answer = handler(request);
    if (answer !== undefined) return answer;
    if (request.path === "/v1/sessions/s1/records") return json(200, { items: [{ kind: "note", id: "n1", title: "Note" }] });
    if (request.path === "/v1/takeaways") {
      // The server's session filter: a ses- id also matches that session's native id with its harness.
      const all = [
        { id: "t1", session: "native-1", harness: "claude", recommendation: "Do x" }, { id: "t2", session: "other", harness: "claude" },
        { id: "t3", session: "s1", harness: "claude", recommendation: "By record id" },
      ];
      const forms = request.query.get("session") === "s1" ? ["s1", "native-1"] : [request.query.get("session")];
      return json(200, { items: all.filter((item) => forms.includes(item.session)) });
    }
    return undefined;
  });
  return { store: new SessionDetailStore(api, "s1", viewer), requests };
}

describe("session detail store", () => {
  it("loads the session, the first page of events, the records and this session's own takeaways", async () => {
    const { store, requests } = detail((request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session());
      if (request.path === "/v1/sessions/s1/events") return json(200, events(1, 3));
      return undefined;
    });
    await store.load();
    expect(store.session.view).toBe("ready");
    expect(store.events.items.map((event) => event.seq)).toEqual([1, 2, 3]);
    expect(store.events.hasMore).toBe(false);
    expect(store.records.value?.[0]?.id).toBe("n1");
    expect(store.takeaways.value).toEqual({ kind: "listed", items: [
      { id: "t1", trigger: "", recommendation: "Do x", status: "" }, { id: "t3", trigger: "", recommendation: "By record id", status: "" },
    ], capped: false });
    const asked = requests.filter((request) => request.path === "/v1/takeaways");
    expect(asked).toHaveLength(1);
    const takeaways = asked[0];
    expect(takeaways?.query.get("session")).toBe("s1");
    expect(takeaways?.query.get("createdBy")).toBe("me");
    expect(takeaways?.query.has("harness")).toBe(false);
    expect(takeaways?.query.get("limit")).toBe(String(TAKEAWAY_LIMIT));
  });

  it("pages the timeline by the last seq", async () => {
    const { store, requests } = detail((request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session());
      if (request.path === "/v1/sessions/s1/events") {
        return json(200, request.query.has("after") ? events(EVENTS_PAGE_SIZE + 1, 5) : events(1, EVENTS_PAGE_SIZE));
      }
      return undefined;
    });
    await store.load();
    expect(store.events.hasMore).toBe(true);
    await store.events.loadMore();
    const pages = requests.filter((request) => request.path === "/v1/sessions/s1/events");
    expect(pages[1]?.query.get("after")).toBe(String(EVENTS_PAGE_SIZE));
    expect(store.events.items).toHaveLength(EVENTS_PAGE_SIZE + 5);
  });

  it("checks for new events after the last seq, with the reason, and reads the session again", async () => {
    const { store, requests } = detail((request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session({ status: "open" }));
      if (request.path === "/v1/sessions/s1/events") return json(200, request.query.has("after") ? events(4, 2) : events(1, 3));
      return undefined;
    });
    await store.load();
    expect(await store.checkForNew()).toBe(2);
    const pages = requests.filter((request) => request.path === "/v1/sessions/s1/events");
    expect(pages[1]?.query.get("after")).toBe("3");
    expect(store.events.items.map((event) => event.seq)).toEqual([1, 2, 3, 4, 5]);
    expect(requests.filter((request) => request.path === "/v1/sessions/s1")).toHaveLength(2);
    expect(store.lastCheckAdded).toBe(2);
  });

  it("lists another user's session takeaways without createdBy and with the reason, like the other reads", async () => {
    const { store, requests } = detail((request) => {
      if (request.path === "/v1/sessions/s1") return request.headers.get("X-Access-Reason-Encoded") ? json(200, session({ userId: "u-other" })) : apiError(400, "access_reason_required");
      if (request.path === "/v1/sessions/s1/events") return json(200, { items: [] });
      return undefined;
    }, ADMIN);
    await store.load();
    await store.readWithReason("Разбор 17");
    expect(store.takeaways.value).toMatchObject({ kind: "listed", items: [{ id: "t1" }, { id: "t3" }] });
    const asked = requests.filter((request) => request.path === "/v1/takeaways");
    expect(asked).toHaveLength(1);
    expect(asked[0]?.query.get("session")).toBe("s1");
    expect(asked[0]?.query.has("createdBy")).toBe(false);
    expect(asked[0]?.headers.get("X-Access-Reason-Encoded")).toBe(encodeURIComponent("Разбор 17"));
  });

  it("shows a refused takeaway list quietly", async () => {
    const refused = detail((request) => {
      if (request.path === "/v1/takeaways") return apiError(403, "forbidden");
      if (request.path === "/v1/sessions/s1") return json(200, session({ userId: "u-other", visibility: "project" }));
      if (request.path === "/v1/sessions/s1/events") return json(200, { items: [] });
      return undefined;
    }, ADMIN);
    await refused.store.load();
    expect(refused.store.takeaways.value).toEqual({ kind: "refused" });
    expect(refused.store.takeaways.view).toBe("ready");
  });

  it("asks for a reason, then sends it encoded on every read of the session", async () => {
    const { store, requests } = detail((request) => {
      if (request.path === "/v1/sessions/s1") {
        return request.headers.get("X-Access-Reason-Encoded") ? json(200, session({ userId: "u-other" })) : apiError(400, "access_reason_required");
      }
      if (request.path === "/v1/sessions/s1/events") return json(200, { items: [] });
      return undefined;
    }, ADMIN);
    await store.load();
    expect(store.reasonRequired).toBe(true);
    expect(requests.some((request) => request.path === "/v1/sessions/s1/events")).toBe(false);
    await store.readWithReason("Разбор 17");
    expect(store.session.view).toBe("ready");
    expect(store.reasonRequired).toBe(false);
    const encoded = encodeURIComponent("Разбор 17");
    for (const path of ["/v1/sessions/s1/events", "/v1/sessions/s1/records"]) {
      expect(requests.find((request) => request.path === path)?.headers.get("X-Access-Reason-Encoded")).toBe(encoded);
    }
  });

  it("keeps the reason dialog for a non-refusal failure and closes it on 403/404", async () => {
    let answer = (): Response => apiError(400, "access_reason_required");
    const { store } = detail(() => answer(), ADMIN);
    await store.load();
    answer = () => apiError(503, "audit_unavailable");
    await store.readWithReason("because");
    expect(store.reasonRequired).toBe(true);
    expect(store.reasonError).not.toBeNull();
    answer = () => apiError(404, "not_found");
    await store.readWithReason("because");
    expect(store.reasonRequired).toBe(false);
  });

  it("shares and puts the server's session in place; 403 and 409 stay as the share error", async () => {
    let share = (): Response => json(200, { session: session({ visibility: "project", updatedAt: "2026-12-12T11:00:00Z" }), changed: true });
    const { store, requests } = detail((request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session());
      if (request.path === "/v1/sessions/s1/events") return json(200, { items: [] });
      if (request.path === "/v1/sessions/s1/share") return share();
      return undefined;
    });
    await store.load();
    expect(await store.share("project")).toBe(true);
    expect(store.session.value?.visibility).toBe("project");
    expect(requests.find((request) => request.path === "/v1/sessions/s1/share")?.body).toEqual({ visibility: "project", expectedUpdatedAt: "2026-12-12T10:10:00Z" });
    share = () => apiError(409, "session_stale");
    expect(await store.share("private")).toBe(false);
    expect(store.shareError).toMatchObject({ status: 409 });
    expect(store.session.value?.visibility).toBe("project");
    share = () => apiError(403, "forbidden");
    expect(await store.share("private")).toBe(false);
    expect(store.shareError).toMatchObject({ status: 403 });
    share = () => apiError(400, "invalid_argument", "sharing is turned off");
    expect(await store.share("private")).toBe(false);
    expect(store.shareError).toMatchObject({ status: 400 });
  });
});
