import { describe, expect, it } from "vitest";
import type { AccessPrincipal } from "./capabilities";
import { canOpen, groupMenu, menuFor } from "./menu";
import { ROUTES, routeById } from "./routes";

// Fixtures: what the server returns per role (internal/domain/capability.go).
const viewer: AccessPrincipal = { role: "viewer", capabilities: ["records.read_shared", "machines.read_own", "machines.manage_own"] };
const member: AccessPrincipal = {
  role: "member",
  capabilities: ["records.read_shared", "records.read_own_private", "records.write", "records.share_own", "machines.read_own", "machines.manage_own", "exchange.export_own", "datasets.own"],
};
const admin: AccessPrincipal = {
  role: "admin",
  capabilities: [...member.capabilities, "records.read_others_private", "users.manage", "projects.manage", "connectors.run", "audit.read", "settings.read"],
};
const superadmin: AccessPrincipal = {
  role: "superadmin",
  capabilities: [...admin.capabilities, "admins.manage", "settings.manage", "datasets.run", "userdata.delete", "exchange.export", "exchange.import"],
};

const MINE = ["/", "/sessions", "/knowledge", "/takeaways", "/inbox", "/graph", "/machines", "/tokens", "/access", "/account"];
const ADMIN = ["/admin/users", "/admin/machines", "/admin/projects", "/admin/sessions", "/admin/graph", "/admin/audit", "/admin/access-audit", "/admin/logs", "/admin/capture", "/admin/health"];
const SUPER = ["/admin/settings", "/admin/datasets", "/admin/exchange"];

const paths = (principal: AccessPrincipal | null) => menuFor(principal).map((item) => item.path);

describe("access-to-menu mapping", () => {
  it("shows §5.1 to a viewer and a member, nothing more", () => {
    expect(paths(viewer)).toEqual(MINE);
    expect(paths(member)).toEqual(MINE);
  });

  it("adds §5.2 for an admin", () => {
    expect(paths(admin)).toEqual([...MINE, ...ADMIN]);
  });

  it("adds §5.3 for a superadmin", () => {
    expect(paths(superadmin)).toEqual([...MINE, ...ADMIN, ...SUPER]);
  });

  it("shows nothing without a principal", () => {
    expect(menuFor(null)).toEqual([]);
  });

  it("follows capabilities, not role names", () => {
    const oddAdmin: AccessPrincipal = { role: "admin", capabilities: ["audit.read"] };
    expect(paths(oddAdmin)).toEqual([...MINE, "/admin/audit", "/admin/access-audit", "/admin/logs", "/admin/capture", "/admin/health"]);
    const unknownOnly: AccessPrincipal = { role: "member", capabilities: ["users.manage.everything"] };
    expect(paths(unknownOnly)).toEqual(MINE);
  });

  it("refuses a direct URL to a forbidden page and allows public and system routes", () => {
    expect(canOpen(routeById("admin-users"), member)).toBe(false);
    expect(canOpen(routeById("admin-user-detail"), member)).toBe(false);
    expect(canOpen(routeById("admin-settings"), admin)).toBe(false);
    expect(canOpen(routeById("admin-settings"), superadmin)).toBe(true);
    expect(canOpen(routeById("sessions"), viewer)).toBe(true);
    expect(canOpen(routeById("sessions"), null)).toBe(false);
    expect(canOpen(routeById("login"), null)).toBe(true);
    expect(canOpen(routeById("not-found"), null)).toBe(true);
  });

  it("groups items in fixed section order with stable test ids", () => {
    const groups = groupMenu(menuFor(superadmin));
    expect(groups.map((group) => group.section)).toEqual(["mine", "admin", "superadmin"]);
    expect(groupMenu(menuFor(member)).map((group) => group.section)).toEqual(["mine"]);
    expect(menuFor(member)[0]?.testId).toBe("nav-home-link");
  });
});

describe("route table", () => {
  it("registers every route of spec §5.1–§5.3", () => {
    const expected = [
      "/login", "/", "/sessions", "/sessions/:id", "/knowledge", "/knowledge/:kind/:id", "/takeaways", "/inbox",
      "/graph", "/machines", "/tokens", "/access", "/account",
      "/admin/users", "/admin/users/:id", "/admin/machines", "/admin/projects", "/admin/projects/:id",
      "/admin/sessions", "/admin/graph", "/admin/audit", "/admin/access-audit", "/admin/logs", "/admin/capture",
      "/admin/health", "/admin/settings", "/admin/datasets", "/admin/exchange",
    ];
    expect(ROUTES.map((def) => def.path).filter((path) => path !== "*")).toEqual(expected);
  });

  it("has unique ids, paths and page-root test ids in <area>-<page>-page-root form", () => {
    const ids = ROUTES.map((def) => def.id);
    const testIds = ROUTES.map((def) => def.testId);
    expect(new Set(ids).size).toBe(ids.length);
    expect(new Set(ROUTES.map((def) => def.path)).size).toBe(ROUTES.length);
    expect(new Set(testIds).size).toBe(testIds.length);
    for (const testId of testIds) expect(testId).toMatch(/^[a-z]+(-[a-z]+)+-page-root$/);
  });

  it("puts admin routes under /admin with a capability", () => {
    for (const def of ROUTES) {
      const adminArea = def.section === "admin" || def.section === "superadmin";
      expect(def.path.startsWith("/admin"), def.id).toBe(adminArea);
      if (adminArea) expect(def.capability, def.id).not.toBeNull();
      if (adminArea) expect(def.dir.startsWith("admin/"), def.id).toBe(true);
    }
  });
});
