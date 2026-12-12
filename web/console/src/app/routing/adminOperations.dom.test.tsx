// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen } from "@testing-library/react";
import { useDom } from "@/shared/lib/testing/dom";
import { renderApp } from "../testing/renderApp";

useDom(1280);

// WP8 pages: what each role sees in the menu and gets on a direct URL.
const AUDIT_READ = ["/admin/audit", "/admin/access-audit", "/admin/logs", "/admin/capture", "/admin/health"];
const SUPER_ONLY = ["/admin/settings", "/admin/datasets", "/admin/exchange"];

describe("admin operations pages: capability gating", () => {
  it.each([...AUDIT_READ, ...SUPER_ONLY])("a member gets the forbidden state on %s and no admin menu", async (path) => {
    renderApp({ role: "member", path });
    expect(await screen.findByTestId("app-forbidden-state")).toBeTruthy();
    expect(screen.queryByTestId("nav-admin-audit-link")).toBeNull();
    expect(screen.queryByTestId("nav-section-admin")).toBeNull();
  });

  it.each(SUPER_ONLY)("an admin gets the forbidden state on %s", async (path) => {
    renderApp({ role: "admin", path });
    expect(await screen.findByTestId("app-forbidden-state")).toBeTruthy();
  });

  it("an admin's menu has the audit-read pages and none of the super-administrator ones", async () => {
    renderApp({ role: "admin", path: "/" });
    await screen.findByTestId("app-nav");
    for (const id of ["admin-audit", "admin-access-audit", "admin-logs", "admin-capture", "admin-health"]) expect(screen.getByTestId(`nav-${id}-link`)).toBeTruthy();
    for (const id of ["admin-settings", "admin-datasets", "admin-exchange"]) expect(screen.queryByTestId(`nav-${id}-link`)).toBeNull();
  });
});
