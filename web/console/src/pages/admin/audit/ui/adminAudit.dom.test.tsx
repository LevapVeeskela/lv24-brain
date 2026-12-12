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
  const { api, requests } = fakeApi((request) => (request.path === "/v1/audit" ? json(200, { items: EVENTS }) : undefined));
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

  it("exports the filtered events as CSV through saveBlob", async () => {
    const created = vi.fn(() => "blob:test");
    const revoke = vi.fn();
    Object.assign(URL, { createObjectURL: created, revokeObjectURL: revoke });
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    open();
    await screen.findByTestId("admin-audit-table");
    await userEvent.click(screen.getByTestId("admin-audit-export-btn"));
    await waitFor(() => expect(click).toHaveBeenCalledOnce());
    expect(created).toHaveBeenCalledOnce();
    expect(screen.getByTestId("admin-audit-export-status").textContent).not.toBe("");
    click.mockRestore();
  });
});
