// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderRoutes, testPrincipal } from "@/entities/session/testing";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { SessionDetailPage } from "./SessionDetailPage";
import { SessionsListPage } from "./SessionsListPage";

useDom();

const session = (extra: Record<string, unknown> = {}) => ({
  id: "s1", session: "native-1", projectId: "apollo", harness: "claude", machine: "laptop", machineId: "m1", status: "closed",
  userId: "u-member", visibility: "private", startedAt: "2026-12-12T10:00:00Z", endedAt: "2026-12-12T10:20:00Z", endReason: "exit",
  updatedAt: "2026-12-12T10:20:01Z", git: { branch: "main", headStart: "aaaaaaaaaaaaaaaa", headEnd: "bbbbbbbbbbbbbbbb", commits: 2 },
  counters: { prompts: 4, toolCalls: 12 }, outcome: "partial", ...extra,
});

type RawEvent = Record<string, unknown>;
const DEFAULT_EVENTS: RawEvent[] = [{ seq: 1, t: "2026-12-12T10:00:00Z", e: "start" }, { seq: 2, t: "2026-12-12T10:01:00Z", e: "tool", tool: "Bash", ok: true }];

function open(path: string, handler: FakeHandler, role: "member" | "admin" = "member",
  events: RawEvent[] | ((request: Parameters<FakeHandler>[0]) => RawEvent[]) = DEFAULT_EVENTS) {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/projects") return json(200, { items: [] });
    if (request.path === "/v1/machines") return json(200, { items: [] });
    if (request.path === "/v1/sessions/s1/records") return json(200, { items: [{ kind: "note", id: "n1", title: "Written note" }, { kind: "weird", id: "x1", title: "Other" }] });
    if (request.path === "/v1/takeaways") return json(200, { items: [{ id: "t1", session: "native-1", recommendation: "Run the tests first", status: "proposed" }] });
    if (request.path === "/v1/sessions/s1/events") return json(200, { items: typeof events === "function" ? events(request) : events });
    return handler(request);
  });
  const view = renderRoutes(
    [{ path: "/sessions", element: <SessionsListPage /> }, { path: "/sessions/:id", element: <SessionDetailPage /> }],
    path, api, { principal: testPrincipal(role) },
  );
  return { ...view, requests };
}

