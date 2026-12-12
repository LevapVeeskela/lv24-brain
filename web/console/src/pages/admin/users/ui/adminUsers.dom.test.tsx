// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { act, screen, waitFor, within } from "@testing-library/react";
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

type ServerUser = { id: string; login: string; displayName: string; role: string; disabledAt?: string };

/** GET /v1/users as the server answers it: q (login or name), role, state, limit/offset, total before paging. */
function serveUsers(query: URLSearchParams, users: readonly ServerUser[] = USERS) {
  const q = (query.get("q") ?? "").toLowerCase();
  const role = query.get("role");
  const state = query.get("state");
  const matching = [...users]
    .filter((user) => !q || user.login.toLowerCase().includes(q) || user.displayName.toLowerCase().includes(q))
    .filter((user) => !role || user.role === role)
    .filter((user) => !state || (state === "disabled") === Boolean(user.disabledAt))
    .sort((a, b) => a.login.localeCompare(b.login));
  const offset = Number(query.get("offset") ?? 0);
  const limit = query.has("limit") ? Number(query.get("limit")) : matching.length;
  return json(200, { items: matching.slice(offset, offset + limit), total: matching.length });
}

function open(path: string, handler: FakeHandler, principal: Principal = ADMIN, users: readonly ServerUser[] = USERS) {
  const { api, requests } = fakeApi((request) => {
    const answer = handler(request);
    if (answer) return answer;
    if (request.method === "GET" && request.path === "/v1/users") return serveUsers(request.query, users);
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
    expect(await screen.findByTestId("admin-users-empty-filtered")).toBeTruthy();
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

describe("admin users: disabled accounts and paging", () => {
  const DISABLED = "2026-12-01T10:00:00Z";
  const withDave = USERS.map((user) => user.id === "u-dave" ? { ...user, disabledAt: DISABLED } : user);

  it("marks a disabled account, filters by state through the URL, and keeps old q/role bookmarks", async () => {
    const { router, requests } = open("/admin/users?role=viewer", () => undefined, ADMIN, withDave);
    await screen.findByTestId("admin-users-table");
    expect(rows()).toEqual(["dave"]);
    expect(screen.getByTestId("admin-users-row-disabled").textContent).toBe("Disabled");
    await userEvent.selectOptions(screen.getByTestId("admin-users-role-filter-select"), "");
    await userEvent.selectOptions(screen.getByTestId("admin-users-state-filter-select"), "enabled");
    await waitFor(() => expect(rows()).toEqual(["admin", "carol", "root"]));
    expect(new URLSearchParams(router.state.location.search).get("state")).toBe("enabled");
    expect(requests.filter((request) => request.path === "/v1/users").at(-1)?.query.get("state")).toBe("enabled");
    expect(screen.queryByTestId("admin-users-row-disabled")).toBeNull();
  });

  it("Back and Forward move the URL's filters into the list", async () => {
    const { router } = open("/admin/users?role=viewer", () => undefined, ADMIN, withDave);
    await screen.findByTestId("admin-users-table");
    expect(rows()).toEqual(["dave"]);
    await act(() => router.navigate("/admin/users?state=enabled&q=ca"));
    await waitFor(() => expect(rows()).toEqual(["carol"]));
    expect((screen.getByTestId("admin-users-search-input") as HTMLInputElement).value).toBe("ca");
    await act(() => router.navigate(-1));
    await waitFor(() => expect(rows()).toEqual(["dave"]));
    expect((screen.getByTestId("admin-users-role-filter-select") as HTMLSelectElement).value).toBe("viewer");
    await act(() => router.navigate(1));
    await waitFor(() => expect(rows()).toEqual(["carol"]));
  });

  it("limits the search input to what the address keeps", async () => {
    open("/admin/users", () => undefined);
    await screen.findByTestId("admin-users-table");
    expect(screen.getByTestId("admin-users-search-input").getAttribute("maxlength")).toBe("200");
  });

  it("disabling under state=enabled takes the row out and lowers the count", async () => {
    const { requests } = open("/admin/users?state=enabled", (request) => request.path === "/v1/users/u-carol/disable"
      ? json(200, { ...USERS[2], revision: 5, disabledAt: DISABLED }) : undefined, ADMIN, withDave);
    await screen.findByTestId("admin-users-table");
    expect(screen.getByTestId("admin-users-count").textContent).toBe("Showing 3 of 3");
    await userEvent.click(screen.getAllByTestId("admin-users-disable-btn")[0]!);
    await userEvent.click(screen.getByTestId("admin-users-disable-confirm-btn"));
    await waitFor(() => expect(rows()).toEqual(["admin", "root"]));
    expect(screen.getByTestId("admin-users-count").textContent).toBe("Showing 2 of 2");
    expect(requests.filter((request) => request.path === "/v1/users")).toHaveLength(1);
  });

  it("pages on the server and shows N of M from total", async () => {
    const many = Array.from({ length: 53 }, (_, index) => ({ id: `u-${index}`, login: `user${String(index).padStart(2, "0")}`, displayName: "", role: "member" }));
    const { requests } = open("/admin/users", () => undefined, ADMIN, many);
    await screen.findByTestId("admin-users-table");
    expect(rows()).toHaveLength(50);
    expect(screen.getByTestId("admin-users-count").textContent).toBe("Showing 50 of 53");
    await userEvent.click(screen.getByTestId("admin-users-load-more-btn"));
    await waitFor(() => expect(rows()).toHaveLength(53));
    expect(screen.getByTestId("admin-users-count").textContent).toBe("Showing 53 of 53");
    expect(requests.filter((request) => request.path === "/v1/users").map((request) => request.query.get("offset"))).toEqual(["0", "50"]);
  });

  it("an admin disables a member after a confirmation that says what happens and what stays; never on admin rows", async () => {
    const { requests } = open("/admin/users", (request) => request.path === "/v1/users/u-carol/disable"
      ? json(200, { ...USERS[2], revision: 5, disabledAt: DISABLED }) : undefined);
    await screen.findByTestId("admin-users-table");
    // Two member/viewer rows to act on; admin and root rows have no actions for an admin.
    expect(screen.getAllByTestId("admin-users-disable-btn")).toHaveLength(2);
    await userEvent.click(screen.getAllByTestId("admin-users-disable-btn")[0]!);
    const dialog = screen.getByTestId("admin-users-disable-dialog");
    expect(dialog.textContent).toContain("Carol");
    expect(screen.getByTestId("admin-users-state-consequence").textContent).toContain("Every sign-in of this user ends at once");
    expect(screen.getByTestId("admin-users-state-keeps").textContent).toContain("Nothing is deleted");
    expect(requests.some((request) => request.method === "POST")).toBe(false);
    await userEvent.click(screen.getByTestId("admin-users-disable-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-users-disable-dialog")).toBeNull());
    expect(requests.find((request) => request.method === "POST")).toMatchObject({ path: "/v1/users/u-carol/disable", body: { revision: 4 } });
    expect(screen.getByTestId("admin-users-row-disabled")).toBeTruthy();
    expect(screen.getByTestId("admin-users-status").textContent).toBe("Account disabled.");
  });

  it("a super-administrator can disable an admin but never their own row, and sees the last-superadmin refusal", async () => {
    open("/admin/users", (request) => request.method === "POST" ? apiError(409, "last_superadmin") : undefined, SUPERADMIN);
    await screen.findByTestId("admin-users-table");
    // admin, carol, dave: three; root (you) has none.
    expect(screen.getAllByTestId("admin-users-disable-btn")).toHaveLength(3);
    await userEvent.click(screen.getAllByTestId("admin-users-disable-btn")[0]!);
    await userEvent.click(screen.getByTestId("admin-users-disable-confirm-btn"));
    expect((await screen.findByTestId("admin-users-state-error")).dataset.refusal).toBe("adminUsers.refused.lastSuperadminDisable");
  });

  it("enables a disabled account and explains a refusal for your own account", async () => {
    const { requests } = open("/admin/users?q=dave", (request) => request.path === "/v1/users/u-dave/enable" ? apiError(403, "cannot_disable_self") : undefined, ADMIN, withDave);
    await screen.findByTestId("admin-users-table");
    await userEvent.click(screen.getByTestId("admin-users-enable-btn"));
    expect(screen.getByTestId("admin-users-state-consequence").textContent).toContain("sign-ins that disabling ended stay ended");
    await userEvent.click(screen.getByTestId("admin-users-enable-confirm-btn"));
    expect((await screen.findByTestId("admin-users-state-error")).dataset.refusal).toBe("adminUsers.refused.cannotDisableSelf");
    expect(requests.find((request) => request.method === "POST")?.path).toBe("/v1/users/u-dave/enable");
  });

  it("a stale disable reads the account again and asks again with its current state", async () => {
    let posts = 0;
    const { requests } = open("/admin/users?q=carol", (request) => {
      if (request.method === "POST") return posts++ === 0 ? apiError(409, "conflict") : json(200, { ...USERS[2], revision: 9, disabledAt: DISABLED });
      if (request.path === "/v1/users/u-carol") return json(200, { ...USERS[2], revision: 8 });
      return undefined;
    });
    await screen.findByTestId("admin-users-table");
    await userEvent.click(screen.getByTestId("admin-users-disable-btn"));
    await userEvent.click(screen.getByTestId("admin-users-disable-confirm-btn"));
    expect((await screen.findByTestId("admin-users-state-error")).dataset.refusal).toBe("adminUsers.refused.changedReloaded");
    await userEvent.click(screen.getByTestId("admin-users-disable-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-users-disable-dialog")).toBeNull());
    expect(requests.filter((request) => request.method === "POST").map((request) => request.body)).toEqual([{ revision: 4 }, { revision: 8 }]);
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
    expect(requests.some((request) => request.path.endsWith("/stats"))).toBe(false);
    await userEvent.click(screen.getByTestId("sessions-audit-gate-btn"));
    await screen.findByTestId("sessions-empty");
    expect(requests.find((request) => request.path === "/v1/sessions")?.query.get("user")).toBe("u-carol");
    expect(screen.getByTestId("sessions-audit-notice")).toBeTruthy();
    expect(screen.getByTestId("admin-user-graph-link").getAttribute("href")).toBe("/admin/graph?scope=user%3Au-carol");
  });

  const STATS = { records: { notes: 3, decisions: 1, attempts: 0, handoffs: 2 }, takeaways: 4, takeawaysProposed: 1, sessions: 6, sessionsSince: "2026-11-13T00:00:00Z", machines: 1 };

  it("reads another user's counts only after the admin confirms, asks for a reason when required", async () => {
    let reads = 0;
    const { requests } = open("/admin/users/u-carol", (request) => request.path === "/v1/users/u-carol/stats"
      ? (reads++ === 0 ? apiError(400, "access_reason_required") : json(200, STATS)) : detail(request));
    await screen.findByTestId("admin-user-facts");
    const stats = () => requests.filter((request) => request.path.endsWith("/stats"));
    expect(screen.getByTestId("admin-user-stats-audit-notice").textContent).toContain("audited private read");
    expect(stats()).toHaveLength(0);
    await userEvent.click(screen.getByTestId("admin-user-stats-show-btn"));
    await userEvent.type(await screen.findByTestId("admin-user-stats-reason-dialog-input"), "support case");
    await userEvent.click(screen.getByTestId("admin-user-stats-reason-dialog-confirm-btn"));
    expect((await screen.findByTestId("admin-user-stats-notes")).textContent).toContain("3");
    expect(stats()).toHaveLength(2);
    expect(stats()[1]?.headers.get("X-Access-Reason-Encoded")).toBe("support%20case");
    expect(screen.getByTestId("admin-user-stats-reason").textContent).toContain("support case");
  });

  it("keeps the reason dialog open (busy) through the read and the typed reason after a 5xx; focus returns to the heading", async () => {
    const answers: (() => Response)[] = [() => apiError(400, "access_reason_required"), () => apiError(500, "internal"), () => json(200, STATS)];
    let release: () => void = () => undefined;
    open("/admin/users/u-carol", (request) => {
      if (request.path !== "/v1/users/u-carol/stats") return detail(request);
      const answer = answers.shift() ?? (() => json(200, STATS));
      return answers.length === 0 ? new Promise<Response>((resolve) => { release = () => resolve(answer()); }) : answer();
    });
    await screen.findByTestId("admin-user-facts");
    await userEvent.click(screen.getByTestId("admin-user-stats-show-btn"));
    const input = await screen.findByTestId("admin-user-stats-reason-dialog-input");
    await userEvent.type(input, "support case");
    await userEvent.click(screen.getByTestId("admin-user-stats-reason-dialog-confirm-btn"));
    // The 500: the dialog stays with the failure and the typed reason.
    expect(await screen.findByTestId("admin-user-stats-error")).toBeTruthy();
    expect((screen.getByTestId("admin-user-stats-reason-dialog-input") as HTMLTextAreaElement).value).toBe("support case");
    await userEvent.click(screen.getByTestId("admin-user-stats-reason-dialog-confirm-btn"));
    // In flight: still mounted, busy.
    await waitFor(() => expect((screen.getByTestId("admin-user-stats-reason-dialog-confirm-btn") as HTMLButtonElement).disabled).toBe(true));
    expect(screen.getByTestId("admin-user-stats-reason-dialog-input")).toBeTruthy();
    await act(async () => { release(); });
    expect(await screen.findByTestId("admin-user-stats-notes")).toBeTruthy();
    expect(screen.queryByTestId("admin-user-stats-reason-dialog-input")).toBeNull();
    expect(document.activeElement?.id).toBe("admin-user-stats-title");
  });

  it("going from the own detail to another user's (same route, no remount) shows the gate and reads nothing", async () => {
    const { router, requests } = open("/admin/users/u-admin", (request) => {
      if (request.path === "/v1/users/u-admin") return json(200, USERS[0]);
      if (request.path === "/v1/users/u-admin/stats") return json(200, STATS);
      return detail(request);
    });
    await screen.findByTestId("admin-user-stats-machines");
    await act(() => router.navigate("/admin/users/u-carol"));
    expect(await screen.findByTestId("admin-user-stats-show-btn")).toBeTruthy();
    expect(screen.queryByTestId("admin-user-stats-counts")).toBeNull();
    expect(requests.filter((request) => request.path === "/v1/users/u-carol/stats")).toHaveLength(0);
  });

  it("explains a 503 audit_unavailable and offers a retry", async () => {
    open("/admin/users/u-carol", (request) => request.path === "/v1/users/u-carol/stats" ? apiError(503, "audit_unavailable") : detail(request));
    await screen.findByTestId("admin-user-facts");
    await userEvent.click(screen.getByTestId("admin-user-stats-show-btn"));
    expect((await screen.findByTestId("admin-user-stats-audit-unavailable")).textContent).toContain("could not record this read");
    expect(screen.getByTestId("admin-user-stats-retry-btn")).toBeTruthy();
  });

  it("reads the viewer's own counts at once, with no audit notice and no disable action", async () => {
    const own = { ...USERS[0] };
    const { requests } = open("/admin/users/u-admin", (request) => {
      if (request.path === "/v1/users/u-admin") return json(200, own);
      if (request.path === "/v1/users/u-admin/stats") return json(200, STATS);
      if (request.path === "/v1/machines") return json(200, { items: [] });
      return undefined;
    });
    expect((await screen.findByTestId("admin-user-stats-machines")).textContent).toContain("1");
    expect(requests.filter((request) => request.path.endsWith("/stats"))).toHaveLength(1);
    expect(screen.queryByTestId("admin-user-stats-audit-notice")).toBeNull();
    expect(screen.queryByTestId("admin-user-disable-btn")).toBeNull();
  });

  it("shows a disabled account as such and enables it from the detail page", async () => {
    const disabled = { ...carol, disabledAt: "2026-12-01T10:00:00Z" };
    const { requests } = open("/admin/users/u-carol", (request) => {
      if (request.path === "/v1/users/u-carol") return json(200, disabled);
      if (request.path === "/v1/users/u-carol/enable") return json(200, { ...carol, revision: 6 });
      return detail(request);
    });
    expect((await screen.findByTestId("admin-user-disabled")).textContent).toBe("Disabled");
    await userEvent.click(screen.getByTestId("admin-user-enable-btn"));
    await userEvent.click(screen.getByTestId("admin-users-enable-confirm-btn"));
    expect(await screen.findByTestId("admin-user-enabled")).toBeTruthy();
    expect(requests.find((request) => request.method === "POST")).toMatchObject({ path: "/v1/users/u-carol/enable", body: { revision: 4 } });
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
