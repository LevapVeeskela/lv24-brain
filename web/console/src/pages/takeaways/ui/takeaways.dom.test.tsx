// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { InMemorySessionGateway, SessionProvider, SessionStore } from "@/entities/session";
import { ApiProvider, type ApiClient } from "@/shared/api";
import type { Capability } from "@/shared/config";
import { I18nProvider } from "@/shared/i18n";
import { apiError, fakeApi, json, type FakeHandler } from "@/entities/record/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { TakeawaysPage } from "./TakeawaysPage";

useDom();

const MEMBER: Capability[] = ["records.read_shared", "records.read_own_private", "records.write", "records.share_own", "machines.read_own"];
const ADMIN: Capability[] = [...MEMBER, "records.read_others_private", "users.manage", "projects.manage", "audit.read"];
const VIEWER: Capability[] = ["records.read_shared", "records.read_own_private", "machines.read_own"];
const CAPABILITIES = { member: MEMBER, admin: ADMIN, viewer: VIEWER };
type Role = keyof typeof CAPABILITIES;

function renderPage(path: string, api: ApiClient, role: Role = "member") {
  const principal = { id: `u-${role}`, login: role, displayName: role, role, capabilities: CAPABILITIES[role] };
  const session = new SessionStore(new InMemorySessionGateway(principal));
  void session.bootstrap();
  const router = createMemoryRouter([
    { path: "/takeaways", element: <TakeawaysPage /> },
    { path: "/sessions/:id", element: <p>session page</p> },
  ], { initialEntries: [path] });
  render(
    <I18nProvider locale="en" onLocaleChange={() => undefined}>
      <SessionProvider session={session}><ApiProvider client={api}><RouterProvider router={router} /></ApiProvider></SessionProvider>
    </I18nProvider>,
  );
  return router;
}

const projects = () => json(200, { items: [{ id: "apollo", name: "Apollo" }] });
const takeaway = (id: string, status: string, extra: Record<string, unknown> = {}) => ({
  id, projectId: "apollo", status, polarity: "positive", category: "tooling", trigger: `when ${id}`, recommendation: `Do ${id}`,
  seen: 2, helpful: { up: 1, down: 0 }, session: "ses-1", evidence: [{ kind: "note", id: "note-1" }],
  createdAt: "2026-12-09T10:00:00Z", updatedAt: "2026-12-10T10:00:00Z", ...extra,
});

function open(path: string, rows: Record<string, unknown[]>, onAction?: FakeHandler, role: Role = "member") {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/projects") return projects();
    if (request.method === "GET" && request.path === "/v1/takeaways") return json(200, { items: rows[request.query.get("status") ?? ""] ?? [] });
    return onAction?.(request);
  });
  return { router: renderPage(path, api, role), requests };
}

