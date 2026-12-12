import type { Principal } from "@/entities/session";
import type { Capability, Role } from "@/shared/config";

/**
 * DEVELOPMENT ONLY (`vite dev`): a stub principal so pages can be opened
 * before sign-in exists. Loaded through a dynamic import guarded by
 * `import.meta.env.DEV`, so the production build contains none of it.
 * The capability lists mirror internal/domain/capability.go for the stub
 * only; the real menu uses the capabilities the server returns.
 */
const MEMBER: Capability[] = [
  "records.read_shared", "records.read_own_private", "records.write", "records.share_own",
  "machines.read_own", "machines.manage_own", "exchange.export_own", "datasets.own",
];
const ADMIN: Capability[] = [
  ...MEMBER, "records.read_others_private", "users.manage", "projects.manage", "connectors.run",
  "audit.read", "settings.read",
];
const SUPERADMIN: Capability[] = [
  ...ADMIN, "admins.manage", "settings.manage", "datasets.run", "userdata.delete",
  "exchange.export", "exchange.import",
];

export const DEV_ROLES = ["member", "admin", "superadmin"] as const satisfies readonly Role[];
export type DevRole = (typeof DEV_ROLES)[number];

const CAPABILITIES: Record<DevRole, Capability[]> = { member: MEMBER, admin: ADMIN, superadmin: SUPERADMIN };

/** `?as=member|admin|superadmin`; member when absent or unknown. */
export function devRoleFrom(search: string): DevRole {
  const wanted = new URLSearchParams(search).get("as");
  return (DEV_ROLES as readonly string[]).includes(wanted ?? "") ? (wanted as DevRole) : "member";
}

export function devPrincipal(role: DevRole): Principal {
  const name = role === "member" ? "alice" : "bob";
  return { id: `dev-${role}`, login: name, displayName: `${name} (${role})`, role, capabilities: CAPABILITIES[role] };
}
