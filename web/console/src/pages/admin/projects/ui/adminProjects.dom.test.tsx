// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { apiError, fakeApi, json, type FakeHandler, type SeenRequest } from "@/shared/api/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminProjectsPage } from "./AdminProjectsPage";
import { AdminProjectDetailPage } from "./AdminProjectDetailPage";

useDom(1280);

const PROJECTS = [
  { id: "apollo", name: "Apollo", kind: "project", restricted: true, revision: 1 },
  { id: "zephyr", name: "Zephyr", kind: "project", restricted: false, revision: 1 },
];
const USERS = [
  { id: "u-admin", login: "admin", displayName: "Admin", role: "admin" },
  { id: "u-carol", login: "carol", displayName: "Carol", role: "member" },
  { id: "u-dave", login: "dave", displayName: "Dave", role: "viewer", disabledAt: "2026-12-01T10:00:00Z" },
  { id: "u-erin", login: "erin", displayName: "Erin", role: "member" },
];

/** GET /v1/projects as the server answers it: q (id or name), access, limit/offset, total before paging. */
function serveProjects(query: URLSearchParams, projects: readonly (typeof PROJECTS)[number][] = PROJECTS) {
  const q = (query.get("q") ?? "").toLowerCase();
  const access = query.get("access");
  const matching = projects
    .filter((project) => !q || project.id.includes(q) || project.name.toLowerCase().includes(q))
    .filter((project) => !access || (access === "restricted") === project.restricted);
  const offset = Number(query.get("offset") ?? 0);
  const limit = query.has("limit") ? Number(query.get("limit")) : matching.length;
  return json(200, { items: matching.slice(offset, offset + limit), total: matching.length });
}

interface Members { restricted: boolean; items: { userId: string; login: string; role: string }[] }

function open(path: string, members: Members, extra: FakeHandler = () => undefined) {
  const { api, requests } = fakeApi((request: SeenRequest) => {
    const answer = extra(request);
    if (answer) return answer;
    if (request.path === "/v1/projects" && request.method === "GET") return serveProjects(request.query);
    if (request.path === "/v1/users") return json(200, { items: USERS, total: USERS.length });
    const project = PROJECTS.find((item) => request.path.startsWith(`/v1/projects/${item.id}`));
    if (!project) return undefined;
    if (request.method === "GET" && request.path === `/v1/projects/${project.id}`) return json(200, project);
    if (request.method === "GET" && request.path.endsWith("/members")) return json(200, { projectId: project.id, ...members });
    const member = /\/members\/([^/]+)$/.exec(request.path)?.[1];
    if (request.method === "PUT" && member) {
      const role = (request.body as { role: string }).role;
      const login = USERS.find((user) => user.id === member)?.login ?? member;
      const existing = members.items.find((item) => item.userId === member);
      if (existing) existing.role = role;
      else members.items.push({ userId: member, login, role });
      members.restricted = true;
      return json(existing ? 200 : 201, { projectId: project.id, userId: member, login, role });
    }
    if (request.method === "DELETE" && member) {
      members.items = members.items.filter((item) => item.userId !== member);
      return new Response(null, { status: 204 });
    }
    if (request.method === "PUT" && request.path.endsWith("/access")) {
      const restricted = (request.body as { restricted: boolean }).restricted;
      if (!restricted && members.items.length > 0) return apiError(409, "conflict");
      members.restricted = restricted;
      return json(200, { projectId: project.id, restricted, items: members.items });
    }
    return undefined;
  });
  const view = renderRoutes([
    { path: "/admin/projects", element: <AdminProjectsPage /> },
    { path: "/admin/projects/:id", element: <AdminProjectDetailPage /> },
  ], path, api, { principal: testPrincipal("admin") });
  return { ...view, requests };
}

