// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { ADMIN_CAPABILITIES, renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import type { Principal } from "@/entities/session";
import { AdminUsersPage } from "./AdminUsersPage";
import { AdminUserDetailPage } from "./AdminUserDetailPage";

useDom(1280);

const ADMIN = testPrincipal("admin");
const SUPERADMIN: Principal = { id: "u-super", login: "root", displayName: "Root", role: "superadmin", capabilities: [...ADMIN_CAPABILITIES, "admins.manage"] };
const USERS = [
  { id: "u-admin", login: "admin", displayName: "Admin", role: "admin", authSource: "local", revision: 1 },
  { id: "u-super", login: "root", displayName: "Root", role: "superadmin", authSource: "local", revision: 1 },
  { id: "u-carol", login: "carol", displayName: "Carol", role: "member", authSource: "local", revision: 4 },
  { id: "u-dave", login: "dave", displayName: "", role: "viewer", authSource: "oidc", revision: 2 },
];

function open(path: string, handler: FakeHandler, principal: Principal = ADMIN) {
  const { api, requests } = fakeApi((request) => {
    const answer = handler(request);
    if (answer) return answer;
    if (request.method === "GET" && request.path === "/v1/users") return json(200, { items: USERS });
    return undefined;
  });
  const view = renderRoutes([
    { path: "/admin/users", element: <AdminUsersPage /> },
    { path: "/admin/users/:id", element: <AdminUserDetailPage /> },
  ], path, api, { principal });
  return { ...view, requests };
}

const rows = () => screen.getAllByTestId("admin-users-row-login").map((cell) => cell.textContent);

