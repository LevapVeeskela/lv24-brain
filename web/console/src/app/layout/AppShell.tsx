import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { NavLink, useLocation } from "react-router";
import type { Principal } from "@/entities/session";
import { LocaleSwitch } from "@/features/locale-switch";
import { ThemeSwitch } from "@/features/theme-switch";
import { MENU_SECTION_LABELS, groupMenu, type Breakpoint, type MenuItem } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import type { ThemePreference } from "@/shared/lib";
import { Badge, Button } from "@/shared/ui";
import type { BadgeTone } from "@/shared/ui";
import { BrandMark, CloseIcon, MenuIcon } from "./icons";
import { navView } from "./navState";

/** The role badge next to the user name. */
const ROLE_TONE: Record<Principal["role"], BadgeTone> = {
  viewer: "neutral", member: "neutral", admin: "info", superadmin: "warning",
};

export interface AppShellProps {
  principal: Principal;
  menu: readonly MenuItem[];
  breakpoint: Breakpoint;
  theme: ThemePreference;
  onThemeChange: (theme: ThemePreference) => void;
  onSignOut: () => void;
  devRole?: string | null;
  /** Shown while the router loads the next page. */
  pending?: boolean;
  /** Initial state of the tablet/phone toggle (tests). */
  initialNavOpen?: boolean;
  children: ReactNode;
}

export function AppShell({
  principal,
  menu,
  breakpoint,
  theme,
  onThemeChange,
  onSignOut,
  devRole,
  pending = false,
  initialNavOpen = false,
  children,
}: AppShellProps) {
  const { t } = useI18n();
  const navId = useId();
  const location = useLocation();
  const [open, setOpen] = useState(initialNavOpen);
  const view = navView(breakpoint, open);
  const toggleRef = useRef<HTMLButtonElement>(null);
  const navRef = useRef<HTMLElement>(null);
  const mainRef = useRef<HTMLElement>(null);
  /** Where focus goes when the drawer closes: the toggle, or main after a navigation. */
  const closeTarget = useRef<"toggle" | "main">("toggle");
  const drawerOpen = view.mode === "drawer" && view.visible;
  const wasDrawerOpen = useRef(drawerOpen);

  // A navigation on a phone closes the drawer; Escape closes it too.
  useEffect(() => {
    if (view.mode !== "drawer") return;
    closeTarget.current = "main";
    setOpen(false);
  }, [location.pathname, view.mode]);

  // Focus moves into the drawer on open and back out on close.
  useEffect(() => {
    if (drawerOpen && !wasDrawerOpen.current) {
      navRef.current?.querySelector<HTMLElement>("a[href], button")?.focus();
    } else if (!drawerOpen && wasDrawerOpen.current) {
      (closeTarget.current === "main" ? mainRef.current : toggleRef.current)?.focus();
    }
    closeTarget.current = "toggle";
    wasDrawerOpen.current = drawerOpen;
  }, [drawerOpen]);
  useEffect(() => {
    if (!view.backdrop) return;
    const onKey = (event: KeyboardEvent): void => {
      if (event.key === "Escape") setOpen(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [view.backdrop]);

  const name = principal.displayName || principal.login;
  return (
    <div className={`shell shell-${view.mode}`} data-nav-mode={view.mode} data-nav-open={view.visible} data-testid="app-shell">
      <a className="skip-link" href="#main-content">{t("app.skipToContent")}</a>
      <header className="shell-header" data-testid="app-header">
        {view.toggle && (
          <Button ref={toggleRef} variant="ghost" className="nav-toggle" aria-expanded={view.toggle.expanded} aria-controls={navId}
            aria-label={t(view.toggle.labelKey)} data-testid="app-nav-toggle-btn" onClick={() => setOpen(!open)}
            icon={view.toggle.expanded && view.mode === "drawer" ? <CloseIcon /> : <MenuIcon />} />
        )}
        <NavLink to="/" className="shell-brand" data-testid="app-brand-link">
          <BrandMark />
          <span className="shell-brand-text">
            <strong>{t("app.title")}</strong>
            <span className="muted small">{t("app.consoleName")}</span>
          </span>
        </NavLink>
        <div className="shell-user" aria-label={t("app.userMenu")} role="group">
          {devRole && <Badge tone="warning" data-testid="app-dev-principal">{t("app.devPrincipal", { role: devRole })}</Badge>}
          <span className="shell-user-name" data-testid="app-user-name" title={t("app.signedInAs", { name })}>{name}</span>
          <Badge tone={ROLE_TONE[principal.role]} data-testid="app-user-role" data-role={principal.role}
            title={t("app.roleBadge", { role: t(`role.${principal.role}`) })}>{t(`role.${principal.role}`)}</Badge>
          <LocaleSwitch />
          <ThemeSwitch value={theme} onChange={onThemeChange} />
          <Button variant="secondary" onClick={onSignOut} data-testid="app-sign-out-btn">{t("app.signOut")}</Button>
        </div>
      </header>
      <div className="shell-body">
        {view.backdrop && (
          <button type="button" className="nav-backdrop" aria-label={t("app.menuClose")} tabIndex={-1}
            data-testid="app-nav-backdrop" onClick={() => setOpen(false)} />
        )}
        <nav ref={navRef} id={navId} className="shell-nav" aria-label={t("app.mainNav")} hidden={!view.visible} data-testid="app-nav">
          {groupMenu(menu).map((group) => (
            <section key={group.section} className="nav-section" data-testid={`nav-section-${group.section}`}>
              <h2 className="nav-section-title">{t(MENU_SECTION_LABELS[group.section])}</h2>
              <ul>
                {group.items.map((item) => (
                  <li key={item.id}>
                    <NavLink to={item.path} end={item.path === "/"} className="nav-link" data-testid={item.testId}>
                      {t(item.labelKey)}
                    </NavLink>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </nav>
        <main ref={mainRef} id="main-content" className="shell-main" tabIndex={-1} data-testid="app-main"
          inert={drawerOpen} aria-busy={pending || undefined}>
          {pending && (
            <div className="nav-pending" role="status" data-testid="app-nav-pending">
              <span className="sr-only">{t("app.navigating")}</span>
            </div>
          )}
          {children}
        </main>
      </div>
    </div>
  );
}
