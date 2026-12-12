// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminMachinesPage } from "./AdminMachinesPage";

useDom(1280);

const USERS = [
  { id: "u-admin", login: "admin", displayName: "Admin", role: "admin" },
  { id: "u-carol", login: "carol", displayName: "Carol", role: "member" },
  { id: "u-root", login: "root", displayName: "Root", role: "superadmin", disabledAt: "2026-12-01T10:00:00Z" },
];
const MACHINES = [
  { id: "m-1", userId: "u-carol", name: "laptop", status: "active", revision: 3 },
  { id: "m-2", userId: "u-root", name: "server", status: "active", revision: 1 },
  { id: "m-3", userId: "u-carol", name: "old", status: "revoked", revision: 2 },
  { id: "m-own", userId: "u-admin", name: "desk", status: "active", revision: 1 },
];

function open(path: string, extra: FakeHandler = () => undefined, machines = MACHINES) {
  const { api, requests } = fakeApi((request) => {
    const answer = extra(request);
    if (answer) return answer;
    if (request.path === "/v1/users") return json(200, { items: USERS });
    if (request.path === "/v1/machines") {
      const user = request.query.get("userId");
      return json(200, { items: machines.filter((machine) => !user || machine.userId === user) });
    }
    if (request.method === "POST" && request.path === "/v1/machines/m-1/revoke") return json(200, { ...MACHINES[0], status: "revoked", revision: 4 });
    if (request.method === "POST" && request.path === "/v1/machines/m-own/revoke") return json(200, { ...MACHINES[3], status: "revoked", revision: 2 });
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/machines", element: <AdminMachinesPage /> }], path, api, { principal: { ...testPrincipal("admin"), id: "u-admin" } });
  return { ...view, requests };
}

describe("admin machines page", () => {
  it("lists every user's machines; an admin cannot revoke a super-administrator's machine", async () => {
    open("/admin/machines");
    await screen.findByTestId("admin-machines-table");
    await waitFor(() => expect(screen.getAllByTestId("admin-machines-row-owner").map((link) => link.textContent)).toEqual(["Carol", "Root", "Carol", "Admin"]));
    // Carol's active machine and the admin's own machine.
    expect(screen.getAllByTestId("admin-machines-revoke-btn")).toHaveLength(2);
    expect(screen.getByTestId("admin-machines-row-superadmin-only")).toBeTruthy();
  });

  it("marks a disabled owner in the owner column and in the owner filter", async () => {
    open("/admin/machines");
    await screen.findByTestId("admin-machines-table");
    await waitFor(() => expect(screen.getAllByTestId("admin-machines-row-owner-disabled")).toHaveLength(1));
    const picker = screen.getByTestId("admin-machines-user-select") as HTMLSelectElement;
    await waitFor(() => expect(picker.options.length).toBe(4));
    expect([...picker.options].find((option) => option.value === "u-root")?.textContent).toBe("Root (root) — Disabled");
    expect([...picker.options].find((option) => option.value === "u-carol")?.textContent).toBe("Carol (carol)");
  });

  it("filters by owner through the address", async () => {
    const { router, requests } = open("/admin/machines");
    await screen.findByTestId("admin-machines-table");
    const picker = screen.getByTestId("admin-machines-user-select") as HTMLSelectElement;
    await waitFor(() => expect(picker.options.length).toBe(4));
    await userEvent.selectOptions(picker, "u-root");
    await waitFor(() => expect(requests.filter((request) => request.path === "/v1/machines").at(-1)?.query.get("userId")).toBe("u-root"));
    expect(new URLSearchParams(router.state.location.search).get("user")).toBe("u-root");
  });

  it("revokes after a confirmation that says what revocation does and that it is final", async () => {
    const { requests } = open("/admin/machines?user=u-carol");
    await userEvent.click(await screen.findByTestId("admin-machines-revoke-btn"));
    const dialog = screen.getByTestId("admin-machines-revoke-dialog");
    expect(dialog.textContent).toContain("laptop");
    expect(screen.getByTestId("admin-machines-revoke-consequence").textContent).toContain("every token bound to it");
    expect(screen.getByTestId("admin-machines-revoke-final").textContent).toContain("cannot be enrolled again");
    await userEvent.click(screen.getByTestId("admin-machines-revoke-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-machines-revoke-dialog")).toBeNull());
    expect(requests.find((request) => request.method === "POST")?.query.get("revision")).toBe("3");
    expect(screen.queryByTestId("admin-machines-revoke-btn")).toBeNull();
  });

  it("revokes the own machine with the own-machine text: it can be enrolled again", async () => {
    const { requests } = open("/admin/machines?user=u-admin");
    await userEvent.click(await screen.findByTestId("admin-machines-revoke-btn"));
    const final = screen.getByTestId("admin-machines-revoke-final").textContent ?? "";
    expect(final).toContain("you can enrol it again");
    expect(final).not.toContain("cannot be enrolled again");
    await userEvent.click(screen.getByTestId("admin-machines-revoke-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-machines-revoke-dialog")).toBeNull());
    expect(requests.some((request) => request.method === "POST" && request.path === "/v1/machines/m-own/revoke")).toBe(true);
  });

  it("a stale revoke reads the list again and keeps the dialog open with the machine as it is now", async () => {
    const machines = MACHINES.map((machine) => ({ ...machine }));
    const { requests } = open("/admin/machines?user=u-carol", (request) => {
      if (request.method !== "POST") return undefined;
      const laptop = machines[0]!;
      laptop.name = "laptop renamed";
      laptop.revision = 7;
      return apiError(409, "conflict");
    }, machines);
    await userEvent.click(await screen.findByTestId("admin-machines-revoke-btn"));
    await userEvent.click(screen.getByTestId("admin-machines-revoke-confirm-btn"));
    const notice = await screen.findByTestId("admin-machines-revoke-error");
    expect(notice.dataset.refusal).toBe("changed");
    expect(screen.getByTestId("admin-machines-revoke-dialog").textContent).toContain("laptop renamed");
    expect(requests.filter((request) => request.path === "/v1/machines")).toHaveLength(2);
    await userEvent.click(screen.getByTestId("admin-machines-revoke-confirm-btn"));
    await waitFor(() => expect(requests.filter((request) => request.method === "POST").map((request) => request.query.get("revision"))).toEqual(["3", "7"]));
  });

  it("keeps the dialog open with the server's refusal", async () => {
    open("/admin/machines?user=u-carol", (request) => request.method === "POST" ? apiError(403, "forbidden") : undefined);
    await userEvent.click(await screen.findByTestId("admin-machines-revoke-btn"));
    await userEvent.click(screen.getByTestId("admin-machines-revoke-confirm-btn"));
    expect(await screen.findByTestId("admin-machines-revoke-error")).toBeTruthy();
    expect(screen.getByTestId("admin-machines-revoke-dialog")).toBeTruthy();
  });

  it("refuses a malformed owner in the address without a request", async () => {
    const { requests } = open("/admin/machines?user=..%2Fx");
    expect(await screen.findByTestId("admin-machines-invalid-address")).toBeTruthy();
    expect(requests.filter((request) => request.path === "/v1/machines")).toHaveLength(0);
  });
});