describe("takeaways page", () => {
  it("shows loading, then cards with the session link, evidence and counts", async () => {
    open("/takeaways", { proposed: [takeaway("t1", "proposed")] });
    expect(screen.getByTestId("takeaways-list-page-root")).toBeTruthy();
    expect(await screen.findByTestId("takeaways-loading")).toBeTruthy();
    const card = await screen.findByTestId("takeaways-card");
    expect(within(card).getByRole("heading", { name: "Do t1" })).toBeTruthy();
    expect(within(card).getByTestId("takeaways-session-link").getAttribute("href")).toBe("/sessions/ses-1");
    expect(within(card).getByTestId("takeaways-evidence-link").getAttribute("href")).toBe("/knowledge/note/note-1");
    expect(card.textContent).toContain("1 helpful, 0 not helpful");
    expect(card.textContent).toContain("in 2 sessions");
  });

  it("explains an empty tab and tells it apart from filters without results", async () => {
    open("/takeaways", {});
    expect((await screen.findByTestId("takeaways-empty")).textContent).toContain("reflection");
    await userEvent.selectOptions(screen.getByTestId("takeaways-project-select"), "apollo");
    await waitFor(() => expect(screen.getByTestId("takeaways-empty").textContent).toContain("match these filters"));
  });

  it("shows the error state with a retry", async () => {
    let fail = true;
    const { api } = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      return fail ? apiError(500, "internal") : json(200, { items: [takeaway("t1", "proposed")] });
    });
    renderPage("/takeaways", api);
    const error = await screen.findByTestId("takeaways-error");
    fail = false;
    await userEvent.click(within(error).getByRole("button"));
    expect(await screen.findByTestId("takeaways-card")).toBeTruthy();
  });

  it("refuses an invalid address without a request", async () => {
    const { requests } = open("/takeaways?tab=open", {});
    expect(await screen.findByTestId("takeaways-invalid-address")).toBeTruthy();
    expect(requests).toEqual([]);
  });

  it("keeps the tab and filters in the URL, with back and forward", async () => {
    const { router, requests } = open("/takeaways?q=cache", { accepted: [takeaway("t2", "accepted")] });
    await screen.findByTestId("takeaways-empty");
    expect((screen.getByTestId("takeaways-search-input") as HTMLInputElement).value).toBe("cache");
    await userEvent.click(screen.getByTestId("takeaways-tab-accepted"));
    await screen.findByTestId("takeaways-card");
    expect(router.state.location.search).toBe("?tab=accepted&q=cache");
    expect(requests.at(-1)?.query.get("query")).toBe("cache");
    await act(() => router.navigate(-1));
    await waitFor(() => expect(screen.getByTestId("takeaways-tab-proposed").getAttribute("aria-selected")).toBe("true"));
    expect(screen.getByTestId("takeaways-empty")).toBeTruthy();
    await act(() => router.navigate(1));
    await waitFor(() => expect(screen.getByTestId("takeaways-tab-accepted").getAttribute("aria-selected")).toBe("true"));
    expect(screen.getByTestId("takeaways-card")).toBeTruthy();
  });

  it("moves between tabs with the arrow keys", async () => {
    open("/takeaways", { proposed: [takeaway("t1", "proposed")], accepted: [] });
    await screen.findByTestId("takeaways-card");
    screen.getByTestId("takeaways-tab-proposed").focus();
    await userEvent.keyboard("{ArrowRight}");
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId("takeaways-tab-accepted")));
    expect(screen.getByTestId("takeaways-tab-accepted").getAttribute("aria-selected")).toBe("true");
    await userEvent.keyboard("{End}");
    expect(screen.getByTestId("takeaways-tab-retired").getAttribute("aria-selected")).toBe("true");
  });

  it("confirms accept with its consequence, moves the row and focuses the next one", async () => {
    const { requests } = open("/takeaways", { proposed: [takeaway("t1", "proposed"), takeaway("t2", "proposed")] }, (request) =>
      request.path === "/v1/takeaways/t1/status" ? json(200, takeaway("t1", "accepted")) : undefined);
    const [first] = await screen.findAllByTestId("takeaways-card");
    if (!first) throw new Error("no card");
    await userEvent.click(within(first).getByTestId("takeaways-accept-btn"));
    const dialog = screen.getByTestId("takeaways-confirm-dialog");
    expect(within(dialog).getByTestId("takeaways-confirm-consequence").textContent).toContain("lessons of new sessions in Apollo");
    expect(within(dialog).queryByTestId("takeaways-reason-input")).toBeNull();
    await userEvent.click(within(dialog).getByTestId("takeaways-confirm-btn"));
    await waitFor(() => expect(screen.getAllByTestId("takeaways-card")).toHaveLength(1));
    expect(screen.getByTestId("takeaways-event").textContent).toContain("Accepted tab");
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId("takeaways-card")));
    expect(requests.at(-1)?.body).toMatchObject({ status: "accepted" });
  });

  it("asks for an optional reason on reject, refuses one over 500 bytes, and cancel sends nothing", async () => {
    const { requests } = open("/takeaways", { proposed: [takeaway("t1", "proposed")] }, (request) =>
      request.path === "/v1/takeaways/t1/status" ? json(200, takeaway("t1", "rejected")) : undefined);
    await userEvent.click(await screen.findByTestId("takeaways-reject-btn"));
    const dialog = screen.getByTestId("takeaways-confirm-dialog");
    expect(within(dialog).getByTestId("takeaways-confirm-consequence").textContent).toContain("cannot be undone");
    await userEvent.click(within(dialog).getByTestId("takeaways-confirm-cancel-btn"));
    expect(requests.some((request) => request.method === "POST")).toBe(false);
    await userEvent.click(screen.getByTestId("takeaways-reject-btn"));
    const input = screen.getByTestId("takeaways-reason-input");
    await userEvent.click(input);
    await userEvent.paste("я".repeat(251));
    expect((screen.getByTestId("takeaways-confirm-btn") as HTMLButtonElement).disabled).toBe(true);
    await userEvent.clear(input);
    await userEvent.type(input, "duplicate");
    await userEvent.click(screen.getByTestId("takeaways-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("takeaways-event").textContent).toContain("Rejected tab"));
    expect(requests.at(-1)?.body).toMatchObject({ status: "rejected", reason: "duplicate" });
    expect(await screen.findByTestId("takeaways-empty")).toBeTruthy();
  });

  it("says when the takeaway changed elsewhere (409) and shows it as stored", async () => {
    open("/takeaways", { proposed: [takeaway("t1", "proposed")] }, (request) => {
      if (request.method === "POST") return apiError(409, "takeaway_stale");
      if (request.path === "/v1/takeaways/t1") return json(200, takeaway("t1", "proposed", { recommendation: "Do it differently" }));
      return undefined;
    });
    await userEvent.click(await screen.findByTestId("takeaways-accept-btn"));
    await userEvent.click(screen.getByTestId("takeaways-confirm-btn"));
    expect(await screen.findByTestId("takeaways-row-changed")).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Do it differently" })).toBeTruthy();
  });

  it("shows a refusal (403) on the row", async () => {
    open("/takeaways", { proposed: [takeaway("t1", "proposed")] }, (request) => request.method === "POST" ? apiError(403, "forbidden") : undefined);
    await userEvent.click(await screen.findByTestId("takeaways-accept-btn"));
    await userEvent.click(screen.getByTestId("takeaways-confirm-btn"));
    expect(await screen.findByTestId("takeaways-row-error")).toBeTruthy();
    expect(screen.getByTestId("takeaways-card")).toBeTruthy();
  });

  it("edits the text of a proposed takeaway: checks it as typed, writes it back whole, says it was saved", async () => {
    const row = takeaway("t1", "proposed", { trigger: "when the build cache is cold" });
    const document = (extra: Record<string, unknown> = {}) => ({
      ...row, schemaVersion: 1, scope: "project", origin: "agent", confidence: 0.5, fingerprint: "sha256:abc", ...extra,
    });
    const { requests } = open("/takeaways", { proposed: [row] }, (request) => {
      if (request.method === "GET" && request.path === "/v1/takeaways/t1") return json(200, document());
      if (request.method === "PUT") return json(200, document({ recommendation: "Warm the cache before the run", updatedAt: "2026-12-10T10:05:00Z" }));
      return undefined;
    });
    await userEvent.click(await screen.findByTestId("takeaways-edit-btn"));
    const dialog = screen.getByTestId("takeaways-edit-dialog");
    const save = within(dialog).getByTestId("takeaways-edit-save-btn") as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    const input = within(dialog).getByTestId("takeaways-edit-recommendation-input") as HTMLInputElement;
    expect(input.value).toBe("Do t1");
    await userEvent.clear(input);
    await userEvent.type(input, "Warm");
    expect(dialog.textContent).toContain("8 to 300 characters, on one line.");
    expect(save.disabled).toBe(true);
    await userEvent.type(input, " the cache before the run");
    expect(save.disabled).toBe(false);
    await userEvent.click(save);
    expect(await screen.findByTestId("takeaways-row-edited")).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Warm the cache before the run" })).toBeTruthy();
    await waitFor(() => expect(screen.getByTestId("takeaways-edit-dialog").hasAttribute("open")).toBe(false));
    const put = requests.find((request) => request.method === "PUT");
    expect(put?.body).toMatchObject({ takeaway: { id: "t1", recommendation: "Warm the cache before the run", trigger: "when the build cache is cold", fingerprint: "sha256:abc" }, expectedUpdatedAt: "2026-12-10T10:00:00Z" });
  });

  it("keeps the edit dialog open with the server's reason on a 400, and shows the stored version on a 409", async () => {
    let answer = () => apiError(400, "invalid_recommendation", "takeaway.recommendation: must contain at least 4 letters or digits");
    const row = takeaway("t1", "proposed", { recommendation: "Warm the cache first" });
    const document = { ...row, schemaVersion: 1, scope: "project", origin: "agent", confidence: 0.5, fingerprint: "sha256:abc" };
    open("/takeaways", { proposed: [row] }, (request) => {
      if (request.method === "PUT") return answer();
      if (request.path === "/v1/takeaways/t1") return json(200, request.method === "GET" && answer.name === "stale" ? { ...document, recommendation: "Changed on another machine" } : document);
      return undefined;
    });
    await userEvent.click(await screen.findByTestId("takeaways-edit-btn"));
    await userEvent.type(screen.getByTestId("takeaways-edit-trigger-input"), " cache");
    await userEvent.click(screen.getByTestId("takeaways-edit-save-btn"));
    const refused = await screen.findByTestId("takeaways-edit-refused");
    expect(refused.textContent).toContain("must contain at least 4 letters or digits");
    expect((screen.getByTestId("takeaways-edit-trigger-input") as HTMLInputElement).value).toBe("when t1 cache");
    answer = function stale() { return apiError(409, "takeaway_stale"); };
    await userEvent.click(screen.getByTestId("takeaways-edit-save-btn"));
    expect(await screen.findByTestId("takeaways-row-changed")).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Changed on another machine" })).toBeTruthy();
    await waitFor(() => expect(screen.getByTestId("takeaways-edit-dialog").hasAttribute("open")).toBe(false));
  });

  it("a role without write access gets the explanation and no status or edit actions; votes stay", async () => {
    open("/takeaways", { proposed: [takeaway("t1", "proposed")] }, undefined, "viewer");
    const card = await screen.findByTestId("takeaways-card");
    expect(screen.getByTestId("takeaways-read-only").textContent).toContain("ask an administrator for write access");
    for (const id of ["takeaways-accept-btn", "takeaways-reject-btn", "takeaways-edit-btn"]) expect(within(card).queryByTestId(id)).toBeNull();
    expect(within(card).getByTestId("takeaways-helpful-btn")).toBeTruthy();
  });

  it("a member gets no read-only explanation", async () => {
    open("/takeaways", { proposed: [takeaway("t1", "proposed")] });
    await screen.findByTestId("takeaways-card");
    expect(screen.queryByTestId("takeaways-read-only")).toBeNull();
  });

  it("offers the text edit only on a proposed takeaway", async () => {
    open("/takeaways?tab=accepted", { accepted: [takeaway("t1", "accepted")] });
    await screen.findByTestId("takeaways-card");
    expect(screen.queryByTestId("takeaways-edit-btn")).toBeNull();
  });

  it("votes and says a second vote is not counted", async () => {
    open("/takeaways?tab=accepted", { accepted: [takeaway("t1", "accepted")] }, (request) =>
      request.path === "/v1/takeaways/t1/feedback" ? apiError(409, "already_voted") : undefined);
    await userEvent.click(await screen.findByTestId("takeaways-helpful-btn"));
    expect(await screen.findByTestId("takeaways-row-voted")).toBeTruthy();
    expect(screen.queryByTestId("takeaways-accept-btn")).toBeNull();
    expect(screen.getByTestId("takeaways-retire-btn")).toBeTruthy();
  });

  it("shows no actions on a final takeaway", async () => {
    open("/takeaways?tab=retired", { retired: [takeaway("t1", "retired")] });
    const card = await screen.findByTestId("takeaways-card");
    expect(within(card).queryAllByRole("button")).toEqual([]);
  });

  it("an admin reads only their own takeaways (createdBy=me): no audited cross-user read", async () => {
    const { requests } = open("/takeaways", { proposed: [] }, undefined, "admin");
    await screen.findByTestId("takeaways-empty");
    const reads = requests.filter((request) => request.path === "/v1/takeaways");
    expect(reads.length).toBeGreaterThan(0);
    expect(reads.every((request) => request.query.get("createdBy") === "me")).toBe(true);
  });

  it("fits a phone width", async () => {
    setViewport(375);
    open("/takeaways", { proposed: [takeaway("t1", "proposed")] });
    expect(await screen.findByTestId("takeaways-card")).toBeTruthy();
  });
});