describe("admin projects list", () => {
  it("shows the restriction state and filters by access on the server through the URL", async () => {
    const { router, requests } = open("/admin/projects", { restricted: false, items: [] });
    await screen.findByTestId("admin-projects-table");
    expect(screen.getAllByTestId("admin-projects-row-access").map((cell) => cell.textContent)).toEqual(["Members only", "Open"]);
    await userEvent.selectOptions(screen.getByTestId("admin-projects-access-select"), "open");
    expect(screen.getAllByTestId("admin-projects-row-link").map((link) => link.textContent)).toEqual(["Zephyr"]);
    expect(new URLSearchParams(router.state.location.search).get("access")).toBe("open");
    expect(screen.getByTestId("admin-projects-count").dataset.total).toBe("1");
    const filtered = requests.filter((request) => request.path === "/v1/projects" && request.query.has("access"));
    expect(filtered.map((request) => request.query.get("access"))).toEqual(["open"]);
  });

  it("searches on the server after typing stops and shows N of M", async () => {
    const { requests } = open("/admin/projects", { restricted: false, items: [] });
    await screen.findByTestId("admin-projects-table");
    expect(screen.getByTestId("admin-projects-count").textContent).toBe("Showing 2 of 2");
    await userEvent.type(screen.getByTestId("admin-projects-search-input"), "zep");
    await waitFor(() => expect(screen.getAllByTestId("admin-projects-row-link").map((link) => link.textContent)).toEqual(["Zephyr"]));
    const searches = requests.filter((request) => request.path === "/v1/projects" && request.query.has("q"));
    // Debounced: one search for the whole word, not one per keystroke.
    expect(searches.map((request) => request.query.get("q"))).toEqual(["zep"]);
  });

  it("turns rows into cards on a phone", async () => {
    setViewport(375);
    open("/admin/projects", { restricted: false, items: [] });
    expect((await screen.findByTestId("admin-projects-table")).querySelector("table")).toBeNull();
    setViewport(1280);
  });
});

