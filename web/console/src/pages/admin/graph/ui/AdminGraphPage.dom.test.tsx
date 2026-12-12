// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { InMemorySessionGateway, SessionProvider, SessionStore } from "@/entities/session";
import { ApiProvider, type ApiClient } from "@/shared/api";
import type { Capability } from "@/shared/config";
import { I18nProvider } from "@/shared/i18n";
import { apiError, fakeApi, json, type FakeHandler, type SeenRequest } from "@/entities/record/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { AdminGraphPage } from "./AdminGraphPage";

useDom();

const CAPABILITIES: Capability[] = ["records.read_shared", "records.read_own_private", "records.read_others_private", "users.manage", "audit.read"];

/** The page on a memory router with the providers app/ gives it (session, language, API client); signed in, as app/ renders it. */
async function renderPage(path: string, api: ApiClient) {
  const session = new SessionStore(new InMemorySessionGateway({ id: "u-admin", login: "bob", displayName: "bob", role: "admin", capabilities: CAPABILITIES }));
  await session.bootstrap();
  const router = createMemoryRouter([{ path: "/admin/graph", element: <AdminGraphPage /> }], { initialEntries: [path] });
  render(
    <I18nProvider locale="en" onLocaleChange={() => undefined}>
      <SessionProvider session={session}><ApiProvider client={api}><RouterProvider router={router} /></ApiProvider></SessionProvider>
    </I18nProvider>,
  );
  return { router };
}

const ANSWER = {
  nodes: [
    { id: "user:u-erin", kind: "user", label: "erin", weight: 0 },
    { id: "machine:m1", kind: "machine", label: "laptop", weight: 0 },
    { id: "n1", kind: "note", label: "Private note", project: "apollo", weight: 0 },
  ],
  edges: [{ from: "user:u-erin", to: "n1", type: "owns", status: "accepted" }, { from: "user:u-erin", to: "machine:m1", type: "owns", status: "accepted" }],
  truncated: false,
  stats: { nodes: 3, edges: 2 },
};
const USERS = { items: [{ id: "u-erin", login: "erin", displayName: "Erin", role: "member" }, { id: "u-carol", login: "carol", displayName: "", role: "member" }] };
const PROJECTS = { items: [{ id: "apollo", name: "Apollo" }] };

function server(graph: (request: SeenRequest) => Response, users: () => Response = () => json(200, USERS)): FakeHandler {
  return (request) => {
    if (request.path === "/v1/users") return users();
    if (request.path === "/v1/projects") return json(200, PROJECTS);
    if (request.path === "/v1/graph") return graph(request);
    return undefined;
  };
}
const graphRequests = (requests: SeenRequest[]) => requests.filter((request) => request.path === "/v1/graph");

