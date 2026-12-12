import { useI18n, type MessageKey } from "@/shared/i18n";
import { ownValue } from "@/shared/lib";

const PROJECT_ROLE_KEY: Readonly<Record<string, MessageKey>> = {
  viewer: "project.role.viewer",
  member: "project.role.member",
  maintainer: "project.role.maintainer",
};

/** The label of a project role; a value from a newer server is shown as written. */
export function useProjectRoleLabel(): (role: string) => string {
  const { t } = useI18n();
  return (role) => {
    const key = ownValue(PROJECT_ROLE_KEY, role);
    return key ? t(key) : role || t("project.role.unknown");
  };
}
