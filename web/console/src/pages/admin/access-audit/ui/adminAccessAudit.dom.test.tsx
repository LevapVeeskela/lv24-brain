// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminAccessAuditPage } from "./AdminAccessAuditPage";

useDom(1280);

const USERS = [{ id: "u-alice", login: "alice", displayName: "Alice", role: "member" }, { id: "u-bob", login: "bob", displayName: "Bob", role: "admin" }];
const ROWS = [{ id: 1, at: "2026-12-12T10:00:00Z", actorId: "u-bob", subjectUserId: "u-alice", entityKind: "session", entityId: "s-1", action: "read",
  route: "/v1/sessions/{id}", reason: "incident 7", count: 1, actorLogin: "bob", actorDisplayName: "Bob", subjectLogin: "alice", subjectDisplayName: "‮Alice" }];

function open(path = "/admin/access-audit") {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/users") return json(200, { items: USERS });
    if (request.path === "/v1/access-audit") return json(200, { items: ROWS });
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/access-audit", element: <AdminAccessAuditPage /> }], path, api, { principal: testPrincipal("admin") });
  return { ...view, requests };
}

describe("admin access audit page", () => {
  it("names reader and owner in isolated text and shows the reason; it sends no reason itself", async () => {
    const { requests } = open();
    await screen.findByTestId("admin-access-audit-table");
    expect(screen.getByTestId("admin-access-audit-row-reader").textContent).toContain("Bob");
    expect(screen.getByTestId("admin-access-audit-row-owner").querySelector("bdi")).toBeTruthy();
    expect(screen.getByTestId("admin-access-audit-row-reason").textContent).toContain("incident 7");
    expect(requests.every((request) => !request.headers.get("X-Access-Reason-Encoded"))).toBe(true);
  });

  it("filters by owner through the address", async () => {
    const { router, requests } = open();
    await screen.findByTestId("admin-access-audit-table");
    const picker = screen.getByTestId("admin-access-audit-subject-select") as HTMLSelectElement;
    await waitFor(() => expect(picker.options.length).toBeGreaterThan(1));
    await userEvent.selectOptions(picker, "u-alice");
    await waitFor(() => expect(requests.filter((request) => request.path === "/v1/access-audit").at(-1)?.query.get("subject")).toBe("u-alice"));
    expect(new URLSearchParams(router.state.location.search).get("subject")).toBe("u-alice");
  });
});
