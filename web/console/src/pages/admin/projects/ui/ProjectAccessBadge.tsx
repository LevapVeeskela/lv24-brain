import { useI18n } from "@/shared/i18n";
import { Badge } from "@/shared/ui";

export function ProjectAccessBadge({ restricted, "data-testid": testId }: { restricted: boolean; "data-testid"?: string }) {
  const { t } = useI18n();
  return restricted
    ? <Badge tone="warning" data-testid={testId} data-access="restricted">{t("adminProjects.access.restricted")}</Badge>
    : <Badge data-testid={testId} data-access="open">{t("adminProjects.access.open")}</Badge>;
}
