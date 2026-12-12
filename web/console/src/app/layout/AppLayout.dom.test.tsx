// @vitest-environment jsdom
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { NetworkError } from "@/shared/api";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { principalFor, renderApp } from "../testing/renderApp";

useDom(1280);

const page = (testId: string) => screen.findByTestId(testId);

describe("AppLayout gate (behaviour)", () => {
  it("sends an anonymous visitor to sign-in with return_to, keeping the deep link", async () => {
    const { router } = renderApp({ role: null, path: "/admin/users?q=a#top" });
    await page("auth-login-page-root");
    expect(router.state.location.pathname).toBe("/login");
    expect(new URLSearchParams(router.state.location.search).get("return_to")).toBe("/admin/users?q=a#top");
  });

  it("sends an anonymous visitor of the home page to plain /login", async () => {
    const { router } = renderApp({ role: null, path: "/" });
    await page("auth-login-page-root");
    expect(router.state.location.search).toBe("");
  });

  it("member: /admin/users is forbidden, inside the shell", async () => {
    renderApp({ role: "member", path: "/admin/users" });
    expect(await page("app-forbidden-state")).toBeTruthy();
    expect(screen.getByTestId("app-nav")).toBeTruthy();
    expect(screen.queryByTestId("nav-admin-users-link")).toBeNull();
  });

  it("admin: /admin/users opens, /admin/settings is forbidden", async () => {
    const { router } = renderApp({ role: "admin", path: "/admin/users" });
    expect(await page("admin-users-page-root")).toBeTruthy();
    await act(() => router.navigate("/admin/settings"));
    expect(await page("app-forbidden-state")).toBeTruthy();
  });

  it("superadmin: /admin/settings opens", async () => {
    renderApp({ role: "superadmin", path: "/admin/settings" });
    expect(await page("admin-settings-page-root")).toBeTruthy();
  });

  it("session bootstrap error shows a retry that recovers", async () => {
    const current = vi.fn().mockRejectedValueOnce(new NetworkError()).mockResolvedValue(principalFor("member"));
    renderApp({ gateway: { current, methods: async () => ({ password: true }), signIn: vi.fn(), signOut: vi.fn() } });
    const error = await page("app-session-error");
    expect(error.getAttribute("data-error-kind")).toBe("network");
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await page("app-shell")).toBeTruthy();
    expect(current).toHaveBeenCalledTimes(2);
  });

  it("a failed sign-out still signs out locally and tells the user", async () => {
    const { router } = renderApp({
      gateway: {
        current: async () => principalFor("member"),
        methods: async () => ({ password: true }),
        signIn: vi.fn(),
        signOut: async () => { throw new NetworkError(); },
      },
    });
    await userEvent.click(await page("app-sign-out-btn"));
    await page("auth-login-page-root");
    expect(router.state.location.pathname).toBe("/login");
    expect(screen.getByTestId("feedback-live-assertive").textContent).toContain("did not confirm the sign-out");
  });

  it("locale and theme switches change the document attributes and the texts", async () => {
    const { preferences } = renderApp({ role: "member", path: "/" });
    await page("app-shell");
    expect(screen.getByTestId("nav-sessions-link").textContent).toBe("Sessions");
    await userEvent.selectOptions(screen.getByTestId("app-locale-select"), "ru");
    expect(document.documentElement.lang).toBe("ru");
    expect(screen.getByTestId("app-sign-out-btn").textContent).toBe("Выйти");
    await userEvent.selectOptions(screen.getByTestId("app-theme-select"), "light");
    expect(document.documentElement.getAttribute("data-theme")).toBe("light");
    expect([preferences.locale, preferences.theme]).toEqual(["ru", "light"]);
  });
});

describe("phone drawer (behaviour)", () => {
  it("opens with focus inside, makes main inert, closes on Escape with focus back on the toggle", async () => {
    setViewport(375);
    renderApp({ role: "member", path: "/" });
    const toggle = await page("app-nav-toggle-btn");
    expect(screen.getByTestId("app-nav").hidden).toBe(true);
    await userEvent.click(toggle);
    const nav = screen.getByTestId("app-nav");
    expect(nav.hidden).toBe(false);
    expect(nav.contains(document.activeElement)).toBe(true);
    expect(screen.getByTestId("app-main").hasAttribute("inert")).toBe(true);
    await userEvent.keyboard("{Escape}");
    expect(screen.getByTestId("app-nav").hidden).toBe(true);
    expect(screen.getByTestId("app-main").hasAttribute("inert")).toBe(false);
    expect(document.activeElement).toBe(toggle);
  });

  it("closes on the backdrop and on navigation (focus to main content)", async () => {
    setViewport(375);
    renderApp({ role: "member", path: "/" });
    const toggle = await page("app-nav-toggle-btn");
    await userEvent.click(toggle);
    await userEvent.click(screen.getByTestId("app-nav-backdrop"));
    expect(screen.getByTestId("app-nav").hidden).toBe(true);
    expect(document.activeElement).toBe(toggle);
    await userEvent.click(toggle);
    await userEvent.click(screen.getByTestId("nav-sessions-link"));
    await page("sessions-list-page-root");
    await waitFor(() => expect(screen.getByTestId("app-nav").hidden).toBe(true));
    expect(document.activeElement).toBe(screen.getByTestId("app-main"));
  });
});
