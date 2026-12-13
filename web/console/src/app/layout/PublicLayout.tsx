import { observer } from "mobx-react-lite";
import { Outlet } from "react-router";
import { LocaleSwitch } from "@/features/locale-switch";
import { ThemeSwitch } from "@/features/theme-switch";
import { useI18n } from "@/shared/i18n";
import { useApp } from "../providers/AppContext";
import { BrandMark } from "./icons";
import { useRouteTitle } from "./useRouteTitle";

/** Pages before sign-in: the brand and the language and theme switches, nothing else. */
export const PublicLayout = observer(function PublicLayout() {
  const { preferences } = useApp();
  const { t } = useI18n();
  useRouteTitle();
  return (
    <div className="public-shell" data-testid="app-public-shell">
      <header className="public-header" data-testid="app-public-header">
        <span className="shell-brand">
          <BrandMark />
          <span className="shell-brand-text">
            <strong>{t("app.title")}</strong>
            <span className="muted small">{t("app.consoleName")}</span>
          </span>
        </span>
        <div className="public-controls" role="group" aria-label={t("auth.login.preferences")}>
          <LocaleSwitch />
          <ThemeSwitch value={preferences.theme} onChange={preferences.setTheme} />
        </div>
      </header>
      <main className="public-main" id="main-content" tabIndex={-1} data-testid="app-public-main">
        <Outlet />
      </main>
    </div>
  );
});
