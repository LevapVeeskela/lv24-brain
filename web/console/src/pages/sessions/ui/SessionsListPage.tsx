import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { PageHeader } from "@/shared/ui";
import { SessionsBrowser } from "@/widgets/sessions-list";

/** Route `sessions`: the caller's own sessions (also for an admin; every user's list is /admin/sessions). */
export function SessionsListPage() {
  const { t } = useI18n();
  return (
    <div className="page sessions-page" data-testid={routeById("sessions").testId}>
      <PageHeader title={t("sessions.title")} description={t("sessions.description")} />
      <SessionsBrowser />
    </div>
  );
}
