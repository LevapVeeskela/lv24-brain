// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminCapturePage } from "./AdminCapturePage";

useDom(1280);

const USERS = [{ id: "u-alice", login: "alice", displayName: "Alice", role: "member" }];
const HEALTH = { items: [{ machineId: "m-1", userId: "u-alice", name: "laptop", status: "active", engineVersion: "0.33.0", lastSeen: "2026-12-12T09:00:00Z",
  lastEventAt: "2026-12-10T09:00:00Z", stale: true, harnesses: [{ harness: "claude", lastEventAt: "2026-12-10T09:00:00Z", sessions: 4 }] }],
  staleAfter: "24h", generatedAt: "2026-12-12T10:00:00Z", truncated: false, limitedToProjects: false };

function open(path = "/admin/capture", needReason = false) {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/users") return json(200, { items: USERS });
    if (request.path === "/v1/hooks/health") {
      if (needReason && !request.headers.get("X-Access-Reason-Encoded")) return apiError(400, "access_reason_required");
      return json(200, HEALTH);
    }
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/capture", element: <AdminCapturePage /> }], path, api, { principal: testPrincipal("admin") });
  return { ...view, requests };
}

describe("admin capture page", () => {
  it("reads nothing audited until the admin asks, then links machine and user", async () => {
    const { requests } = open();
    await screen.findByTestId("admin-capture-audit-gate");
    expect(requests.some((request) => request.path === "/v1/hooks/health")).toBe(false);
    await userEvent.click(screen.getByTestId("admin-capture-show-btn"));
    await screen.findByTestId("admin-capture-table");
    expect(screen.getByTestId("admin-capture-row-stale")).toBeTruthy();
    expect(screen.getByTestId("admin-capture-machine-link").getAttribute("href")).toBe("/admin/machines?user=u-alice");
    await waitFor(() => expect(screen.getByTestId("admin-capture-user-link").textContent).toBe("Alice"));
    expect(screen.getByTestId("admin-capture-user-link").getAttribute("href")).toBe("/admin/users/u-alice");
    expect(requests.find((request) => request.path === "/v1/hooks/health")?.query.get("staleAfter")).toBe("24h");
  });

  it("asks for a reason when the server needs one and sends it", async () => {
    const { requests } = open("/admin/capture", true);
    await userEvent.click(await screen.findByTestId("admin-capture-show-btn"));
    await userEvent.type(await screen.findByTestId("admin-capture-reason-dialog-input"), "outage check");
    await userEvent.click(screen.getByTestId("admin-capture-reason-dialog-confirm-btn"));
    await screen.findByTestId("admin-capture-table");
    expect(requests.filter((request) => request.path === "/v1/hooks/health").at(-1)?.headers.get("X-Access-Reason-Encoded")).toBe("outage%20check");
    await userEvent.click(screen.getByTestId("admin-capture-refresh-btn"));
    await waitFor(() => expect(requests.filter((request) => request.path === "/v1/hooks/health")).toHaveLength(3));
    expect(requests.filter((request) => request.path === "/v1/hooks/health").at(-1)?.headers.get("X-Access-Reason-Encoded")).toBe("outage%20check");
    await userEvent.selectOptions(screen.getByTestId("admin-capture-stale-select"), "72h");
    await waitFor(() => expect(screen.getByTestId("admin-capture-reason-dialog").hasAttribute("open")).toBe(true));
    const last = requests.filter((request) => request.path === "/v1/hooks/health").at(-1);
    expect(last?.query.get("staleAfter")).toBe("72h");
    expect(last?.headers.get("X-Access-Reason-Encoded")).toBeNull();
  });

  it("refuses an unknown threshold in the address", async () => {
    open("/admin/capture?staleAfter=5y");
    expect(await screen.findByTestId("admin-capture-invalid-address")).toBeTruthy();
  });
});
