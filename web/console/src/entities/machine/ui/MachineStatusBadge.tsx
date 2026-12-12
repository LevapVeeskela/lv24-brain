import { useI18n } from "@/shared/i18n";
import { Badge } from "@/shared/ui";

export function MachineStatusBadge({ status, "data-testid": testId }: { status: string; "data-testid"?: string }) {
  const { t } = useI18n();
  if (status === "active") return <Badge tone="success" data-testid={testId} data-status={status}>{t("machine.status.active")}</Badge>;
  if (status === "revoked") return <Badge tone="danger" data-testid={testId} data-status={status}>{t("machine.status.revoked")}</Badge>;
  return <Badge data-testid={testId} data-status={status}>{status || t("machine.status.unknown")}</Badge>;
}
