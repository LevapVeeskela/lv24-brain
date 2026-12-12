import type { components } from "../api/generated/schema";

/**
 * Capability names the server grants (internal/domain/capability.go). This is
 * the vocabulary only: which role holds which capability is decided by the
 * server and arrives with the principal; the console never copies the table.
 */
export const CAPABILITIES = [
  "records.read_shared",
  "records.read_own_private",
  "records.write",
  "records.share_own",
  "records.read_others_private",
  "users.manage",
  "projects.manage",
  "connectors.run",
  "audit.read",
  "admins.manage",
  "settings.manage",
  "settings.read",
  "datasets.run",
  "userdata.delete",
  "machines.read_own",
  "machines.manage_own",
  "exchange.export_own",
  "exchange.export",
  "exchange.import",
  "datasets.own",
] as const;

export type Capability = (typeof CAPABILITIES)[number];

type ServerCapability = components["schemas"]["Capability"];
type Same<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
type Assert<T extends true> = T;
/**
 * Fails typecheck when this list and the generated `Capability` enum of
 * openapi.json drift apart in either direction.
 */
export type CapabilitiesMatchServer = Assert<Same<Capability, ServerCapability>>;

export const ROLES = ["viewer", "member", "admin", "superadmin"] as const;
export type Role = (typeof ROLES)[number];

export function isRole(value: unknown): value is Role {
  return typeof value === "string" && (ROLES as readonly string[]).includes(value);
}

/** What the menu and route gate need to know about the signed-in user. */
export interface AccessPrincipal {
  role: Role;
  /** As returned by the server; unknown names are ignored, never trusted more. */
  capabilities: readonly string[];
}
