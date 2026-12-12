import type { MessageKey } from "../i18n";
import type { Capability } from "./capabilities";

/**
 * Menu and access section of a route:
 * - `public`: reachable without a session (sign-in);
 * - `mine`: every signed-in user (spec §5.1);
 * - `admin`: spec §5.2; `superadmin`: spec §5.3;
 * - `system`: fallbacks such as not-found.
 */
export type RouteSection = "public" | "mine" | "admin" | "superadmin" | "system";

export interface RouteDef {
  id: RouteId;
  /** react-router path, absolute. */
  path: string;
  /** `data-testid` of the page root: `<area>-<page>-page-root`. */
  testId: `${string}-page-root`;
  titleKey: MessageKey;
  section: RouteSection;
  /**
   * Capability the server must have granted to open the page; `null` means
   * every signed-in user. Checked against the principal from the server.
   */
  capability: Capability | null;
  /** Shown as a menu item (detail routes are reached from their list). */
  menu: boolean;
  /** Page directory under src/pages that owns the route. */
  dir: string;
}

const route = (def: RouteDef): RouteDef => def;

/** Every route of spec §5.1–§5.3, in menu order. Single source for router and menu. */
export const ROUTES = [
  route({ id: "login", path: "/login", testId: "auth-login-page-root", titleKey: "route.login", section: "public", capability: null, menu: false, dir: "login" }),
  route({ id: "home", path: "/", testId: "home-dashboard-page-root", titleKey: "route.home", section: "mine", capability: null, menu: true, dir: "home" }),
  route({ id: "sessions", path: "/sessions", testId: "sessions-list-page-root", titleKey: "route.sessions", section: "mine", capability: null, menu: true, dir: "sessions" }),
  route({ id: "session-detail", path: "/sessions/:id", testId: "sessions-detail-page-root", titleKey: "route.sessionDetail", section: "mine", capability: null, menu: false, dir: "sessions" }),
  route({ id: "knowledge", path: "/knowledge", testId: "knowledge-browse-page-root", titleKey: "route.knowledge", section: "mine", capability: null, menu: true, dir: "knowledge" }),
  route({ id: "knowledge-record", path: "/knowledge/:kind/:id", testId: "knowledge-record-page-root", titleKey: "route.knowledgeRecord", section: "mine", capability: null, menu: false, dir: "knowledge" }),
  route({ id: "takeaways", path: "/takeaways", testId: "takeaways-list-page-root", titleKey: "route.takeaways", section: "mine", capability: null, menu: true, dir: "takeaways" }),
  route({ id: "inbox", path: "/inbox", testId: "inbox-proposals-page-root", titleKey: "route.inbox", section: "mine", capability: null, menu: true, dir: "inbox" }),
  route({ id: "graph", path: "/graph", testId: "graph-mine-page-root", titleKey: "route.graph", section: "mine", capability: null, menu: true, dir: "graph" }),
  route({ id: "machines", path: "/machines", testId: "machines-list-page-root", titleKey: "route.machines", section: "mine", capability: null, menu: true, dir: "machines" }),
  route({ id: "tokens", path: "/tokens", testId: "tokens-list-page-root", titleKey: "route.tokens", section: "mine", capability: null, menu: true, dir: "tokens" }),
  route({ id: "access", path: "/access", testId: "access-mine-page-root", titleKey: "route.access", section: "mine", capability: null, menu: true, dir: "access" }),
  route({ id: "account", path: "/account", testId: "account-settings-page-root", titleKey: "route.account", section: "mine", capability: null, menu: true, dir: "account" }),
  route({ id: "admin-users", path: "/admin/users", testId: "admin-users-page-root", titleKey: "route.adminUsers", section: "admin", capability: "users.manage", menu: true, dir: "admin/users" }),
  route({ id: "admin-user-detail", path: "/admin/users/:id", testId: "admin-user-detail-page-root", titleKey: "route.adminUserDetail", section: "admin", capability: "users.manage", menu: false, dir: "admin/users" }),
  route({ id: "admin-machines", path: "/admin/machines", testId: "admin-machines-page-root", titleKey: "route.adminMachines", section: "admin", capability: "users.manage", menu: true, dir: "admin/machines" }),
  route({ id: "admin-projects", path: "/admin/projects", testId: "admin-projects-page-root", titleKey: "route.adminProjects", section: "admin", capability: "projects.manage", menu: true, dir: "admin/projects" }),
  route({ id: "admin-project-detail", path: "/admin/projects/:id", testId: "admin-project-detail-page-root", titleKey: "route.adminProjectDetail", section: "admin", capability: "projects.manage", menu: false, dir: "admin/projects" }),
  route({ id: "admin-sessions", path: "/admin/sessions", testId: "admin-sessions-page-root", titleKey: "route.adminSessions", section: "admin", capability: "records.read_others_private", menu: true, dir: "admin/sessions" }),
  route({ id: "admin-graph", path: "/admin/graph", testId: "admin-graph-page-root", titleKey: "route.adminGraph", section: "admin", capability: "records.read_others_private", menu: true, dir: "admin/graph" }),
  route({ id: "admin-audit", path: "/admin/audit", testId: "admin-audit-page-root", titleKey: "route.adminAudit", section: "admin", capability: "audit.read", menu: true, dir: "admin/audit" }),
  route({ id: "admin-access-audit", path: "/admin/access-audit", testId: "admin-access-audit-page-root", titleKey: "route.adminAccessAudit", section: "admin", capability: "audit.read", menu: true, dir: "admin/access-audit" }),
  route({ id: "admin-logs", path: "/admin/logs", testId: "admin-logs-page-root", titleKey: "route.adminLogs", section: "admin", capability: "audit.read", menu: true, dir: "admin/logs" }),
  route({ id: "admin-capture", path: "/admin/capture", testId: "admin-capture-page-root", titleKey: "route.adminCapture", section: "admin", capability: "audit.read", menu: true, dir: "admin/capture" }),
  route({ id: "admin-health", path: "/admin/health", testId: "admin-health-page-root", titleKey: "route.adminHealth", section: "admin", capability: "audit.read", menu: true, dir: "admin/health" }),
  route({ id: "admin-settings", path: "/admin/settings", testId: "admin-settings-page-root", titleKey: "route.adminSettings", section: "superadmin", capability: "settings.manage", menu: true, dir: "admin/settings" }),
  route({ id: "admin-datasets", path: "/admin/datasets", testId: "admin-datasets-page-root", titleKey: "route.adminDatasets", section: "superadmin", capability: "datasets.run", menu: true, dir: "admin/datasets" }),
  route({ id: "admin-exchange", path: "/admin/exchange", testId: "admin-exchange-page-root", titleKey: "route.adminExchange", section: "superadmin", capability: "exchange.export", menu: true, dir: "admin/exchange" }),
  route({ id: "not-found", path: "*", testId: "app-not-found-page-root", titleKey: "route.notFound", section: "system", capability: null, menu: false, dir: "not-found" }),
] as const satisfies readonly RouteDef[];

export type RouteId =
  | "login" | "home" | "sessions" | "session-detail" | "knowledge" | "knowledge-record"
  | "takeaways" | "inbox" | "graph" | "machines" | "tokens" | "access" | "account"
  | "admin-users" | "admin-user-detail" | "admin-machines" | "admin-projects"
  | "admin-project-detail" | "admin-sessions" | "admin-graph" | "admin-audit"
  | "admin-access-audit" | "admin-logs" | "admin-capture" | "admin-health"
  | "admin-settings" | "admin-datasets" | "admin-exchange" | "not-found";

const byId = new Map<RouteId, RouteDef>(ROUTES.map((def) => [def.id, def]));

export function routeById(id: RouteId): RouteDef {
  const def = byId.get(id);
  if (!def) throw new Error(`unknown route ${id}`);
  return def;
}