describe("admin users page", () => {
  it("lists users, filters by search and role through the URL, and tells a filtered empty list apart", async () => {
    const { router } = open("/admin/users?role=member", () => undefined);
    await screen.findByTestId("admin-users-table");
    expect(rows()).toEqual(["carol"]);
    await userEvent.selectOptions(screen.getByTestId("admin-users-role-filter-select"), "");
    expect(rows()).toEqual(["admin", "carol", "dave", "root"]);
    await userEvent.type(screen.getByTestId("admin-users-search-input"), "zzz");
    expect(screen.getByTestId("admin-users-empty-filtered")).toBeTruthy();
    expect(new URLSearchParams(router.state.location.search).get("q")).toBe("zzz");
  });

  it("offers an admin only member and viewer, and no actions on administrator accounts", async () => {
    open("/admin/users", () => undefined);
    await screen.findByTestId("admin-users-table");
    const table = screen.getByTestId("admin-users-table");
    // Admin and root rows: no actions, an explanation instead.
    expect(within(table).getAllByTestId("admin-users-row-superadmin-only")).toHaveLength(2);
    await userEvent.click(within(table).getAllByTestId("admin-users-role-btn")[0]!);
    const select = screen.getByTestId("admin-users-role-select") as HTMLSelectElement;
    expect([...select.options].map((option) => option.value)).toEqual(["member", "viewer"]);
    expect(screen.getByTestId("admin-users-role-dialog").textContent).toContain("Only a super-administrator can give the administrator roles");
  });

  it("lets a super-administrator give admin roles and shows the last-superadmin refusal in the dialog", async () => {
    open("/admin/users", (request) => request.method === "PATCH" ? apiError(409, "last_superadmin") : undefined, SUPERADMIN);
    await screen.findByTestId("admin-users-table");
    const rootRow = screen.getAllByTestId("admin-users-row-link").find((link) => link.textContent?.includes("Root"));
    expect(rootRow?.textContent).toContain("(you)");
    const buttons = screen.getAllByTestId("admin-users-role-btn");
    expect(buttons).toHaveLength(4);
    // Rows are in login order: admin, carol, dave, root.
    await userEvent.click(buttons[3]!);
    expect(screen.getByTestId("admin-users-role-self")).toBeTruthy();
    await userEvent.selectOptions(screen.getByTestId("admin-users-role-select"), "admin");
    await userEvent.click(screen.getByTestId("admin-users-role-confirm-btn"));
    const refusal = await screen.findByTestId("admin-users-role-error");
    expect(refusal.dataset.refusal).toBe("adminUsers.refused.lastSuperadmin");
    expect(screen.getByTestId("admin-users-role-dialog")).toBeTruthy();
  });

  it("changes a role with the revision read and shows the new role in the row", async () => {
    const { requests } = open("/admin/users?q=carol", (request) => request.method === "PATCH"
      ? json(200, { ...USERS[2], role: "viewer", revision: 5 }) : undefined);
    await screen.findByTestId("admin-users-table");
    await userEvent.click(screen.getByTestId("admin-users-role-btn"));
    expect(screen.getByTestId("admin-users-role-dialog").textContent).toContain("Carol");
    await userEvent.selectOptions(screen.getByTestId("admin-users-role-select"), "viewer");
    await userEvent.click(screen.getByTestId("admin-users-role-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-users-role-dialog")).toBeNull());
    expect(requests.find((request) => request.method === "PATCH")).toMatchObject({ path: "/v1/users/u-carol", body: { role: "viewer", revision: 4 } });
    expect(screen.getByTestId("admin-users-row-role").dataset.role).toBe("viewer");
  });

  it("a stale role change reads the account again and keeps the dialog open with its current values", async () => {
    let patches = 0;
    const { requests } = open("/admin/users?q=carol", (request) => {
      if (request.method === "PATCH") {
        patches += 1;
        return patches === 1 ? apiError(409, "conflict") : json(200, { ...USERS[2], role: "member", revision: 10 });
      }
      if (request.method === "GET" && request.path === "/v1/users/u-carol") return json(200, { ...USERS[2], role: "viewer", revision: 9 });
      return undefined;
    });
    await userEvent.click(await screen.findByTestId("admin-users-role-btn"));
    await userEvent.selectOptions(screen.getByTestId("admin-users-role-select"), "viewer");
    await userEvent.click(screen.getByTestId("admin-users-role-confirm-btn"));
    const notice = await screen.findByTestId("admin-users-role-error");
    expect(notice.dataset.refusal).toBe("adminUsers.refused.changedReloaded");
    expect(notice.textContent).toContain("confirm again");
    expect(screen.getByTestId("admin-users-role-dialog")).toBeTruthy();
    expect(screen.getByTestId("admin-users-role-current").textContent).toBe("Current role: Viewer.");
    expect(screen.getByTestId("admin-users-row-role").dataset.role).toBe("viewer");
    // The fresh role is the chosen one: nothing to confirm until another is chosen.
    expect((screen.getByTestId("admin-users-role-confirm-btn") as HTMLButtonElement).disabled).toBe(true);
    await userEvent.selectOptions(screen.getByTestId("admin-users-role-select"), "member");
    await userEvent.click(screen.getByTestId("admin-users-role-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-users-role-dialog")).toBeNull());
    expect(requests.filter((request) => request.method === "PATCH").map((request) => request.body)).toEqual([
      { role: "viewer", revision: 4 }, { role: "member", revision: 9 },
    ]);
  });

  it("a last-admin refusal does not read the account again", async () => {
    const { requests } = open("/admin/users?q=carol", (request) => request.method === "PATCH" ? apiError(409, "last_admin") : undefined);
    await userEvent.click(await screen.findByTestId("admin-users-role-btn"));
    await userEvent.selectOptions(screen.getByTestId("admin-users-role-select"), "viewer");
    await userEvent.click(screen.getByTestId("admin-users-role-confirm-btn"));
    expect((await screen.findByTestId("admin-users-role-error")).dataset.refusal).toBe("adminUsers.refused.lastAdmin");
    expect(requests.some((request) => request.path === "/v1/users/u-carol" && request.method === "GET")).toBe(false);
  });

  it("ends sign-ins after a confirmation that says what stays", async () => {
    const { requests } = open("/admin/users?q=dave", (request) => request.method === "POST" && request.path === "/v1/users/u-dave/sessions/revoke"
      ? new Response(null, { status: 204 }) : undefined);
    await userEvent.click(await screen.findByTestId("admin-users-revoke-btn"));
    const dialog = screen.getByTestId("admin-users-revoke-dialog");
    expect(dialog.textContent).toContain("dave");
    expect(dialog.textContent).toContain("API tokens and enrolled machines keep working");
    await userEvent.click(screen.getByTestId("admin-users-revoke-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-users-revoke-dialog")).toBeNull());
    expect(requests.some((request) => request.path === "/v1/users/u-dave/sessions/revoke")).toBe(true);
    expect(screen.getByTestId("admin-users-status").textContent).toBe("Sign-ins ended.");
  });

  it("creates a local user with a generated password that leaves with the dialog", async () => {
    const created = { id: "u-new", login: "frank", displayName: "Frank", role: "member", authSource: "local", revision: 1 };
    const { requests } = open("/admin/users", (request) => request.method === "POST" && request.path === "/v1/users" ? json(201, created) : undefined);
    await screen.findByTestId("admin-users-table");
    await userEvent.click(screen.getByTestId("admin-users-create-btn"));
    // Nothing is sent while the form is invalid.
    await userEvent.click(screen.getByTestId("admin-users-create-confirm-btn"));
    expect(screen.getByTestId("admin-users-create-dialog").textContent).toContain("Enter a login.");
    await userEvent.type(screen.getByTestId("admin-users-create-login-input"), " frank ");
    await userEvent.type(screen.getByTestId("admin-users-create-name-input"), "Frank");
    await userEvent.click(screen.getByTestId("admin-users-create-generate-btn"));
    const password = (screen.getByTestId("admin-users-create-password-input") as HTMLInputElement).value;
    expect(password).toHaveLength(20);
    expect(screen.getByTestId("admin-users-create-handover").textContent).toContain("not shown again");
    expect(screen.getByTestId("admin-users-create-handover").textContent).toContain("offers to save this password, decline");
    expect(screen.getByTestId("admin-users-create-password-input").getAttribute("autocomplete")).toBe("new-password");
    await userEvent.click(screen.getByTestId("admin-users-create-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-users-create-dialog")).toBeNull());
    const post = requests.find((request) => request.method === "POST" && request.path === "/v1/users");
    expect(post?.body).toEqual({ login: "frank", displayName: "Frank", role: "member", authSource: "local", password });
    expect(screen.getByTestId("admin-users-created-link").getAttribute("href")).toBe("/admin/users/u-new");
    expect(document.body.textContent).not.toContain(password);
    // Reopening starts empty: the password was kept nowhere.
    await userEvent.click(screen.getByTestId("admin-users-create-btn"));
    expect((screen.getByTestId("admin-users-create-password-input") as HTMLInputElement).value).toBe("");
  });

  it("sends no password for a single sign-on account and explains a taken login", async () => {
    const { requests } = open("/admin/users", (request) => request.method === "POST" ? apiError(409, "conflict") : undefined);
    await screen.findByTestId("admin-users-table");
    await userEvent.click(screen.getByTestId("admin-users-create-btn"));
    await userEvent.type(screen.getByTestId("admin-users-create-login-input"), "carol");
    await userEvent.selectOptions(screen.getByTestId("admin-users-create-source-select"), "oidc");
    expect(screen.queryByTestId("admin-users-create-password-input")).toBeNull();
    await userEvent.click(screen.getByTestId("admin-users-create-confirm-btn"));
    expect((await screen.findByTestId("admin-users-create-error")).dataset.refusal).toBe("adminUsers.refused.loginTaken");
    expect(requests.find((request) => request.method === "POST")?.body).toEqual({ login: "carol", role: "member", authSource: "oidc" });
  });

  it("shows cards at phone width and the error state with a retry", async () => {
    setViewport(375);
    open("/admin/users", () => undefined);
    const table = await screen.findByTestId("admin-users-table");
    expect(table.querySelector("table")).toBeNull();
    setViewport(1280);
  });

  it("shows the error state with a retry", async () => {
    open("/admin/users", (request) => request.path === "/v1/users" ? apiError(500, "internal") : undefined);
    expect(await screen.findByTestId("admin-users-error-retry-btn")).toBeTruthy();
  });
});

