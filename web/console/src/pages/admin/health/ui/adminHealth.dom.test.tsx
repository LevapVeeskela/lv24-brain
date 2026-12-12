// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminHealthPage } from "./AdminHealthPage";

useDom(1280);

function open(schemaVersion = 21, ready = true) {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/admin/status") return json(200, { build: { version: "0.34.0", commit: "abc", date: "2026-12-12", go: "go1.26" }, ready, schemaVersion, supportedSchemaVersion: 21 });
    if (request.path === "/ready") return ready ? json(200, { status: "ready" }) : apiError(503, "not_ready", "database unreachable");
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/health", element: <AdminHealthPage /> }], "/admin/health", api, { principal: testPrincipal("admin") });
  return { ...view, requests };
}

describe("admin health page", () => {
  it("shows version, schema and readiness, and reads again only on refresh", async () => {
    const { requests } = open();
    await screen.findByTestId("admin-health-status");
    expect(screen.getByTestId("admin-health-version").textContent).toContain("0.34.0");
    expect(screen.getByTestId("admin-health-schema").textContent).toContain("21");
    expect(screen.getByTestId("admin-health-ready").textContent).toContain("Ready");
    expect(screen.queryByTestId("admin-health-schema-mismatch")).toBeNull();
    const reads = requests.length;
    await userEvent.click(screen.getByTestId("admin-health-refresh-btn"));
    await waitFor(() => expect(requests.length).toBe(reads + 2));
  });

  it("explains a schema the build does not match and a server that is not ready", async () => {
    open(20, false);
    await screen.findByTestId("admin-health-status");
    expect(screen.getByTestId("admin-health-schema-mismatch")).toBeTruthy();
    expect(screen.getByTestId("admin-health-ready").textContent).toContain("database unreachable");
  });
});