describe("admin project detail", () => {
  it("adds the first member of an open project only after saying it restricts the project", async () => {
    const members: Members = { restricted: false, items: [] };
    const { requests } = open("/admin/projects/zephyr", members);
    expect((await screen.findByTestId("admin-project-access-state")).dataset.access).toBe("open");
    await screen.findByTestId("admin-project-members-empty");
    const picker = screen.getByTestId("admin-project-add-user-select") as HTMLSelectElement;
    await waitFor(() => expect(picker.options.length).toBe(5));
    await userEvent.selectOptions(picker, "u-carol");
    await userEvent.selectOptions(screen.getByTestId("admin-project-add-role-select"), "maintainer");
    await userEvent.click(screen.getByTestId("admin-project-add-btn"));
    expect(screen.getByTestId("admin-project-add-dialog").textContent).toContain("Carol");
    expect(screen.getByTestId("admin-project-add-consequence").textContent).toContain("loses access");
    expect(requests.some((request) => request.method === "PUT")).toBe(false);
    await userEvent.click(screen.getByTestId("admin-project-add-confirm-btn"));
    await screen.findByTestId("admin-project-members-table");
    expect(requests.find((request) => request.method === "PUT")).toMatchObject({ path: "/v1/projects/zephyr/members/u-carol", body: { role: "maintainer" } });
    expect(screen.getByTestId("admin-project-access-state").dataset.access).toBe("restricted");
    // A member is not offered again.
    expect([...(screen.getByTestId("admin-project-add-user-select") as HTMLSelectElement).options].map((option) => option.value)).not.toContain("u-carol");
  });

  it("marks a disabled member, and keeps a disabled account addable with a hint that access starts when it is enabled", async () => {
    const members: Members = { restricted: true, items: [{ userId: "u-dave", login: "dave", role: "viewer" }] };
    open("/admin/projects/apollo", members);
    await screen.findByTestId("admin-project-members-table");
    expect(screen.getAllByTestId("admin-project-member-disabled")).toHaveLength(1);
    expect(screen.getByTestId("admin-project-member-disabled").textContent).toBe("Disabled");
    const picker = screen.getByTestId("admin-project-add-user-select") as HTMLSelectElement;
    expect(screen.queryByTestId("admin-project-add-disabled-hint")).toBeNull();
    // The member left the picker; the other accounts are enabled and carry no mark.
    expect([...picker.options].some((option) => option.textContent?.includes("Disabled"))).toBe(false);
  });

  it("offers a disabled non-member, marked, with the hint once picked", async () => {
    open("/admin/projects/apollo", { restricted: true, items: [] });
    await screen.findByTestId("admin-project-add-form");
    const picker = await screen.findByTestId("admin-project-add-user-select") as HTMLSelectElement;
    await waitFor(() => expect([...picker.options].map((option) => option.value)).toContain("u-dave"));
    const dave = [...picker.options].find((option) => option.value === "u-dave");
    expect(dave?.textContent).toContain("Disabled");
    expect(dave?.disabled).toBe(false);
    await userEvent.selectOptions(picker, "u-dave");
    expect(screen.getByTestId("admin-project-add-disabled-hint").textContent).toContain("access starts then");
    expect((screen.getByTestId("admin-project-add-btn") as HTMLButtonElement).disabled).toBe(false);
  });

  it("changes a project role and removes a member after confirmations naming them", async () => {
    const members: Members = { restricted: true, items: [{ userId: "u-dave", login: "dave", role: "viewer" }] };
    const { requests } = open("/admin/projects/apollo", members);
    await screen.findByTestId("admin-project-members-table");
    await userEvent.selectOptions(screen.getByTestId("admin-project-member-role-select"), "member");
    const roleDialog = screen.getByTestId("admin-project-role-dialog");
    expect(roleDialog.textContent).toContain("Dave");
    expect(screen.getByTestId("admin-project-role-consequence").textContent).toContain("From Viewer to Member");
    expect(roleDialog.textContent).toContain("A global viewer stays read-only whatever the project role");
    expect(roleDialog.textContent).toContain("a maintainer also manages its access and members");
    await userEvent.click(screen.getByTestId("admin-project-role-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("admin-project-member-role").dataset.role).toBe("member"));
    await userEvent.click(screen.getByTestId("admin-project-member-remove-btn"));
    expect(screen.getByTestId("admin-project-remove-consequence").textContent).toContain("stays restricted");
    await userEvent.click(screen.getByTestId("admin-project-remove-confirm-btn"));
    await screen.findByTestId("admin-project-members-empty");
    expect(requests.some((request) => request.method === "DELETE" && request.path === "/v1/projects/apollo/members/u-dave")).toBe(true);
  });

  it("a refused change keeps the dialog open with the error, and the row shows it after cancel", async () => {
    const members: Members = { restricted: true, items: [{ userId: "u-dave", login: "dave", role: "viewer" }] };
    open("/admin/projects/apollo", members, (request) => request.method === "DELETE" ? apiError(403, "forbidden") : undefined);
    await screen.findByTestId("admin-project-members-table");
    await userEvent.click(screen.getByTestId("admin-project-member-remove-btn"));
    await userEvent.click(screen.getByTestId("admin-project-remove-confirm-btn"));
    expect(await screen.findByTestId("admin-project-remove-dialog-error")).toBeTruthy();
    expect(screen.getByTestId("admin-project-remove-dialog")).toBeTruthy();
    const table = screen.getByTestId("admin-project-members-table");
    expect(within(table).queryByTestId("admin-project-member-error")).toBeNull();
    await userEvent.click(screen.getByTestId("admin-project-dialog-cancel-btn"));
    expect(within(table).getByTestId("admin-project-member-error")).toBeTruthy();
    expect(screen.queryByTestId("admin-project-applied-notice")).toBeNull();
  });

  it("a change applied whose re-read fails closes the dialog, says it was applied and offers a reload", async () => {
    const members: Members = { restricted: true, items: [{ userId: "u-dave", login: "dave", role: "viewer" }] };
    let failReads = false;
    const { requests } = open("/admin/projects/apollo", members, (request) => {
      if (request.method === "DELETE") failReads = true;
      return failReads && request.method === "GET" && request.path.endsWith("/members") ? apiError(503, "unavailable") : undefined;
    });
    await screen.findByTestId("admin-project-members-table");
    await userEvent.click(screen.getByTestId("admin-project-member-remove-btn"));
    await userEvent.click(screen.getByTestId("admin-project-remove-confirm-btn"));
    const notice = await screen.findByTestId("admin-project-applied-notice");
    expect(notice.textContent).toContain("The change was made");
    expect(screen.queryByTestId("admin-project-remove-dialog")).toBeNull();
    failReads = false;
    await userEvent.click(screen.getByTestId("admin-project-reload-btn"));
    await screen.findByTestId("admin-project-members-empty");
    expect(screen.queryByTestId("admin-project-applied-notice")).toBeNull();
    expect(requests.filter((request) => request.method === "DELETE")).toHaveLength(1);
  });

  it("asks before the first member on a fresh read, even when the page showed members", async () => {
    // The page read one member; someone removed it and reopened the project meanwhile.
    const members: Members = { restricted: true, items: [{ userId: "u-dave", login: "dave", role: "viewer" }] };
    const { requests } = open("/admin/projects/apollo", members);
    await screen.findByTestId("admin-project-members-table");
    members.items = [];
    members.restricted = false;
    const picker = screen.getByTestId("admin-project-add-user-select") as HTMLSelectElement;
    await waitFor(() => expect([...picker.options].map((option) => option.value)).toContain("u-carol"));
    await userEvent.selectOptions(picker, "u-carol");
    await userEvent.click(screen.getByTestId("admin-project-add-btn"));
    expect(await screen.findByTestId("admin-project-add-dialog")).toBeTruthy();
    expect(screen.getByTestId("admin-project-add-consequence").textContent).toContain("loses access");
    expect(requests.some((request) => request.method === "PUT")).toBe(false);
  });

  it("adds straight away when the fresh read shows members, and stops when that read fails", async () => {
    const members: Members = { restricted: true, items: [{ userId: "u-dave", login: "dave", role: "viewer" }] };
    let failReads = false;
    const { requests } = open("/admin/projects/apollo", members, (request) =>
      failReads && request.method === "GET" && request.path.endsWith("/members") ? apiError(503, "unavailable") : undefined);
    await screen.findByTestId("admin-project-members-table");
    const picker = screen.getByTestId("admin-project-add-user-select") as HTMLSelectElement;
    await waitFor(() => expect([...picker.options].map((option) => option.value)).toContain("u-carol"));
    failReads = true;
    await userEvent.selectOptions(picker, "u-carol");
    await userEvent.click(screen.getByTestId("admin-project-add-btn"));
    expect(await screen.findByTestId("admin-project-add-error")).toBeTruthy();
    expect(requests.some((request) => request.method === "PUT")).toBe(false);
    failReads = false;
    await userEvent.click(screen.getByTestId("admin-project-add-btn"));
    await waitFor(() => expect(requests.filter((request) => request.method === "PUT")).toHaveLength(1));
    expect(screen.queryByTestId("admin-project-add-dialog")).toBeNull();
  });

  it("labels administrators as already having access and global viewers as read-only", async () => {
    open("/admin/projects/apollo", { restricted: true, items: [] });
    const picker = await screen.findByTestId("admin-project-add-user-select") as HTMLSelectElement;
    await waitFor(() => expect(picker.options.length).toBe(5));
    const admin = [...picker.options].find((option) => option.value === "u-admin");
    const dave = [...picker.options].find((option) => option.value === "u-dave");
    expect(admin?.textContent).toContain("already has access");
    expect(admin?.disabled).toBe(true);
    expect(dave?.textContent).toContain("read-only");
    expect(dave?.disabled).toBe(false);
    expect(screen.getByTestId("admin-project-add-form").textContent).toContain("A global viewer stays read-only");
  });

  it("explains that a project with members cannot be reopened", async () => {
    const members: Members = { restricted: true, items: [{ userId: "u-dave", login: "dave", role: "viewer" }] };
    open("/admin/projects/apollo", members);
    await screen.findByTestId("admin-project-members-table");
    await userEvent.click(screen.getByTestId("admin-project-access-btn"));
    expect(screen.getByTestId("admin-project-access-consequence").textContent).toContain("remove them first");
    await userEvent.click(screen.getByTestId("admin-project-access-confirm-btn"));
    expect((await screen.findByTestId("admin-project-access-dialog-error")).textContent).toContain("still has members");
    expect(screen.getByTestId("admin-project-access-state").dataset.access).toBe("restricted");
  });

  it("restricts an open project after naming who loses access", async () => {
    const members: Members = { restricted: false, items: [] };
    const { requests } = open("/admin/projects/zephyr", members);
    await screen.findByTestId("admin-project-members-empty");
    await userEvent.click(screen.getByTestId("admin-project-access-btn"));
    expect(screen.getByTestId("admin-project-access-consequence").textContent).toContain("not a member or an administrator loses access");
    await userEvent.click(screen.getByTestId("admin-project-access-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-project-access-dialog")).toBeNull());
    expect(requests.find((request) => request.path === "/v1/projects/zephyr/access")?.body).toEqual({ restricted: true });
    expect(screen.getByTestId("admin-project-access-state").dataset.access).toBe("restricted");
  });

  it("names a bad address without a request", async () => {
    const { requests } = open("/admin/projects/..", { restricted: false, items: [] });
    expect(await screen.findByTestId("admin-project-invalid-address")).toBeTruthy();
    expect(requests).toHaveLength(0);
  });
});
