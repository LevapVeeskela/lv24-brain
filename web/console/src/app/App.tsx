import { observer } from "mobx-react-lite";
import { useEffect, useMemo, useRef } from "react";
import { createBrowserRouter } from "react-router";
import { RouterProvider } from "react-router/dom";
import { I18nProvider, useI18n } from "@/shared/i18n";
import { FeedbackProvider, useFeedback } from "@/shared/ui";
import type { PreferencesStore } from "./model/PreferencesStore";
import { AppProvider, type AppServices } from "./providers/AppContext";
import { buildRoutes } from "./routing/routes";

type Router = ReturnType<typeof createBrowserRouter>;

/** Providers around a router; tests pass a memory router. */
export const AppRoot = observer(function AppRoot({ services, router }: { services: AppServices; router: Router }) {
  return (
    <AppProvider services={services}>
      <I18nProvider locale={services.preferences.locale} onLocaleChange={services.preferences.setLocale}
        pendingLocale={services.preferences.pendingLocale}>
        <FeedbackProvider>
          <LocaleFailure preferences={services.preferences} />
          <RouterProvider router={router} />
        </FeedbackProvider>
      </I18nProvider>
    </AppProvider>
  );
});

const reloadPage = (): void => window.location.reload();

/**
 * A failed language download: one message in the current language; the page
 * stays as it was. The usual cause is a tab older than a deploy asking for a
 * chunk that no longer exists, so the message offers a reload (choosing the
 * language again cannot fix that); every failure offers it again.
 */
export const LocaleFailure = observer(function LocaleFailure({ preferences, reload = reloadPage }: {
  preferences: Pick<PreferencesStore, "localeFailed">;
  reload?: () => void;
}) {
  const { t } = useI18n();
  const { notify, dismiss } = useFeedback();
  const failed = preferences.localeFailed;
  const shown = useRef<number | null>(null);
  useEffect(() => {
    // A new attempt (failed back to null) takes the old message away; a failure shows one.
    if (shown.current !== null) dismiss(shown.current);
    shown.current = failed
      ? notify(t("app.languageFailed", { language: t(`locale.${failed}`) }), "error", { label: t("app.languageReload"), run: reload })
      : null;
    // `t` is left out on purpose: a later language change must not repeat the message.
  }, [failed, notify, dismiss, reload]);
  return null;
});

export function App({ services }: { services: AppServices }) {
  const router = useMemo(() => createBrowserRouter(buildRoutes()), []);
  return <AppRoot services={services} router={router} />;
}
