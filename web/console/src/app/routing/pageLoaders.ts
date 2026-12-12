import type { ComponentType } from "react";
import type { RouteId } from "@/shared/config";

type Loader = () => Promise<ComponentType>;

/**
 * One lazy chunk per page directory. Later packages change only their page
 * directory: the component exported here keeps its name.
 */
export const PAGE_LOADERS: Record<RouteId, Loader> = {
  "login": () => import("@/pages/login").then((m) => m.LoginPage),
  "home": () => import("@/pages/home").then((m) => m.HomePage),
  "sessions": () => import("@/pages/sessions").then((m) => m.SessionsListPage),
  "session-detail": () => import("@/pages/sessions").then((m) => m.SessionDetailPage),
  "knowledge": () => import("@/pages/knowledge").then((m) => m.KnowledgePage),
  "knowledge-record": () => import("@/pages/knowledge").then((m) => m.KnowledgeRecordPage),
  "takeaways": () => import("@/pages/takeaways").then((m) => m.TakeawaysPage),
  "inbox": () => import("@/pages/inbox").then((m) => m.InboxPage),
  "graph": () => import("@/pages/graph").then((m) => m.GraphPage),
  "machines": () => import("@/pages/machines").then((m) => m.MachinesPage),
  "tokens": () => import("@/pages/tokens").then((m) => m.TokensPage),
  "access": () => import("@/pages/access").then((m) => m.AccessPage),
  "account": () => import("@/pages/account").then((m) => m.AccountPage),
  "admin-users": () => import("@/pages/admin/users").then((m) => m.AdminUsersPage),
  "admin-user-detail": () => import("@/pages/admin/users").then((m) => m.AdminUserDetailPage),
  "admin-machines": () => import("@/pages/admin/machines").then((m) => m.AdminMachinesPage),
  "admin-projects": () => import("@/pages/admin/projects").then((m) => m.AdminProjectsPage),
  "admin-project-detail": () => import("@/pages/admin/projects").then((m) => m.AdminProjectDetailPage),
  "admin-sessions": () => import("@/pages/admin/sessions").then((m) => m.AdminSessionsPage),
  "admin-graph": () => import("@/pages/admin/graph").then((m) => m.AdminGraphPage),
  "admin-audit": () => import("@/pages/admin/audit").then((m) => m.AdminAuditPage),
  "admin-access-audit": () => import("@/pages/admin/access-audit").then((m) => m.AdminAccessAuditPage),
  "admin-logs": () => import("@/pages/admin/logs").then((m) => m.AdminLogsPage),
  "admin-capture": () => import("@/pages/admin/capture").then((m) => m.AdminCapturePage),
  "admin-health": () => import("@/pages/admin/health").then((m) => m.AdminHealthPage),
  "admin-settings": () => import("@/pages/admin/settings").then((m) => m.AdminSettingsPage),
  "admin-datasets": () => import("@/pages/admin/datasets").then((m) => m.AdminDatasetsPage),
  "admin-exchange": () => import("@/pages/admin/exchange").then((m) => m.AdminExchangePage),
  "not-found": () => import("@/pages/not-found").then((m) => m.NotFoundPage),
};
