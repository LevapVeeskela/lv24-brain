import { useI18n } from "@/shared/i18n";
import { Badge } from "@/shared/ui";
import { sessionOutcomeMeta, sessionStatusMeta } from "../lib/meta";

/** A session status; an unknown status shows as the server wrote it. */
export function SessionStatusBadge({ status, "data-testid": testId }: { status: string; "data-testid"?: string }) {
  const { t } = useI18n();
  const meta = sessionStatusMeta(status);
  return <Badge tone={meta?.tone ?? "neutral"} data-testid={testId} data-status={status}>{meta ? t(meta.key) : status}</Badge>;
}

/** The session's outcome, or "not stated" when the harness did not report one. */
export function SessionOutcomeBadge({ outcome, "data-testid": testId }: { outcome: string; "data-testid"?: string }) {
  const { t } = useI18n();
  if (!outcome) return <span className="muted" data-testid={testId}>{t("session.outcome.none")}</span>;
  const meta = sessionOutcomeMeta(outcome);
  return <Badge tone={meta?.tone ?? "neutral"} data-testid={testId} data-outcome={outcome}>{meta ? t(meta.key) : outcome}</Badge>;
}

/** Private or project. */
export function SessionVisibilityBadge({ visibility, "data-testid": testId }: { visibility: string; "data-testid"?: string }) {
  const { t } = useI18n();
  const label = visibility === "project" ? t("session.visibility.project") : visibility === "private" ? t("session.visibility.private") : visibility;
  return <Badge tone={visibility === "private" ? "neutral" : "info"} data-testid={testId} data-visibility={visibility}>{label}</Badge>;
}
