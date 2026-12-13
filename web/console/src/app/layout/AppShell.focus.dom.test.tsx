// @vitest-environment jsdom
import { act, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { Outlet, RouterProvider, createMemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";
import type { Principal } from "@/entities/session";
import { menuFor } from "@/shared/config";
import { I18nProvider } from "@/shared/i18n";
import { useDom } from "@/shared/lib/testing/dom";
import { AppShell } from "./AppShell";

useDom(1280);

const principal: Principal = { id: "u1", login: "alice", displayName: "Alice", role: "member", capabilities: ["records.read_shared"] };

/** A page whose anchored section appears only after its data "arrives". */
function LatePage() {
  const [loaded, setLoaded] = useState(false);
  return loaded
    ? <section id="late-anchor"><h2>Late</h2></section>
    : <button type="button" data-testid="arrive" onClick={() => setLoaded(true)}>arrive</button>;
}

function setup() {
  const router = createMemoryRouter([{
    element: (
      <AppShell principal={principal} menu={menuFor(principal)} breakpoint="desktop" theme="dark" onThemeChange={vi.fn()} onSignOut={vi.fn()}>
        <Outlet />
      </AppShell>
    ),
    children: [
      { path: "/", element: <p>home</p> },
      { path: "/now", element: <section id="now-anchor"><h2>Now</h2></section> },
      { path: "/late", element: <LatePage /> },
    ],
  }], { initialEntries: ["/"] });
  render(<I18nProvider locale="en" onLocaleChange={() => undefined}><RouterProvider router={router} /></I18nProvider>);
  return router;
}

describe("route change focus with a URL hash (behaviour)", () => {
  it("focuses the element the hash names, made focusable", async () => {
    const router = setup();
    await act(() => router.navigate("/now#now-anchor"));
    const anchor = document.getElementById("now-anchor");
    await waitFor(() => expect(document.activeElement).toBe(anchor));
    expect(anchor?.getAttribute("tabindex")).toBe("-1");
  });

  it("focuses main when the hash names nothing", async () => {
    const router = setup();
    await act(() => router.navigate("/now#missing"));
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId("app-main")));
  });

  it("moves to an anchored element that appears later, while focus is still on main", async () => {
    const router = setup();
    await act(() => router.navigate("/late#late-anchor"));
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId("app-main")));
    act(() => screen.getByTestId("arrive").click());
    await waitFor(() => expect(document.activeElement).toBe(document.getElementById("late-anchor")));
  });
});
