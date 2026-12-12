import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, ownValue } from "@/shared/lib";
import { Badge, type BadgeTone } from "@/shared/ui";

const ROLE_META: Readonly<Record<string, { key: MessageKey; tone: BadgeTone }>> = {
  superadmin: { key: "role.superadmin", tone: "danger" },
  admin: { key: "role.admin", tone: "warning" },
  member: { key: "role.member", tone: "info" },
  viewer: { key: "role.viewer", tone: "neutral" },
};

/** The label of a role; a value from a newer server is shown as written. */
export function useRoleLabel(): (role: string) => string {
  const { t } = useI18n();
  return (role) => {
    const meta = ownValue(ROLE_META, role);
    return meta ? t(meta.key) : role || t("user.role.unknown");
  };
}

export function UserRoleBadge({ role, "data-testid": testId }: { role: string; "data-testid"?: string }) {
  const label = useRoleLabel();
  const meta = ownValue(ROLE_META, role);
  return <Badge tone={meta?.tone} data-testid={testId} data-role={role}>{label(role)}</Badge>;
}

const SOURCE_KEY: Readonly<Record<string, MessageKey>> = { local: "user.authSource.local", oidc: "user.authSource.oidc" };

/** The label of a sign-in source; a value from a newer server is shown as written. */
export function useAuthSourceLabel(): (source: string) => string {
  const { t } = useI18n();
  return (source) => {
    const key = ownValue(SOURCE_KEY, source);
    return key ? t(key) : source || t("user.authSource.unknown");
  };
}

/** Marks a disabled account (nothing while it is enabled); the date is in the title. */
export function UserDisabledBadge({ disabledAt, "data-testid": testId }: { disabledAt: string; "data-testid"?: string }) {
  const { t, locale } = useI18n();
  if (!disabledAt) return null;
  return (
    <Badge tone="danger" data-testid={testId} data-state="disabled" title={t("user.disabledSince", { at: formatDateTime(disabledAt, locale) })}>
      {t("user.disabled")}
    </Badge>
  );
}
