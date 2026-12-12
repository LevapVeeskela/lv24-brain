import { Link } from "react-router";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { EmptyState, PageHeader } from "@/shared/ui";

export function NotFoundPage() {
  const { t } = useI18n();
  const route = routeById("not-found");
  return (
    <div className="page" data-testid={route.testId}>
      <PageHeader title={t(route.titleKey)} />
      <EmptyState title={t(route.titleKey)} hint={t("notFound.hint")}
        action={<Link to={routeById("home").path} className="text-link" data-testid="not-found-home-link">{t("notFound.home")}</Link>} />
    </div>
  );
}
