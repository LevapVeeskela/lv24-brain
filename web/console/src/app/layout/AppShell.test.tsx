import { beforeAll, describe, expect, it, vi } from "vitest";
import { loadAllLocales } from "@/shared/i18n/testing";
import type { Principal } from "@/entities/session";
import { menuFor, type Breakpoint } from "@/shared/config";
import { VIEWPORTS, renderStatic, withViewport } from "@/shared/lib/testing";
import type { Locale } from "@/shared/i18n";
import { useBreakpoint } from "@/shared/lib";
import { AppShell } from "./AppShell";

beforeAll(loadAllLocales);

const member: Principal = {
  id: "u1", login: "alice", displayName: "Alice Example", role: "member",
  capabilities: ["records.read_shared", "records.read_own_private", "machines.read_own"],
};
const admin: Principal = { ...member, id: "u2", login: "bob", displayName: "", role: "admin", capabilities: [...member.capabilities, "users.manage", "audit.read"] };

function shell(principal: Principal, breakpoint: Breakpoint, options: { open?: boolean; locale?: Locale; theme?: "system" | "dark" | "light" } = {}) {
  return renderStatic(
    <AppShell principal={principal} menu={menuFor(principal)} breakpoint={breakpoint} theme={options.theme ?? "system"}
      onThemeChange={vi.fn()} onSignOut={vi.fn()} initialNavOpen={options.open}>
      <p>page body</p>
    </AppShell>,
    { locale: options.locale, path: "/sessions" },
  );
}

/** The shell as the layout renders it: the breakpoint comes from matchMedia. */
function ShellAtViewport({ principal }: { principal: Principal }) {
  const breakpoint = useBreakpoint();
  return (
    <AppShell principal={principal} menu={menuFor(principal)} breakpoint={breakpoint} theme="dark"
      onThemeChange={vi.fn()} onSignOut={vi.fn()}>body</AppShell>
  );
}

const navHidden = (html: string) => /<nav[^>]*hidden=""[^>]*data-testid="app-nav"/.test(html);

describe("AppShell at three widths (matchMedia double)", () => {
  it("1280 px: sidebar always visible, no toggle", () => {
    const html = withViewport(VIEWPORTS.desktop, () => renderStatic(<ShellAtViewport principal={member} />));
    expect(html).toContain('data-nav-mode="sidebar"');
    expect(navHidden(html)).toBe(false);
    expect(html).not.toContain("app-nav-toggle-btn");
  });

  it("768 px: collapsible sidebar, collapsed by default", () => {
    const html = withViewport(VIEWPORTS.tablet, () => renderStatic(<ShellAtViewport principal={member} />));
    expect(html).toContain('data-nav-mode="collapsible"');
    expect(navHidden(html)).toBe(true);
    expect(html).toMatch(/aria-expanded="false"[^>]*aria-label="Expand navigation"/);
  });

  it("375 px: top bar with a closed drawer", () => {
    const html = withViewport(VIEWPORTS.phone, () => renderStatic(<ShellAtViewport principal={member} />));
    expect(html).toContain('data-nav-mode="drawer"');
    expect(navHidden(html)).toBe(true);
    expect(html).toMatch(/aria-label="Open menu"/);
    expect(html).not.toContain("app-nav-backdrop");
  });

  it("opened states: tablet expanded, phone drawer with backdrop", () => {
    const tablet = shell(member, "tablet", { open: true });
    expect(navHidden(tablet)).toBe(false);
    expect(tablet).toMatch(/aria-expanded="true"[^>]*aria-label="Collapse navigation"/);
    const phone = shell(member, "phone", { open: true });
    expect(navHidden(phone)).toBe(false);
    expect(phone).toContain('data-testid="app-nav-backdrop"');
    expect(phone).toMatch(/aria-label="Close menu"/);
  });
});

describe("AppShell content", () => {
  it("has landmarks, a skip link and the user's name", () => {
    const html = shell(member, "desktop");
    expect(html).toContain('<a class="skip-link" href="#main-content">Skip to content</a>');
    expect(html).toContain('<main id="main-content"');
    expect(html).toContain('aria-label="Main navigation"');
    expect(html).toContain("<header");
    expect(html).toContain('data-testid="app-user-name"');
    expect(html).toContain("Alice Example");
    expect(shell(admin, "desktop")).toMatch(/data-testid="app-user-name"[^>]*>bob</);
  });

  it("renders only the menu the principal may use", () => {
    const memberHtml = shell(member, "desktop");
    expect(memberHtml).toContain('data-testid="nav-sessions-link"');
    expect(memberHtml).not.toContain("nav-section-admin");
    const adminHtml = shell(admin, "desktop");
    expect(adminHtml).toContain('data-testid="nav-admin-users-link"');
    expect(adminHtml).toContain('data-testid="nav-admin-audit-link"');
    expect(adminHtml).not.toContain("nav-admin-projects-link");
    expect(adminHtml).not.toContain("nav-section-superadmin");
  });

  it("marks the current page active", () => {
    expect(shell(member, "desktop")).toMatch(/data-testid="nav-sessions-link" aria-current="page" class="nav-link active"/);
  });

  it("switches texts with the language", () => {
    const en = shell(member, "desktop", { locale: "en" });
    const ru = shell(member, "desktop", { locale: "ru" });
    const zh = shell(member, "desktop", { locale: "zh" });
    expect(en).toContain(">Sessions<");
    expect(en).toContain(">Sign out<");
    expect(ru).toContain(">Сессии<");
    expect(ru).toContain(">Выйти<");
    expect(zh).toContain(">会话<");
    expect(zh).toContain(">退出登录<");
    expect(ru).toMatch(/<option value="ru" lang="ru" selected="">Русский<\/option>/);
  });

  it("shows the selected theme in the theme switch", () => {
    expect(shell(member, "desktop", { theme: "light" })).toMatch(/<option value="light" selected="">Light<\/option>/);
  });
});
