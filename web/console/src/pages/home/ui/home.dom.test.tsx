// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { render, screen, within } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { InMemorySessionGateway, SessionProvider, SessionStore } from "@/entities/session";
import { ApiProvider, type ApiClient } from "@/shared/api";
import type { Capability } from "@/shared/config";
import { I18nProvider } from "@/shared/i18n";
import { HomePage } from "./HomePage";
import { useDom } from "@/shared/lib/testing/dom";
import { apiError, fakeApi, json, type FakeHandler } from "@/entities/record/testing/fakeApi";

useDom();

const MEMBER: Capability[] = ["records.read_shared", "records.read_own_private", "records.write", "records.share_own", "machines.read_own"];
const ADMIN: Capability[] = [...MEMBER, "records.read_others_private", "users.manage", "projects.manage", "audit.read"];

/** The page on a memory router with the providers app/ gives it (session, language, API client). */
function renderPage(path: string, api: ApiClient, role: "member" | "admin" = "member") {
  const principal = { id: `u-${role}`, login: role, displayName: role, role, capabilities: role === "admin" ? ADMIN : MEMBER };
  const session = new SessionStore(new InMemorySessionGateway(principal));
  void session.bootstrap();
  const router = createMemoryRouter([{ path: "/", element: <HomePage /> }], { initialEntries: [path] });
  return {
    router,
    ...render(
      <I18nProvider locale="en" onLocaleChange={() => undefined}>
        <SessionProvider session={session}><ApiProvider client={api}><RouterProvider router={router} /></ApiProvider></SessionProvider>
      </I18nProvider>,
    ),
  };
}

const filled: FakeHandler = (request) => {
  switch (request.path) {
    case "/v1/sessions": return json(200, { items: [{ id: "s1", projectId: "apollo", harness: "claude", status: "closed", startedAt: "2026-12-11T10:00:00Z" }] });
    case "/v1/stats/mine": return json(200, { records: { notes: 4, decisions: 1, attempts: 1, handoffs: 1 }, takeawaysProposed: 0, sessions: 3 });
    case "/v1/projects": return json(200, { items: [{ id: "apollo", name: "Apollo" }] });
    case "/v1/projects/apollo/handoffs": return json(200, { items: [{ id: "h1", projectId: "apollo", summary: "Wrapped up" }] });
    case "/v1/hooks/health": return json(200, { staleAfter: "24h0m0s", items: [{ machineId: "m1", userId: "u-member", name: "laptop", stale: true, engineVersion: "0.33.0" }] });
    default: return undefined;
  }
};

function open(handler: FakeHandler) {
  const { api } = fakeApi(handler);
  return renderPage("/", api);
}

describe("home page", () => {
  it("shows each block's own loading state while it waits", async () => {
    open(() => new Promise<Response>(() => undefined));
    expect(await screen.findByTestId("home-dashboard-page-root")).toBeTruthy();
    for (const block of ["home-counter-sessions", "home-counter-records", "home-counter-takeaways", "home-sessions", "home-handoffs", "home-capture"]) {
      expect(screen.getByTestId(`${block}-loading`)).toBeTruthy();
    }
  });

  it("only counts the projects shown when the server omits its total", async () => {
    open(filled);
    expect((await screen.findByTestId("home-handoffs-count")).textContent).toBe("Projects shown · 1");
    expect(screen.queryByTestId("home-handoffs-more")).toBeNull();
  });

  it("keeps the count and project links out of empty and failed directories", async () => {
    for (const result of [json(200, { items: [], total: 0 }), apiError(500, "internal")]) {
      const view = open((request) => request.path === "/v1/projects" ? result : filled(request));
      expect(await screen.findByTestId(result.ok ? "home-handoffs-empty" : "home-handoffs-error")).toBeTruthy();
      expect(screen.queryByTestId("home-handoffs-count")).toBeNull();
      expect(screen.queryByTestId("home-handoffs-more")).toBeNull();
      view.unmount();
    }
  });

  it("fills every block", async () => {
    open(filled);
    expect((await screen.findByTestId("home-counter-records-value")).textContent).toBe("7");
    expect((await screen.findByTestId("home-counter-takeaways-value")).textContent).toBe("0");
    expect(screen.getByTestId("home-counter-records-breakdown").textContent).toBe("4 notes, 1 decision, 1 attempt, and 1 handoff");
    expect((await screen.findByTestId("home-session-link")).getAttribute("href")).toBe("/sessions/s1");
    expect(screen.getByTestId("home-session-status").textContent).toBe("Closed");
    expect((await screen.findByTestId("home-handoff-link")).getAttribute("href")).toBe("/knowledge/handoff/h1");
    const machine = await screen.findByTestId("home-machine");
    expect(within(machine).getByTestId("home-machine-state").textContent).toBe("Stale");
    expect(screen.getByTestId("home-capture-gaps").textContent).toContain("does not report hook errors");
  });

  it("keeps the page when one block fails, and shows empty blocks as empty", async () => {
    open((request) => {
      if (request.path === "/v1/hooks/health") return apiError(500, "internal");
      if (request.path === "/v1/sessions") return json(200, { items: [] });
      return filled(request);
    });
    expect(await screen.findByTestId("home-capture-error")).toBeTruthy();
    expect(await screen.findByTestId("home-sessions-empty")).toBeTruthy();
    expect(await screen.findByTestId("home-handoff-link")).toBeTruthy();
    expect(screen.getByTestId("home-capture-error-retry-btn")).toBeTruthy();
  });
});
