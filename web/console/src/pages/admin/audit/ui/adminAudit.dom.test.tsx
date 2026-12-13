// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AUDIT_TEXT_DEBOUNCE_MS } from "../model/AuditStore";
import { AdminAuditPage } from "./AdminAuditPage";

useDom(1280);

const EVENTS = [
  { id: 2, actor: "bob", action: "settings.changed", entityKind: "setting", entityId: "capture.level", detail: { ip: "192.0.2.1" }, createdAt: "2026-12-12T10:00:00Z" },
  { id: 1, action: "auth.login_failed", createdAt: "2026-12-12T09:00:00Z" },
];

function open(path = "/admin/audit") {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/audit") return json(200, { items: EVENTS });
    if (request.path === "/v1/audit/csv-link") return json(201, { url: "/v1/audit/csv?link=acl_test", link: "acl_test", expiresAt: "2026-12-13T10:15:00Z" });
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/audit", element: <AdminAuditPage /> }], path, api, { principal: testPrincipal("admin") });
  return { ...view, requests };
}

describe("admin audit page", () => {
  it("lists events with the actor isolated and a system actor named", async () => {
    open();
    const table = await screen.findByTestId("admin-audit-table");
    expect(table.textContent).toContain("settings.changed");
    expect(table.querySelector("bdi")?.textContent).toBe("bob");
    expect(table.textContent).toContain("System");
  });

  it("keeps filters in the address and sends them", async () => {
    const { router, requests } = open("/admin/audit?action=settings.changed");
    await screen.findByTestId("admin-audit-table");
    expect(requests.at(-1)?.query.get("action")).toBe("settings.changed");
    // The text filter is debounced: fake timers make the wait exact instead of wall-clock.
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      fireEvent.change(screen.getByTestId("admin-audit-actor-input"), { target: { value: "bob" } });
      await act(() => vi.advanceTimersByTimeAsync(AUDIT_TEXT_DEBOUNCE_MS - 1));
      expect(requests.some((request) => request.query.get("actor") === "bob")).toBe(false);
      await act(() => vi.advanceTimersByTimeAsync(AUDIT_TEXT_DEBOUNCE_MS));
    } finally {
      vi.useRealTimers();
    }
    await waitFor(() => expect(requests.at(-1)?.query.get("actor")).toBe("bob"));
    expect(new URLSearchParams(router.state.location.search).get("actor")).toBe("bob");
  });

  it("refuses an address it cannot read", async () => {
    open("/admin/audit?since=2026-12-09&until=2026-12-01");
    expect(await screen.findByTestId("admin-audit-invalid-address")).toBeTruthy();
  });

  it("downloads the filtered events as CSV through a single-use link, telling the cap first", async () => {
    const hrefs: string[] = [];
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function click(this: HTMLAnchorElement) { hrefs.push(this.getAttribute("href") ?? ""); });
    const { requests, router } = open("/admin/audit?action=settings.changed");
    await screen.findByTestId("admin-audit-table");
    expect(screen.getByTestId("admin-audit-export").textContent).toContain("at most 5,000 events of the current filter");
    await userEvent.click(screen.getByTestId("admin-audit-export-btn"));
    await waitFor(() => expect(hrefs).toEqual(["/v1/audit/csv?link=acl_test"]));
    expect(requests.find((request) => request.path === "/v1/audit/csv-link")?.query.get("action")).toBe("settings.changed");
    expect(screen.getByTestId("admin-audit-export-status").textContent).toContain("handed to your browser");
    expect(document.body.textContent).not.toContain("acl_test");
    expect(router.state.location.search).toBe("?action=settings.changed");
    click.mockRestore();
  });

  it("labels known actions, keeps the raw id visible, and marks rows and detail fields", async () => {
    open();
    await screen.findByTestId("admin-audit-table");
    const rows = screen.getAllByTestId("admin-audit-row");
    expect(rows).toHaveLength(2);
    const [known, unknown] = screen.getAllByTestId("admin-audit-row-action");
    expect(known?.textContent).toContain("Setting changed");
    expect(known?.textContent).toContain("settings.changed");
    expect(known?.querySelector("code")?.getAttribute("title")).toBe("Action id: settings.changed");
    expect(unknown?.textContent).toBe("auth.login_failed");
    expect(screen.getByTestId("admin-audit-detail-ip").textContent).toContain("192.0.2.1");
  });
});
