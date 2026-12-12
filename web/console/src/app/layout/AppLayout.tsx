import { useCallback } from "react";
import { observer } from "mobx-react-lite";
import { Navigate, Outlet, useLocation, useMatches, useNavigation } from "react-router";
import { ApiError } from "@/shared/api";
import { canOpen, menuFor, routeById, type RouteId } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { loginPathFor, useBreakpoint } from "@/shared/lib";
import { ErrorState, Loading, MarkdownLinkProvider, useFeedback } from "@/shared/ui";
import { useApp } from "../providers/AppContext";
import { InAppLink } from "../routing/InAppLink";
import { AppShell } from "./AppShell";

export interface RouteHandle {
  routeId: RouteId;
}

function isRouteHandle(value: unknown): value is RouteHandle {
  return typeof value === "object" && value !== null && typeof (value as RouteHandle).routeId === "string";
}

/** The route the current URL resolved to (deepest match with a handle). */
export function useCurrentRouteId(): RouteId | null {
  const handles = useMatches().map((match) => match.handle).filter(isRouteHandle);
  return handles.at(-1)?.routeId ?? null;
}

/** The forbidden state of a direct URL to a page the role cannot use: the API's 403. */
export const FORBIDDEN = new ApiError(403, "forbidden", "not available for this role");

export function ForbiddenState() {
  return (
    <div className="page">
      <ErrorState error={FORBIDDEN} data-testid="app-forbidden-state" />
    </div>
  );
}

/** Signed-in area: shell, menu by capability and the per-route gate. */
export const AppLayout = observer(function AppLayout() {
  const { session, preferences, devStub } = useApp();
  const { t } = useI18n();
  const feedback = useFeedback();
  const breakpoint = useBreakpoint();
  const routeId = useCurrentRouteId();
  const location = useLocation();
  const navigation = useNavigation();
  const signOut = useCallback(async () => {
    try {
      await session.signOut();
    } catch {
      feedback.notify(t("app.signOutFailed"), "error");
    }
  }, [session, feedback, t]);

  if (session.status === "unknown") return <Loading label={t("common.loading")} data-testid="app-session-loading" />;
  if (session.status === "error") {
    return (
      <div className="page">
        <ErrorState error={session.error} onRetry={() => void session.bootstrap()} data-testid="app-session-error" />
      </div>
    );
  }
  const principal = session.principal;
  if (session.status === "anonymous" || !principal) {
    const here = `${location.pathname}${location.search}${location.hash}`;
    return <Navigate to={loginPathFor(routeById("login").path, here)} replace />;
  }
  const allowed = routeId === null || canOpen(routeById(routeId), principal);
  return (
    <AppShell principal={principal} menu={menuFor(principal)} breakpoint={breakpoint}
      theme={preferences.theme} onThemeChange={preferences.setTheme}
      onSignOut={() => void signOut()} devRole={devStub ? principal.role : null}
      pending={navigation.state === "loading"}>
      <MarkdownLinkProvider value={InAppLink}>
        {allowed ? <Outlet /> : <ForbiddenState />}
      </MarkdownLinkProvider>
    </AppShell>
  );
});
