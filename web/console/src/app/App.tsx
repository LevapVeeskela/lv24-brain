import { observer } from "mobx-react-lite";
import { useMemo } from "react";
import { createBrowserRouter } from "react-router";
import { RouterProvider } from "react-router/dom";
import { I18nProvider } from "@/shared/i18n";
import { FeedbackProvider } from "@/shared/ui";
import { AppProvider, type AppServices } from "./providers/AppContext";
import { buildRoutes } from "./routing/routes";

type Router = ReturnType<typeof createBrowserRouter>;

/** Providers around a router; tests pass a memory router. */
export const AppRoot = observer(function AppRoot({ services, router }: { services: AppServices; router: Router }) {
  return (
    <AppProvider services={services}>
      <I18nProvider locale={services.preferences.locale} onLocaleChange={services.preferences.setLocale}>
        <FeedbackProvider>
          <RouterProvider router={router} />
        </FeedbackProvider>
      </I18nProvider>
    </AppProvider>
  );
});

export function App({ services }: { services: AppServices }) {
  const router = useMemo(() => createBrowserRouter(buildRoutes()), []);
  return <AppRoot services={services} router={router} />;
}
