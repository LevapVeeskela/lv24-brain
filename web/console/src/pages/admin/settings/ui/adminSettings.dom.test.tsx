// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import type { Principal } from "@/entities/session";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminSettingsPage } from "./AdminSettingsPage";

useDom(1280);

const admin = testPrincipal("admin");
const superadmin: Principal = { ...admin, role: "superadmin", capabilities: [...admin.capabilities, "settings.read", "settings.manage"] };
const reader: Principal = { ...admin, capabilities: [...admin.capabilities, "settings.read"] };

const SETTINGS = [
  { key: "visibility.sessions", type: "enum", value: "private", default: "private", set: false, allowed: ["private", "project"], capability: "settings.manage", description: "d" },
  { key: "retention.audit_days", type: "int", value: 180, default: 180, set: true, min: 30, max: 3650, updatedBy: "u-root", updatedAt: "2026-12-01T10:00:00Z", capability: "settings.manage", description: "d" },
  { key: "future.flag", type: "bool", value: false, default: false, set: false, capability: "settings.manage", description: "A key from a newer server" },
];

function open(principal: Principal) {
  let days: Record<string, unknown> = { ...SETTINGS[1] };
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/users") return principal === superadmin ? json(200, { items: [{ id: "u-root", login: "root", displayName: "Root", role: "superadmin" }] }) : apiError(403, "forbidden");
    if (request.path === "/v1/settings") return json(200, { items: [SETTINGS[0], days, SETTINGS[2]] });
    if (request.path === "/v1/settings/retention.audit_days" && request.method === "GET") return json(200, days);
    if (request.path === "/v1/settings/retention.audit_days" && request.method === "PUT") {
      days = { ...days, value: (request.body as { value: number }).value, updatedAt: "2026-12-12T10:00:00Z" };
      return json(200, days);
    }
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/settings", element: <AdminSettingsPage /> }], "/admin/settings", api, { principal });
  return { ...view, requests };
}

describe("admin settings page", () => {
  it("groups the keys and shows an unknown key with the server's description", async () => {
    open(superadmin);
    expect(await screen.findByTestId("admin-settings-group-visibility")).toBeTruthy();
    expect(screen.getByTestId("admin-settings-group-retention")).toBeTruthy();
    expect(screen.getByTestId("admin-settings-group-other").textContent).toContain("A key from a newer server");
    await waitFor(() => expect(screen.getByTestId("admin-settings-retention-audit-days-updated").textContent).toContain("Root"));
  });

  it("validates the range, confirms old and new value and saves", async () => {
    const { requests } = open(superadmin);
    const input = await screen.findByTestId("admin-settings-retention-audit-days-input");
    await userEvent.clear(input);
    await userEvent.type(input, "10");
    expect(screen.getByTestId("admin-settings-retention-audit-days-row").textContent).toContain("From 30 to 3650");
    expect((screen.getByTestId("admin-settings-retention-audit-days-save-btn") as HTMLButtonElement).disabled).toBe(true);
    await userEvent.clear(input);
    await userEvent.type(input, "365");
    await userEvent.click(screen.getByTestId("admin-settings-retention-audit-days-save-btn"));
    const dialog = screen.getByTestId("admin-settings-confirm-dialog");
    expect(within(dialog).getByTestId("admin-settings-confirm-from").textContent).toBe("180 days");
    expect(within(dialog).getByTestId("admin-settings-confirm-to").textContent).toBe("365 days");
    expect(within(dialog).queryByTestId("admin-settings-protection-warning")).toBeNull();
    await userEvent.click(screen.getByTestId("admin-settings-confirm-btn"));
    await waitFor(() => expect(requests.find((request) => request.method === "PUT")?.body).toEqual({ value: 365 }));
    await waitFor(() => expect(screen.getByTestId("admin-settings-saved").textContent).toContain("retention.audit_days"));
  });

  it("warns before a change that shortens the audit log", async () => {
    open(superadmin);
    const input = await screen.findByTestId("admin-settings-retention-audit-days-input");
    await userEvent.clear(input);
    await userEvent.type(input, "60");
    await userEvent.click(screen.getByTestId("admin-settings-retention-audit-days-save-btn"));
    expect(within(screen.getByTestId("admin-settings-confirm-dialog")).getByTestId("admin-settings-protection-warning").textContent).toContain("cannot be restored");
  });

  it("is read-only without settings.manage", async () => {
    open(reader);
    expect(await screen.findByTestId("admin-settings-read-only")).toBeTruthy();
    expect((screen.getByTestId("admin-settings-retention-audit-days-input") as HTMLInputElement).disabled).toBe(true);
    expect(screen.queryByTestId("admin-settings-retention-audit-days-save-btn")).toBeNull();
    expect(screen.getByTestId("admin-settings-retention-audit-days-updated").textContent).toContain("u-root");
  });
});
