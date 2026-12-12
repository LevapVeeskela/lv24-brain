// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderRoutes, testPrincipal } from "@/entities/session/testing";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { SessionsBrowser } from "./SessionsBrowser";

useDom();

const session = (id: string, extra: Record<string, unknown> = {}) => ({
  id, projectId: "apollo", harness: "claude", machineId: "m1", status: "closed", startedAt: "2026-12-12T10:00:00Z",
  endedAt: "2026-12-12T10:05:00Z", userId: "u-member", visibility: "private", outcome: "success", counters: { toolCalls: 7 }, ...extra,
});

function open(path: string, handler: FakeHandler, admin = false, role: "member" | "admin" = admin ? "admin" : "member") {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/projects") return json(200, { items: [{ id: "apollo", name: "Apollo" }] });
    if (request.path === "/v1/machines") return json(200, { items: [{ id: "m1", name: "laptop" }] });
    return handler(request);
  });
  const element = admin
    ? <SessionsBrowser userFilter={{ render: (value, onChange) => (
        <select aria-label="user" data-testid="test-user-select" value={value} onChange={(event) => onChange(event.target.value)}>
          <option value="">all</option><option value="u-admin">me</option><option value="u-other">other</option>
        </select>) }} />
    : <SessionsBrowser />;
  const view = renderRoutes([{ path: "/sessions", element }], path, api, { principal: testPrincipal(role) });
  return {
    ...view,
    requests: () => requests.filter((request) => request.path === "/v1/sessions"),
    machineRequests: () => requests.filter((request) => request.path === "/v1/machines"),
  };
}

