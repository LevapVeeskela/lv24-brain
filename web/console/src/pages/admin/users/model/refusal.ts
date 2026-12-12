import { ApiError } from "@/shared/api";
import type { MessageKey } from "@/shared/i18n";
import type { UserAction } from "./UserActions";

/**
 * A refusal of a user action the page explains in its own words; null when
 * the generic error state says enough. The server's codes: 409 last_admin,
 * last_superadmin and conflict (a concurrent change), 403 forbidden (an admin
 * or super-administrator account, or granting either role, needs a
 * super-administrator), and for disable/enable 403 cannot_disable_self.
 */
export function userRefusalKey(error: unknown, action: UserAction): MessageKey | null {
  if (!(error instanceof ApiError)) return null;
  if (error.status === 403 && error.code === "cannot_disable_self") return "adminUsers.refused.cannotDisableSelf";
  const state = action === "disable" || action === "enable";
  if (error.status === 409 && error.code === "last_superadmin") return state ? "adminUsers.refused.lastSuperadminDisable" : "adminUsers.refused.lastSuperadmin";
  if (error.status === 409 && error.code === "last_admin") return state ? "adminUsers.refused.lastAdminDisable" : "adminUsers.refused.lastAdmin";
  if (error.status === 409 && action === "create") return "adminUsers.refused.loginTaken";
  if (error.status === 409) return "adminUsers.refused.changed";
  if (error.status === 403 && error.code === "forbidden") return state ? "adminUsers.refused.superadminOnlyState" : "adminUsers.refused.superadminOnly";
  return null;
}
