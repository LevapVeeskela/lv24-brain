import { useEffect } from "react";
import { matchRoutes, useLocation } from "react-router";
import { ROUTES } from "@/shared/config";
import { useI18n } from "@/shared/i18n";

const MATCHABLE = ROUTES.map((def) => ({ path: def.path, def }));

/** `<title>` of the current route in the current language: "<page> — LV24 Brain" (WCAG 2.4.2). */
export function useRouteTitle(): void {
  const { pathname } = useLocation();
  const { t } = useI18n();
  useEffect(() => {
    const def = matchRoutes(MATCHABLE, pathname)?.at(-1)?.route.def;
    const app = t("app.title");
    document.title = def ? `${t(def.titleKey)} — ${app}` : app;
  }, [pathname, t]);
}