describe("sessions browser", () => {
  it("shows loading, then rows that link to the session", async () => {
    open("/sessions", () => json(200, { items: [session("s1"), session("s2", { outcome: "" })] }));
    expect(await screen.findByTestId("sessions-list-loading")).toBeTruthy();
    const table = await screen.findByTestId("sessions-table");
    expect(within(table).getAllByTestId("sessions-row-link").map((link) => link.getAttribute("href"))).toEqual(["/sessions/s1", "/sessions/s2"]);
    expect(table.textContent).toContain("laptop");
    expect(table.textContent).toContain("Apollo");
    expect(table.textContent).toContain("5 min");
    expect(table.textContent).toContain("Not stated");
    expect(screen.getByTestId("sessions-result-count").textContent).toBe("2 sessions shown");
  });

  it("shows cards at phone width", async () => {
    setViewport(375);
    open("/sessions", () => json(200, { items: [session("s1")] }));
    expect((await screen.findByTestId("sessions-table")).getAttribute("data-layout")).toBe("cards");
  });

  it("tells an empty list apart from filters without results, and shows errors with a retry", async () => {
    const empty = open("/sessions", () => json(200, { items: [] }));
    expect(await screen.findByTestId("sessions-empty")).toBeTruthy();
    empty.unmount();
    open("/sessions?status=open", () => json(200, { items: [] }));
    expect(await screen.findByTestId("sessions-empty-filtered")).toBeTruthy();
  });

  it("retries after an error", async () => {
    let fail = true;
    open("/sessions", () => (fail ? apiError(500, "internal") : json(200, { items: [session("s1")] })));
    await screen.findByTestId("sessions-list-error");
    fail = false;
    await userEvent.click(screen.getByTestId("sessions-list-error-retry-btn"));
    expect(await screen.findByTestId("sessions-table")).toBeTruthy();
  });

  it("keeps the filters in the URL both ways", async () => {
    const view = open("/sessions?status=closed", () => json(200, { items: [session("s1")] }));
    await screen.findByTestId("sessions-table");
    expect(view.requests()[0]?.query.get("status")).toBe("closed");
    expect((screen.getByTestId("sessions-status-select") as HTMLSelectElement).value).toBe("closed");
    await userEvent.selectOptions(screen.getByTestId("sessions-project-select"), "apollo");
    await waitFor(() => expect(view.router.state.location.search).toBe("?project=apollo&status=closed"));
    expect(view.requests().at(-1)?.query.get("project")).toBe("apollo");
    await view.router.navigate("/sessions?since=2026-12-01&outcome=success");
    await waitFor(() => expect(view.requests().at(-1)?.query.has("since")).toBe(true));
    expect((screen.getByTestId("sessions-since-input") as HTMLInputElement).value).toBe("2026-12-01");
    expect((screen.getByTestId("sessions-outcome-select") as HTMLSelectElement).value).toBe("success");
    expect(view.requests().at(-1)?.query.get("outcome")).toBe("success");
    expect(view.requests().at(-1)?.query.has("project")).toBe(false);
  });

  it("keeps an inverted range in the inputs without writing the URL or requesting, then sends the corrected range once", async () => {
    const view = open("/sessions", () => json(200, { items: [session("s1")] }));
    await screen.findByTestId("sessions-table");
    const since = screen.getByTestId("sessions-since-input") as HTMLInputElement;
    const until = screen.getByTestId("sessions-until-input") as HTMLInputElement;
    fireEvent.change(since, { target: { value: "2026-12-10" } });
    await waitFor(() => expect(view.router.state.location.search).toBe("?since=2026-12-10"));
    await waitFor(() => expect(view.requests()).toHaveLength(2));
    fireEvent.change(until, { target: { value: "2026-12-01" } });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(since.value).toBe("2026-12-10");
    expect(until.value).toBe("2026-12-01");
    expect(view.router.state.location.search).toBe("?since=2026-12-10");
    expect(screen.getByText("This day is before the start day.")).toBeTruthy();
    expect(view.requests()).toHaveLength(2);
    expect(screen.getByTestId("sessions-table")).toBeTruthy();
    fireEvent.change(until, { target: { value: "2026-12-12" } });
    await waitFor(() => expect(view.router.state.location.search).toBe("?since=2026-12-10&until=2026-12-12"));
    await waitFor(() => expect(view.requests()).toHaveLength(3));
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(view.requests()).toHaveLength(3);
    const last = view.requests()[2]?.query;
    expect(last?.has("since") && last.has("until")).toBe(true);
    expect(screen.queryByText("This day is before the start day.")).toBeNull();
  });

  it("opens an old bookmark with a relative day as the list, rewriting the address without it", async () => {
    const view = open("/sessions?since=7d&status=open", () => json(200, { items: [session("s1")] }));
    await screen.findByTestId("sessions-table");
    await waitFor(() => expect(view.router.state.location.search).toBe("?status=open"));
    expect(view.requests().every((request) => !request.query.has("since"))).toBe(true);
    expect(view.requests()[0]?.query.get("status")).toBe("open");
  });

  it("shows not found for an address that names nothing, without a request", async () => {
    const view = open("/sessions?status=finished", () => json(200, { items: [] }));
    expect(await screen.findByTestId("sessions-invalid-address")).toBeTruthy();
    expect(view.requests()).toHaveLength(0);
  });

  it("with the admin's user filter lists by user and warns about audited reads", async () => {
    const view = open("/sessions", () => json(200, { items: [session("s1", { userId: "u-other" })] }), true);
    await screen.findByTestId("sessions-table");
    expect(view.requests()[0]?.query.has("createdBy")).toBe(false);
    expect(screen.getByTestId("sessions-audit-notice")).toBeTruthy();
    await userEvent.selectOptions(screen.getByTestId("test-user-select"), "u-other");
    await waitFor(() => expect(view.requests().at(-1)?.query.get("user")).toBe("u-other"));
    expect(view.router.state.location.search).toBe("?user=u-other");
    await userEvent.selectOptions(screen.getByTestId("test-user-select"), "u-admin");
    await waitFor(() => expect(screen.queryByTestId("sessions-audit-notice")).toBeNull());
  });

  it("an admin on the own list is offered only their own machines", async () => {
    const view = open("/sessions", () => json(200, { items: [session("s1", { userId: "u-admin" })] }), false, "admin");
    await screen.findByTestId("sessions-table");
    expect(view.machineRequests()[0]?.query.get("userId")).toBe("u-admin");
    expect(view.requests()[0]?.query.get("createdBy")).toBe("me");
  });

  it("a member never sees the audit notice and never sends user=", async () => {
    const view = open("/sessions", () => json(200, { items: [session("s1")] }));
    await screen.findByTestId("sessions-table");
    expect(screen.queryByTestId("sessions-audit-notice")).toBeNull();
    expect(view.requests()[0]?.query.get("createdBy")).toBe("me");
  });
});