describe("admin graph page", () => {
  it("starts with the organisation, notes the audit and lists user and machine nodes", async () => {
    const { api, requests } = fakeApi(server(() => json(200, ANSWER)));
    await renderPage("/admin/graph", api);
    expect(await screen.findByTestId("admin-graph-page-root")).toBeTruthy();
    await screen.findByTestId("graph-list");
    expect(graphRequests(requests)[0]?.query.get("scope")).toBe("org");
    expect(screen.getByTestId("graph-audit-org")).toBeTruthy();
    expect(screen.getByTestId("graph-kind-user-checkbox")).toBeTruthy();
    expect(screen.getByTestId("graph-legend").textContent).toContain("Machine");
  });

  it("switches to a user: notice before, nothing read until the button, notice after", async () => {
    const { api, requests } = fakeApi(server(() => json(200, ANSWER)));
    const { router } = await renderPage("/admin/graph", api);
    await screen.findByTestId("graph-list");
    const user = userEvent.setup();
    await user.click(screen.getByTestId("graph-scope-user-radio"));
    expect(screen.getByTestId("graph-audit-notice").textContent).toContain("This view is recorded and visible to that user");
    await user.selectOptions(await screen.findByTestId("graph-scope-user-select"), "u-erin");
    // Picking the user is not the read: the gate says what the read records.
    const gate = await screen.findByTestId("graph-audit-gate");
    expect(gate.textContent).toContain("Erin");
    expect(screen.queryByTestId("graph-audit-recorded")).toBeNull();
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(graphRequests(requests).map((request) => request.query.get("scope"))).toEqual(["org"]);
    expect(router.state.location.search).toBe("?scope=user%3Au-erin");
    await user.click(screen.getByTestId("graph-audit-gate-btn"));
    await waitFor(() => expect(graphRequests(requests).at(-1)?.query.get("scope")).toBe("user:u-erin"));
    expect((await screen.findByTestId("graph-audit-recorded")).textContent).toContain("Erin");
  });

  it("reads nothing for a reloaded or history user scope until the button", async () => {
    const { api, requests } = fakeApi(server(() => json(200, ANSWER)));
    const { router } = await renderPage("/admin/graph?scope=user:u-erin", api);
    expect(await screen.findByTestId("graph-audit-gate")).toBeTruthy();
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(graphRequests(requests)).toHaveLength(0);
    expect(screen.queryByTestId("graph-widget")).toBeNull();
    await userEvent.click(screen.getByTestId("graph-audit-gate-btn"));
    await waitFor(() => expect(graphRequests(requests)).toHaveLength(1));
    // Away to the organisation and back: the user's graph is held again, not read again.
    await act(() => router.navigate("/admin/graph"));
    await waitFor(() => expect(graphRequests(requests).at(-1)?.query.get("scope")).toBe("org"));
    await act(() => router.navigate(-1));
    expect(await screen.findByTestId("graph-audit-gate")).toBeTruthy();
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(graphRequests(requests).map((request) => request.query.get("scope"))).toEqual(["user:u-erin", "org"]);
  });

  it("opens the admin's own id as their own graph: no gate, no audit notice", async () => {
    const { api, requests } = fakeApi(server(() => json(200, ANSWER)));
    await renderPage("/admin/graph?scope=user:u-admin", api);
    expect(await screen.findByTestId("graph-own-graph")).toBeTruthy();
    await waitFor(() => expect(graphRequests(requests)).toHaveLength(1));
    expect(screen.queryByTestId("graph-audit-gate")).toBeNull();
    expect(screen.queryByTestId("graph-audit-notice")).toBeNull();
    expect(screen.queryByTestId("graph-audit-recorded")).toBeNull();
  });

  it("picks a project scope", async () => {
    const { api, requests } = fakeApi(server(() => json(200, ANSWER)));
    await renderPage("/admin/graph", api);
    await screen.findByTestId("graph-list");
    const user = userEvent.setup();
    await user.click(screen.getByTestId("graph-scope-project-radio"));
    await user.selectOptions(screen.getByTestId("graph-scope-project-select"), "apollo");
    await waitFor(() => expect(graphRequests(requests).at(-1)?.query.get("scope")).toBe("project:apollo"));
  });

  it("falls back to an id field when the user list is refused", async () => {
    const { api, requests } = fakeApi(server(() => json(200, ANSWER), () => apiError(403, "forbidden")));
    await renderPage("/admin/graph", api);
    await screen.findByTestId("graph-list");
    const user = userEvent.setup();
    await user.click(screen.getByTestId("graph-scope-user-radio"));
    await user.type(await screen.findByTestId("graph-scope-user-input"), "u-erin");
    await user.click(screen.getByTestId("graph-scope-user-apply-btn"));
    await user.click(await screen.findByTestId("graph-audit-gate-btn"));
    await waitFor(() => expect(graphRequests(requests).at(-1)?.query.get("scope")).toBe("user:u-erin"));
  });

  it("asks for a reason, then reads again with it encoded", async () => {
    const { api, requests } = fakeApi(server((request) => request.headers.get("X-Access-Reason-Encoded")
      ? json(200, ANSWER) : apiError(400, "access_reason_required")));
    await renderPage("/admin/graph?scope=user:u-erin", api);
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("graph-audit-gate-btn"));
    await screen.findByTestId("graph-reason-required");
    expect(screen.getByTestId("graph-audit-notice")).toBeTruthy();
    await user.click(screen.getByTestId("graph-reason-btn"));
    const dialog = await screen.findByTestId("graph-reason-dialog");
    await user.type(within(dialog).getByTestId("graph-reason-dialog-input"), "Проверка доступа 17");
    await user.click(within(dialog).getByTestId("graph-reason-dialog-confirm-btn"));
    await screen.findByTestId("graph-list");
    const last = graphRequests(requests).at(-1);
    expect(decodeURIComponent(last?.headers.get("X-Access-Reason-Encoded") ?? "")).toBe("Проверка доступа 17");
    expect(last?.query.get("scope")).toBe("user:u-erin");
    expect(screen.getByTestId("graph-audit-recorded")).toBeTruthy();
  });

  it("shows the reason limit and sends a multi-line reason as one line", async () => {
    const { api, requests } = fakeApi(server((request) => request.headers.get("X-Access-Reason-Encoded")
      ? json(200, ANSWER) : apiError(400, "access_reason_required")));
    await renderPage("/admin/graph?scope=org", api);
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("graph-reason-btn"));
    const dialog = await screen.findByTestId("graph-reason-dialog");
    const input = within(dialog).getByTestId("graph-reason-dialog-input");
    expect(within(dialog).getByTestId("graph-reason-dialog-remaining").textContent).toBe("200 characters left");
    await user.click(input);
    await user.paste("x".repeat(201));
    expect(within(dialog).getByTestId("graph-reason-dialog-remaining").textContent).toBe("No characters left");
    expect(dialog.textContent).toContain("At most 200 characters.");
    expect((within(dialog).getByTestId("graph-reason-dialog-confirm-btn") as HTMLButtonElement).disabled).toBe(true);
    await user.clear(input);
    await user.type(input, "Incident 42{Enter}second\tline");
    expect(within(dialog).getByTestId("graph-reason-dialog-remaining").textContent).toBe("177 characters left");
    await user.click(within(dialog).getByTestId("graph-reason-dialog-confirm-btn"));
    await screen.findByTestId("graph-list");
    expect(decodeURIComponent(graphRequests(requests).at(-1)?.headers.get("X-Access-Reason-Encoded") ?? "")).toBe("Incident 42 second line");
  });

  it("keeps the dialog open with the error when the read with a reason fails", async () => {
    const { api } = fakeApi(server((request) => request.headers.get("X-Access-Reason-Encoded")
      ? apiError(503, "audit_unavailable") : apiError(400, "access_reason_required")));
    await renderPage("/admin/graph?scope=org", api);
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("graph-reason-btn"));
    const dialog = await screen.findByTestId("graph-reason-dialog");
    // A lone surrogate (a broken paste) is sent well-formed instead of throwing in encodeURIComponent.
    await user.type(within(dialog).getByTestId("graph-reason-dialog-input"), "Incident \uD83D review");
    await user.click(within(dialog).getByTestId("graph-reason-dialog-confirm-btn"));
    expect(await within(dialog).findByTestId("graph-reason-dialog-error")).toBeTruthy();
    expect((dialog as HTMLDialogElement).open).toBe(true);
  });
});