describe("sessions pages", () => {
  it("the list page is the caller's own sessions", async () => {
    const view = open("/sessions", (request) => request.path === "/v1/sessions" ? json(200, { items: [session()] }) : undefined, "admin");
    expect(await screen.findByTestId("sessions-list-page-root")).toBeTruthy();
    await screen.findByTestId("sessions-table");
    expect(view.requests.find((request) => request.path === "/v1/sessions")?.query.get("createdBy")).toBe("me");
    expect(screen.queryByTestId("sessions-audit-notice")).toBeNull();
  });

  it("shows the header, counters, timeline, written records and takeaways", async () => {
    open("/sessions/s1", (request) => request.path === "/v1/sessions/s1" ? json(200, session()) : undefined);
    expect((await screen.findByTestId("session-fact-git")).textContent).toContain("aaaaaaaaaaaa → bbbbbbbbbbbb");
    expect(screen.getByTestId("session-fact-machine").textContent).toContain("laptop");
    expect(screen.getByTestId("session-outcome").textContent).toBe("Partly done");
    expect(screen.getByTestId("session-counter-toolCalls").textContent).toContain("12");
    const timeline = await screen.findByTestId("session-events");
    expect(within(timeline).getAllByTestId("session-event")).toHaveLength(2);
    expect(within(timeline).getByTestId("session-event-field-tool").textContent).toBe("ToolBash");
    expect(within(timeline).getByTestId("session-event-field-ok").textContent).toBe("Succeededyes");
    expect((await screen.findByTestId("session-record-link")).getAttribute("href")).toBe("/knowledge/note/n1");
    expect(screen.getByTestId("session-records").textContent).toContain("Other");
    expect((await screen.findByTestId("session-takeaway")).textContent).toContain("Run the tests first");
    expect(screen.queryByTestId("session-access-notice")).toBeNull();
  });

  it("shows loading, then not found for a session the server hides, and a refused id without a request", async () => {
    const view = open("/sessions/s1", (request) => request.path === "/v1/sessions/s1" ? apiError(404, "not_found") : undefined);
    expect(await screen.findByTestId("session-loading")).toBeTruthy();
    expect((await screen.findByTestId("session-error")).getAttribute("data-error-kind")).toBe("not_found");
    view.unmount();
    const bad = open("/sessions/..", () => undefined);
    expect(await screen.findByTestId("session-invalid-address")).toBeTruthy();
    expect(bad.requests.some((request) => request.path.startsWith("/v1/sessions"))).toBe(false);
  });

  it("shares after a confirm that states the consequence", async () => {
    let visibility = "private";
    open("/sessions/s1", (request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session({ visibility }));
      if (request.path === "/v1/sessions/s1/share") { visibility = "project"; return json(200, { session: session({ visibility }), changed: true }); }
      return undefined;
    });
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("session-share-btn"));
    expect(screen.getByTestId("session-share-consequence").textContent).toContain("Every member of the project");
    await user.click(screen.getByTestId("session-share-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("session-visibility").getAttribute("data-visibility")).toBe("project"));
  });

  it("shows a stale share inside the dialog", async () => {
    open("/sessions/s1", (request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session());
      if (request.path === "/v1/sessions/s1/share") return apiError(409, "session_stale");
      return undefined;
    });
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("session-share-btn"));
    await user.click(screen.getByTestId("session-share-confirm-btn"));
    expect(await screen.findByTestId("session-share-dialog-error")).toBeTruthy();
  });

  it("an admin sees the notice from the first paint, gives a reason, and is told the read was recorded", async () => {
    let answerFirst: (response: Response) => void = () => undefined;
    const first = new Promise<Response>((resolve) => { answerFirst = resolve; });
    const view = open("/sessions/s1", (request) => {
      if (request.path !== "/v1/sessions/s1") return undefined;
      return request.headers.get("X-Access-Reason-Encoded") ? json(200, session({ userId: "u-erin" })) : first;
    }, "admin");
    // The notice is on screen while the first read is still in flight.
    expect(await screen.findByTestId("session-access-notice")).toBeTruthy();
    await waitFor(() => expect(view.requests.some((request) => request.path === "/v1/sessions/s1")).toBe(true));
    expect(screen.getByTestId("session-loading")).toBeTruthy();
    answerFirst(apiError(400, "access_reason_required"));
    const user = userEvent.setup();
    await user.type(await screen.findByTestId("session-reason-dialog-input"), "Разбор обращения 17");
    await user.click(screen.getByTestId("session-reason-dialog-confirm-btn"));
    const notice = (await screen.findByTestId("session-audited-read")).textContent ?? "";
    expect(notice).toContain("Reads of this session are recorded");
    expect(notice).toContain("each part you open");
    expect(notice).toContain("Разбор обращения 17");
    expect(screen.queryByTestId("session-access-notice")).toBeNull();
    expect(view.requests.filter((request) => request.path === "/v1/sessions/s1").map((request) => request.headers.get("X-Access-Reason-Encoded")))
      .toEqual([null, encodeURIComponent("Разбор обращения 17")]);
    expect(await screen.findByTestId("session-takeaway")).toBeTruthy();
    expect(view.requests.find((request) => request.path === "/v1/takeaways")?.headers.get("X-Access-Reason-Encoded")).toBe(encodeURIComponent("Разбор обращения 17"));
    expect(screen.getByTestId("session-takeaways").textContent).toContain("first produced by this session");
  });

  it("shows event fields translated and formatted, captured text collapsed, unknown fields raw", async () => {
    const long = "x".repeat(120);
    open("/sessions/s1", (request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session());
      return undefined;
    }, "member", [{ seq: 1, t: "2026-12-12T10:00:00Z", e: "tool", tool: "Bash", ok: false, ms: 1500, chars: 1234, target: "go test ./...", out: "FAIL\nline 2", weird: "w", note: long }]);
    const event = await screen.findByTestId("session-event");
    expect(within(event).getByTestId("session-event-field-ms").textContent).toBe("Duration1.5 sec");
    expect(within(event).getByTestId("session-event-field-ok").textContent).toBe("Succeededno");
    expect(within(event).getByTestId("session-event-field-chars").textContent).toBe("Characters1,234");
    const captured = within(event).getByTestId("session-event-captured");
    expect(captured.hasAttribute("open")).toBe(false);
    expect(captured.textContent).toContain("Captured content (3 fields)");
    expect(captured.textContent).toContain("redacts secrets it recognises");
    expect(captured.textContent).toContain("go test ./...");
    expect(captured.textContent).toContain(long);
    expect(within(event).getByTestId("session-event-other").textContent).toContain("weird: w");
  });

  it("checks for new events of an open session on request and refreshes its counters", async () => {
    let counters = { prompts: 1, toolCalls: 1 };
    const view = open("/sessions/s1", (request) => {
      if (request.path === "/v1/sessions/s1") return json(200, session({ status: "open", endedAt: "", counters }));
      return undefined;
    }, "member", (request) => request.query.has("after")
      ? [{ seq: 3, t: "2026-12-12T10:02:00Z", e: "prompt" }]
      : [{ seq: 1, t: "2026-12-12T10:00:00Z", e: "start" }, { seq: 2, t: "2026-12-12T10:01:00Z", e: "tool", tool: "Bash" }]);
    const user = userEvent.setup();
    const button = await screen.findByTestId("session-check-new-btn");
    counters = { prompts: 2, toolCalls: 1 };
    await user.click(button);
    await waitFor(() => expect(screen.getAllByTestId("session-event")).toHaveLength(3));
    expect(screen.getByTestId("session-check-new-result").textContent).toBe("1 new event.");
    expect(screen.getByTestId("session-counter-prompts").textContent).toContain("2");
    const pages = view.requests.filter((request) => request.path === "/v1/sessions/s1/events");
    expect(pages[1]?.query.get("after")).toBe("2");
    await user.click(screen.getByTestId("session-check-new-btn"));
    await waitFor(() => expect(screen.getByTestId("session-check-new-result").textContent).toBe("No new events."));
  });

  it("offers no check for new events on a closed session", async () => {
    open("/sessions/s1", (request) => request.path === "/v1/sessions/s1" ? json(200, session()) : undefined);
    await screen.findAllByTestId("session-event");
    expect(screen.queryByTestId("session-check-new-btn")).toBeNull();
  });

  it("a member sees no access notice and no audited note on their own session", async () => {
    open("/sessions/s1", (request) => request.path === "/v1/sessions/s1" ? json(200, session()) : undefined);
    expect(screen.queryByTestId("session-access-notice")).toBeNull();
    await screen.findByTestId("session-facts");
    expect(screen.queryByTestId("session-audited-read")).toBeNull();
  });
});
