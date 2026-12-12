import { routeById, type RouteId } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { EmptyState, PageHeader } from "@/shared/ui";

/**
 * Stand-in body of a route whose content arrives in a later package. Renders
 * the page root with the route's `data-testid`, so e2e locators exist now.
 */
export function PagePlaceholder({ routeId }: { routeId: RouteId }) {
  const { t } = useI18n();
  const route = routeById(routeId);
  return (
    <div className="page" data-testid={route.testId}>
      <PageHeader title={t(route.titleKey)} />
      <EmptyState title={t("placeholder.title")} hint={t("placeholder.hint")} data-testid={`${route.id}-placeholder`} />
    </div>
  );
}
