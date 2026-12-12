// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { InMemorySessionGateway, SessionProvider, SessionStore } from "@/entities/session";
import { ApiProvider, type ApiClient } from "@/shared/api";
import type { Capability } from "@/shared/config";
import { I18nProvider } from "@/shared/i18n";
import { fakeApi, json } from "@/entities/record/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { GraphPage } from "./GraphPage";

useDom();

const CAPABILITIES: Capability[] = ["records.read_shared", "records.read_own_private"];

/** The page on a memory router with the providers app/ gives it (session, language, API client). */
function renderPage(path: string, api: ApiClient) {
  const session = new SessionStore(new InMemorySessionGateway({ id: "u-member", login: "carol", displayName: "carol", role: "member", capabilities: CAPABILITIES }));
  void session.bootstrap();
  const router = createMemoryRouter([{ path: "/graph", element: <GraphPage /> }], { initialEntries: [path] });
  render(
    <I18nProvider locale="en" onLocaleChange={() => undefined}>
      <SessionProvider session={session}><ApiProvider client={api}><RouterProvider router={router} /></ApiProvider></SessionProvider>
    </I18nProvider>,
  );
  return { router };
}

const ANSWER = {
  nodes: [
    { id: "d1", kind: "decision", label: "Use sigma", project: "apollo", weight: 1 },
    { id: "n1", kind: "note", label: "Benchmark", project: "apollo", weight: 0 },
  ],
  edges: [{ from: "n1", to: "d1", type: "evidences", status: "accepted" }],
  truncated: false,
  stats: { nodes: 2, edges: 1, total_nodes: 2 },
};

describe("my graph page", () => {
  it("asks for scope me with the URL filters and ignores a scope in the URL", async () => {
    const { api, requests } = fakeApi(() => json(200, ANSWER));
    renderPage("/graph?kinds=note,decision&since=2026-11-01&scope=org&q=sigma", api);
    expect(await screen.findByTestId("graph-mine-page-root")).toBeTruthy();
    await screen.findByTestId("graph-list");
    const graph = requests.find((request) => request.path === "/v1/graph");
    expect(graph?.query.get("scope")).toBe("me");
    expect(graph?.query.get("kinds")).toBe("note,decision");
    expect(graph?.query.get("since")).toBe(new Date(2026, 10, 1).toISOString());
    expect(graph?.query.get("limit")).toBe("5000");
    expect((screen.getByTestId("graph-search-input") as HTMLInputElement).value).toBe("sigma");
  });

  it("writes the filters into the URL and refetches only for server filters", async () => {
    const { api, requests } = fakeApi(() => json(200, ANSWER));
    const { router } = renderPage("/graph", api);
    await screen.findByTestId("graph-list");
    const user = userEvent.setup();
    await user.type(screen.getByTestId("graph-search-input"), "use");
    await waitFor(() => expect(router.state.location.search).toBe("?q=use"));
    await user.click(screen.getByTestId("graph-kind-tag-checkbox"));
    await waitFor(() => expect(requests.filter((request) => request.path === "/v1/graph")).toHaveLength(2));
    expect(router.state.location.search).toContain("kinds=");
    expect(router.state.location.search).toContain("q=use");
  });
});