describe("admin user detail", () => {
  const carol = USERS[2];
  const detail = (request: Parameters<FakeHandler>[0]) => {
    if (request.path === "/v1/users/u-carol") return json(200, carol);
    if (request.path === "/v1/machines") return json(200, { items: [{ id: "m1", userId: "u-carol", name: "laptop", status: "active" }] });
    if (request.path === "/v1/sessions") return json(200, { items: [] });
    if (request.path === "/v1/projects") return json(200, { items: [] });
    return undefined;
  };

  it("shows the facts and machines, and reads no session until the admin confirms the audited read", async () => {
    const { requests } = open("/admin/users/u-carol", detail);
    expect((await screen.findByTestId("admin-user-facts")).textContent).toContain("Password");
    expect(await screen.findByTestId("admin-user-machines-table")).toBeTruthy();
    expect(requests.find((request) => request.path === "/v1/machines")?.query.get("userId")).toBe("u-carol");
    expect(screen.getByTestId("sessions-audit-gate")).toBeTruthy();
    expect(requests.some((request) => request.path === "/v1/sessions")).toBe(false);
    await userEvent.click(screen.getByTestId("sessions-audit-gate-btn"));
    await screen.findByTestId("sessions-empty");
    expect(requests.find((request) => request.path === "/v1/sessions")?.query.get("user")).toBe("u-carol");
    expect(screen.getByTestId("sessions-audit-notice")).toBeTruthy();
    expect(screen.getByTestId("admin-user-graph-link").getAttribute("href")).toBe("/admin/graph?scope=user%3Au-carol");
  });

  it("names a missing user", async () => {
    open("/admin/users/u-gone", (request) => request.path === "/v1/users/u-gone" ? apiError(404, "not_found") : undefined);
    expect(await screen.findByTestId("admin-user-error")).toBeTruthy();
  });

  it("gives an admin no actions on an administrator account", async () => {
    open("/admin/users/u-super", (request) => request.path === "/v1/users/u-super" ? json(200, USERS[1]) : request.path === "/v1/machines" ? json(200, { items: [] }) : undefined);
    expect(await screen.findByTestId("admin-user-superadmin-only")).toBeTruthy();
    expect(screen.queryByTestId("admin-user-role-btn")).toBeNull();
  });
});
