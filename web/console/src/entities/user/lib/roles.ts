import { ROLES, type Role } from "@/shared/config";

/** Roles whose accounts only a super-administrator (admins.manage) creates, changes or removes. */
const ADMIN_ROLES: ReadonlySet<string> = new Set<Role>(["admin", "superadmin"]);

/** The role needs `admins.manage` to grant or to manage an account holding it (server: domain.AccountCapability). */
export const needsSuperadmin = (role: string): boolean => ADMIN_ROLES.has(role) || !(ROLES as readonly string[]).includes(role);

/** Whether the caller may manage an account with this role at all; the server still decides (403). */
export function canManageAccount(capabilities: readonly string[], role: string): boolean {
  if (!capabilities.includes("users.manage")) return false;
  return !needsSuperadmin(role) || capabilities.includes("admins.manage");
}

/** The roles the caller may give, most privileged first: member and viewer for an admin, all four for a super-administrator. */
export function grantableRoles(capabilities: readonly string[]): Role[] {
  if (!capabilities.includes("users.manage")) return [];
  return [...ROLES].reverse().filter((role) => !needsSuperadmin(role) || capabilities.includes("admins.manage"));
}
