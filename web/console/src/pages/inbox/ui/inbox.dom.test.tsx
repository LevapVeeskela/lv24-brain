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
import { InboxPage } from "./InboxPage";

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
    { path: "/inbox", element: <InboxPage /> },
    { path: "/knowledge/:kind/:id", element: <p data-testid="record-page">record page</p> },
  ], { initialEntries: [path] });
  render(
    <I18nProvider locale="en" onLocaleChange={() => undefined}>
      <SessionProvider session={session}><ApiProvider client={api}><RouterProvider router={router} /></ApiProvider></SessionProvider>
    </I18nProvider>,
  );
  return router;
}

const projects = () => json(200, { items: [{ id: "apollo", name: "Apollo" }, { id: "borealis", name: "Borealis" }] });
const proposal = (id: string, extra: Record<string, unknown> = {}) => ({
  id, projectId: "apollo", kind: "note", rule: "issue_closed", confidence: 0.75, connectionId: "github", externalId: "issue-7",
  title: `Proposal ${id}`, body: "Some text with [a link](https://example.test/x)", status: "pending", createdAt: "2026-12-09T10:00:00Z", updatedAt: "2026-12-10T10:00:00Z",
  citations: [{ url: "https://example.test/issues/7", title: "Issue 7" }, { url: "javascript:alert(1)", title: "Unsafe" }], ...extra,
});

function open(path: string, items: unknown[] | ((query: URLSearchParams) => unknown[]), onAction?: FakeHandler, role: Role = "member") {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/projects") return projects();
    if (request.method === "GET" && request.path === "/v1/proposals") return json(200, { items: typeof items === "function" ? items(request.query) : items });
    return onAction?.(request);
  });
  return { router: renderPage(path, api, role), requests };
}

/** The promotion route answering a new note. */
/** Promotion answers for the proposal in the path (the server echoes the promoted proposal). */
const promotes: FakeHandler = (request) => request.path.endsWith("/promotion")
  ? json(201, { proposal: proposal(/\/v1\/proposals\/([^/]+)\//.exec(request.path)?.[1] ?? "p1", { status: "promoted", promotedRecordId: "note_9" }), record: { kind: "note", id: "note_9", projectId: "apollo", reviewed: true }, already: false })
  : undefined;

describe("proposals page", () => {
  it("shows loading, then cards with kind, state, why and a safe source link", async () => {
    open("/inbox", [proposal("p1")]);
    expect(screen.getByTestId("inbox-proposals-page-root")).toBeTruthy();
    expect(await screen.findByTestId("inbox-loading")).toBeTruthy();
    const card = await screen.findByTestId("inbox-card");
    expect(within(card).getByRole("heading", { name: "Proposal p1" })).toBeTruthy();
    expect(card.querySelector(".inbox-preview a")?.getAttribute("href")).toBe("https://example.test/x");
    expect(card.textContent).toContain("rule issue_closed");
    expect(card.textContent).toContain("confidence 75%");
    expect(within(card).getByTestId("inbox-citation-link").getAttribute("href")).toBe("https://example.test/issues/7");
    expect(card.textContent).toContain("1 more source in the details");
  });

  it("explains an empty inbox and how proposals arrive", async () => {
    open("/inbox", []);
    const empty = await screen.findByTestId("inbox-empty");
    expect(empty.textContent).toContain("No proposals wait for you in Apollo");
    expect(empty.textContent).toContain("brain digest");
  });

  it("shows the error state with a retry", async () => {
    let fail = true;
    const { api } = fakeApi((request) => {
      if (request.path === "/v1/projects") return projects();
      return fail ? apiError(500, "internal") : json(200, { items: [proposal("p1")] });
    });
    renderPage("/inbox", api);
    const error = await screen.findByTestId("inbox-error");
    fail = false;
    await userEvent.click(within(error).getByRole("button"));
    expect(await screen.findByTestId("inbox-card")).toBeTruthy();
  });

  it("refuses an invalid address without a request", async () => {
    const { requests } = open("/inbox?state=open", []);
    expect(await screen.findByTestId("inbox-invalid-address")).toBeTruthy();
    expect(requests).toEqual([]);
  });

  it("keeps project and state in the URL, with back and forward", async () => {
    const { router, requests } = open("/inbox", (query) => query.get("project") === "borealis" ? [proposal("p5", { projectId: "borealis" })] : []);
    await screen.findByTestId("inbox-empty");
    await userEvent.selectOptions(screen.getByTestId("inbox-project-select"), "borealis");
    await screen.findByTestId("inbox-card");
    await userEvent.selectOptions(screen.getByTestId("inbox-state-select"), "all");
    await waitFor(() => expect(router.state.location.search).toBe("?project=borealis&state=all"));
    expect(requests.at(-1)?.query.has("status")).toBe(false);
    await act(() => router.navigate(-1));
    await waitFor(() => expect((screen.getByTestId("inbox-state-select") as HTMLSelectElement).value).toBe("waiting"));
    await act(() => router.navigate(-1));
    await waitFor(() => expect(screen.getByTestId("inbox-empty")).toBeTruthy());
    expect((screen.getByTestId("inbox-project-select") as HTMLSelectElement).value).toBe("apollo");
    await act(() => router.navigate(1));
    expect(await screen.findByTestId("inbox-card")).toBeTruthy();
  });

  it("promotes after saying what it writes; the default visibility is the server's; the link opens the record", async () => {
    const { router, requests } = open("/inbox", [proposal("p1"), proposal("p2")], promotes);
    const [first] = await screen.findAllByTestId("inbox-card");
    if (!first) throw new Error("no card");
    await userEvent.click(within(first).getByTestId("inbox-promote-btn"));
    const dialog = screen.getByTestId("inbox-promote-dialog");
    expect(within(dialog).getByTestId("inbox-promote-consequence").textContent).toContain("Creates a Note in Apollo");
    const select = within(dialog).getByTestId("inbox-visibility-select") as HTMLSelectElement;
    expect(select.value).toBe("");
    expect(dialog.textContent).toContain("out of the box: Project");
    await userEvent.click(within(dialog).getByTestId("inbox-promote-confirm-btn"));
    const link = await screen.findByTestId("inbox-record-link");
    expect(link.getAttribute("href")).toBe("/knowledge/note/note_9");
    await waitFor(() => expect(document.activeElement).toBe(link));
    expect(screen.getAllByTestId("inbox-card")).toHaveLength(1);
    const posts = requests.filter((request) => request.method === "POST");
    expect(posts.map((request) => request.path)).toEqual(["/v1/proposals/p1/promotion"]);
    expect(posts[0]?.body).toEqual({ projectId: "apollo" });
    await userEvent.click(link);
    expect(await screen.findByTestId("record-page")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/knowledge/note/note_9");
  });

  it("sends a chosen visibility", async () => {
    const { requests } = open("/inbox", [proposal("p1")], promotes);
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.selectOptions(screen.getByTestId("inbox-visibility-select"), "private");
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    await screen.findByTestId("inbox-record-link");
    expect(requests.find((request) => request.path.endsWith("/promotion"))?.body).toEqual({ projectId: "apollo", visibility: "private" });
  });

  it("offers a retry when another promotion holds the claim (409), with the same choices", async () => {
    let claimed = true;
    const { requests } = open("/inbox", [proposal("p1")], (request) => {
      if (!request.path.endsWith("/promotion")) return undefined;
      if (claimed) return apiError(409, "proposal_claimed", "held by another client");
      return promotes(request);
    });
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.selectOptions(screen.getByTestId("inbox-visibility-select"), "private");
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const refused = await screen.findByTestId("inbox-row-refused");
    expect(refused.getAttribute("data-reason")).toBe("claimed");
    claimed = false;
    await userEvent.click(within(refused).getByTestId("inbox-retry-btn"));
    expect(await screen.findByTestId("inbox-record-link")).toBeTruthy();
    expect(requests.filter((request) => request.method === "POST").map((request) => request.body)).toEqual([
      { projectId: "apollo", visibility: "private" }, { projectId: "apollo", visibility: "private" },
    ]);
  });

  it("explains a stale refusal in the server's words and promotes with force only after a second confirmation", async () => {
    const { requests } = open("/inbox", [proposal("p1", { status: "stale" })], (request) => {
      if (!request.path.endsWith("/promotion")) return undefined;
      return (request.body as Record<string, unknown>).force ? promotes(request) : apiError(409, "proposal_stale", "issue 7 was reopened");
    });
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const refused = await screen.findByTestId("inbox-row-refused");
    expect(within(refused).getByTestId("inbox-row-refused-message").textContent).toBe("issue 7 was reopened");
    await userEvent.click(within(refused).getByTestId("inbox-force-btn"));
    const again = screen.getByTestId("inbox-again-dialog");
    expect(within(again).getByTestId("inbox-again-consequence").textContent).toContain("as it was drawn");
    await userEvent.click(within(again).getByTestId("inbox-again-cancel-btn"));
    expect(requests.filter((request) => request.method === "POST")).toHaveLength(1);
    await userEvent.click(screen.getByTestId("inbox-force-btn"));
    await userEvent.click(screen.getByTestId("inbox-again-confirm-btn"));
    expect(await screen.findByTestId("inbox-record-link")).toBeTruthy();
    expect(requests.filter((request) => request.method === "POST").at(-1)?.body).toEqual({ projectId: "apollo", force: true });
  });

  it("offers Create anyway on a duplicate and sends allowDuplicate", async () => {
    const { requests } = open("/inbox", [proposal("p1")], (request) => {
      if (!request.path.endsWith("/promotion")) return undefined;
      if ((request.body as Record<string, unknown>).allowDuplicate) return promotes(request);
      const details = { record: { kind: "note", id: "note_7", projectId: "apollo" } };
      return json(409, { error: { code: "duplicate_record", message: "note \"note_7\" already records the same text", details } });
    });
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const refused = await screen.findByTestId("inbox-row-refused");
    expect(refused.textContent).toContain("note_7");
    const existing = within(refused).getByTestId("inbox-existing-record-link");
    expect([existing.textContent, existing.getAttribute("href")]).toEqual(["Open the existing record", "/knowledge/note/note_7"]);
    await userEvent.click(within(refused).getByTestId("inbox-duplicate-btn"));
    await userEvent.click(screen.getByTestId("inbox-again-confirm-btn"));
    expect(await screen.findByTestId("inbox-record-link")).toBeTruthy();
    expect(requests.filter((request) => request.method === "POST").at(-1)?.body).toEqual({ projectId: "apollo", allowDuplicate: true });
  });

  it("falls back to the server's words when a refusal names no record", async () => {
    open("/inbox", [proposal("p1")], () => apiError(409, "proposal_imported_elsewhere", "already imported into another project"));
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const refused = await screen.findByTestId("inbox-row-refused");
    expect(within(refused).getByTestId("inbox-row-refused-message").textContent).toBe("already imported into another project");
    expect(within(refused).queryByTestId("inbox-existing-record-link")).toBeNull();
  });

  it("says a promoted memory import is unreviewed and what that means, and the visibility it got", async () => {
    open("/inbox", [proposal("p1", { rule: "memory" })], () => json(201, {
      proposal: proposal("p1", { status: "promoted" }), record: { kind: "note", id: "note_9", projectId: "apollo", reviewed: false, visibility: "private" }, already: false,
    }));
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const promoted = await screen.findByTestId("inbox-promoted");
    expect(promoted.getAttribute("data-reviewed")).toBe("false");
    expect(within(promoted).getByTestId("inbox-promoted-unreviewed").textContent).toContain("stays out of search, record lists and the context given to agents");
    expect(within(promoted).getByTestId("inbox-promoted-visibility").textContent).toBe("Who can read it: Private.");
    expect(within(promoted).getByTestId("inbox-record-link").getAttribute("href")).toBe("/knowledge/note/note_9");
  });

  it("shows a refused visibility (403) at the choice and keeps the dialog open; another choice goes through", async () => {
    const { requests } = open("/inbox", [proposal("p1")], (request) => (request.body as Record<string, unknown>).visibility
      ? apiError(403, "visibility_not_allowed", "your role cannot give a record visibility project")
      : promotes(request));
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.selectOptions(screen.getByTestId("inbox-visibility-select"), "project");
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const dialog = await screen.findByTestId("inbox-promote-dialog");
    await waitFor(() => expect(dialog.textContent).toContain("The server refused this visibility: your role cannot give a record visibility project"));
    const select = within(dialog).getByTestId("inbox-visibility-select") as HTMLSelectElement;
    expect([select.value, select.getAttribute("aria-invalid")]).toEqual(["project", "true"]);
    expect(screen.queryByTestId("inbox-row-error")).toBeNull();
    await userEvent.selectOptions(select, "");
    await userEvent.click(within(dialog).getByTestId("inbox-promote-confirm-btn"));
    expect(await screen.findByTestId("inbox-record-link")).toBeTruthy();
    expect(requests.filter((request) => request.method === "POST").map((request) => request.body)).toEqual([
      { projectId: "apollo", visibility: "project" }, { projectId: "apollo" },
    ]);
  });

  it("offers a decision's status (proposed by default, as brain promote) and only for a decision", async () => {
    const { requests } = open("/inbox", [proposal("p1", { kind: "decision" }), proposal("p2")], () => json(201, {
      proposal: proposal("x", { status: "promoted" }), record: { kind: "decision", id: "decision_1", projectId: "apollo" }, already: false,
    }));
    const [decision, note] = await screen.findAllByTestId("inbox-card");
    if (!decision || !note) throw new Error("no cards");
    await userEvent.click(within(note).getByTestId("inbox-promote-btn"));
    expect(screen.queryByTestId("inbox-decision-status-select")).toBeNull();
    await userEvent.click(screen.getByTestId("inbox-promote-cancel-btn"));
    await userEvent.click(within(decision).getByTestId("inbox-promote-btn"));
    const status = screen.getByTestId("inbox-decision-status-select") as HTMLSelectElement;
    expect(status.value).toBe("");
    await userEvent.selectOptions(status, "accepted");
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    await screen.findByTestId("inbox-record-link");
    expect(requests.filter((request) => request.method === "POST").map((request) => request.body)).toEqual([{ projectId: "apollo", status: "accepted" }]);
  });

  it("shows an earlier promotion as success with its existing record", async () => {
    open("/inbox?state=all", [proposal("p1")], (request) => request.path.endsWith("/promotion")
      ? json(200, { proposal: proposal("p1", { status: "promoted" }), record: { kind: "note", id: "note_3", projectId: "apollo" }, already: true })
      : undefined);
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const notice = await screen.findByTestId("inbox-promoted");
    expect(notice.textContent).toContain("was promoted earlier");
    expect(within(notice).getByTestId("inbox-record-link").getAttribute("href")).toBe("/knowledge/note/note_3");
  });

  it("says when an earlier promotion's record is gone, without a dead link", async () => {
    open("/inbox", [proposal("p1")], (request) => request.path.endsWith("/promotion")
      ? json(200, { proposal: proposal("p1", { status: "promoted" }), record: { kind: "note", id: "note_3", projectId: "apollo" }, already: true, recordMissing: true })
      : undefined);
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    expect((await screen.findByTestId("inbox-promoted")).textContent).toContain("no longer exists");
    expect(screen.queryByTestId("inbox-record-link")).toBeNull();
  });

  it("explains an unsupported kind with no way on but the CLI", async () => {
    open("/inbox", [proposal("p1")], (request) => request.path.endsWith("/promotion") ? apiError(422, "proposal_kind_unsupported", "no idea records") : undefined);
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    const refused = await screen.findByTestId("inbox-row-refused");
    expect(refused.textContent).toContain("brain promote");
    expect(within(refused).queryByTestId("inbox-retry-btn")).toBeNull();
    expect(within(refused).queryByTestId("inbox-force-btn")).toBeNull();
  });

  it("re-reads a proposal dismissed elsewhere: it leaves the waiting list", async () => {
    open("/inbox", [proposal("p1")], (request) => {
      if (request.path.endsWith("/promotion")) return apiError(409, "proposal_dismissed", "dismissed");
      if (request.path === "/v1/proposals/p1") return json(200, proposal("p1", { status: "dismissed" }));
      return undefined;
    });
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    expect((await screen.findByTestId("inbox-event")).textContent).toContain("Dismissed");
    expect(await screen.findByTestId("inbox-empty")).toBeTruthy();
  });

  it("dismisses after saying it is final, and focuses the next row", async () => {
    const { requests } = open("/inbox", [proposal("p1"), proposal("p2")], (request) =>
      request.path === "/v1/proposals/p1/reject" ? json(200, proposal("p1", { status: "dismissed" })) : undefined);
    const [first] = await screen.findAllByTestId("inbox-card");
    if (!first) throw new Error("no card");
    await userEvent.click(within(first).getByTestId("inbox-dismiss-btn"));
    expect(screen.getByTestId("inbox-dismiss-consequence").textContent).toContain("final");
    await userEvent.type(screen.getByTestId("inbox-reason-input"), "noise{Enter}и шум");
    expect(screen.getByTestId("inbox-reason-count").textContent).toBe(`${new TextEncoder().encode("noise и шум").length} of 500 bytes`);
    await userEvent.click(screen.getByTestId("inbox-dismiss-confirm-btn"));
    await waitFor(() => expect(screen.getAllByTestId("inbox-card")).toHaveLength(1));
    await waitFor(() => expect(document.activeElement).toBe(screen.getByTestId("inbox-card")));
    expect(screen.getByTestId("inbox-event").textContent).toContain("Dismissed");
    expect(requests.at(-1)?.body).toEqual({ projectId: "apollo", reason: "noise и шум" });
  });

  it("shows a refusal (403) on the row", async () => {
    open("/inbox", [proposal("p1")], (request) => request.path.endsWith("/reject") ? apiError(403, "forbidden") : undefined);
    await userEvent.click(await screen.findByTestId("inbox-dismiss-btn"));
    await userEvent.click(screen.getByTestId("inbox-dismiss-confirm-btn"));
    expect(await screen.findByTestId("inbox-row-error")).toBeTruthy();
  });

  it("links a promoted proposal to its record (server ids are kind_<hex>)", async () => {
    open("/inbox?state=promoted", [proposal("p3", { kind: "attempt", status: "promoted", promotedRecordId: "attempt_813365f7e29e96b0e4dabc69" })]);
    const card = await screen.findByTestId("inbox-card");
    expect(within(card).getByRole("link", { name: "attempt_813365f7e29e96b0e4dabc69" }).getAttribute("href")).toBe("/knowledge/attempt/attempt_813365f7e29e96b0e4dabc69");
    expect(within(card).queryByTestId("inbox-promote-btn")).toBeNull();
    expect(within(card).queryByTestId("inbox-dismiss-btn")).toBeNull();
  });

  it("offers promote on a stale proposal (the server decides) and explains an idea instead", async () => {
    open("/inbox", [proposal("p1", { status: "stale" }), proposal("p2", { kind: "idea" })]);
    const [stale, idea] = await screen.findAllByTestId("inbox-card");
    if (!stale || !idea) throw new Error("no cards");
    expect(within(stale).getByTestId("inbox-promote-btn")).toBeTruthy();
    expect(within(idea).queryByTestId("inbox-promote-btn")).toBeNull();
    expect(within(idea).getByTestId("inbox-promote-blocked").textContent).toContain("brain promote");
    expect(within(idea).getByTestId("inbox-dismiss-btn")).toBeTruthy();
  });

  it("renders an inline image of an untrusted body as its alt text, or [image] without one", async () => {
    const png = "data:image/png;base64,iVBORw0KGgo=";
    open("/inbox", [proposal("p1", { body: `![Sign in again](${png}) and ![](${png})`, citations: [] })]);
    const preview = (await screen.findByTestId("inbox-card")).querySelector(".inbox-preview");
    expect(preview?.querySelector("img")).toBeNull();
    expect([...(preview?.querySelectorAll('[data-testid="inbox-image-alt"]') ?? [])].map((item) => item.textContent)).toEqual(["[Sign in again]", "[image]"]);
  });

  it("renders in-app links of an untrusted body as plain text, external ones as links", async () => {
    open("/inbox", [proposal("p1", { body: "See [settings](/admin/settings) and [docs](https://example.test/d)", citations: [] })]);
    const card = await screen.findByTestId("inbox-card");
    const preview = card.querySelector(".inbox-preview");
    expect(preview?.textContent).toContain("settings");
    expect([...(preview?.querySelectorAll("a") ?? [])].map((link) => link.getAttribute("href"))).toEqual(["https://example.test/d"]);
    expect(preview?.querySelector("span")?.textContent).toBe("settings");
  });

  it("a role without write access gets the explanation and no promote or dismiss", async () => {
    open("/inbox", [proposal("p1"), proposal("p2", { kind: "idea" })], undefined, "viewer");
    const cards = await screen.findAllByTestId("inbox-card");
    expect(screen.getByTestId("inbox-read-only").textContent).toContain("ask an administrator for write access");
    for (const card of cards) {
      for (const id of ["inbox-promote-btn", "inbox-dismiss-btn", "inbox-promote-blocked"]) expect(within(card).queryByTestId(id)).toBeNull();
      expect(within(card).getByTestId("inbox-detail-btn")).toBeTruthy();
    }
  });

  it("says in a stale proposal's dialog, before the click, that the server will ask to confirm", async () => {
    open("/inbox", [proposal("p1", { status: "stale" }), proposal("p2")]);
    const [stale, pending] = await screen.findAllByTestId("inbox-card");
    if (!stale || !pending) throw new Error("no cards");
    await userEvent.click(within(stale).getByTestId("inbox-promote-btn"));
    expect(screen.getByTestId("inbox-promote-stale").textContent).toContain("(Promote anyway)");
    await userEvent.click(screen.getByTestId("inbox-promote-cancel-btn"));
    await userEvent.click(within(pending).getByTestId("inbox-promote-btn"));
    expect(screen.queryByTestId("inbox-promote-stale")).toBeNull();
  });

  it("does not carry force or allowDuplicate into a fresh promotion of another proposal", async () => {
    const { requests } = open("/inbox?state=all", [proposal("p1", { status: "stale" }), proposal("p2")], (request) => {
      if (!request.path.endsWith("/promotion")) return undefined;
      const body = request.body as Record<string, unknown>;
      return request.path.includes("/p1/") && !body.force ? apiError(409, "proposal_stale", "changed") : promotes(request);
    });
    const [first, second] = await screen.findAllByTestId("inbox-card");
    if (!first || !second) throw new Error("no cards");
    await userEvent.click(within(first).getByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    await userEvent.click(await within(first).findByTestId("inbox-force-btn"));
    await userEvent.click(screen.getByTestId("inbox-again-confirm-btn"));
    await screen.findByTestId("inbox-record-link");
    await userEvent.click(within(second).getByTestId("inbox-promote-btn"));
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    await waitFor(() => expect(requests.filter((request) => request.method === "POST")).toHaveLength(3));
    expect(requests.filter((request) => request.method === "POST").map((request) => [request.path, request.body])).toEqual([
      ["/v1/proposals/p1/promotion", { projectId: "apollo" }],
      ["/v1/proposals/p1/promotion", { projectId: "apollo", force: true }],
      ["/v1/proposals/p2/promotion", { projectId: "apollo" }],
    ]);
  });

  it("keeps a 403 that is not visibility_not_allowed on the row, even with a chosen visibility", async () => {
    open("/inbox", [proposal("p1")], () => apiError(403, "forbidden", "insufficient project role"));
    await userEvent.click(await screen.findByTestId("inbox-promote-btn"));
    await userEvent.selectOptions(screen.getByTestId("inbox-visibility-select"), "private");
    await userEvent.click(screen.getByTestId("inbox-promote-confirm-btn"));
    expect(await screen.findByTestId("inbox-row-error")).toBeTruthy();
    await waitFor(() => expect(screen.getByTestId("inbox-promote-dialog").hasAttribute("open")).toBe(false));
  });

  it("opens the detail in a dialog that reads the proposal in full and returns focus on close", async () => {
    open("/inbox", [proposal("p1")], (request) =>
      request.path === "/v1/proposals/p1" ? json(200, proposal("p1", { sections: [{ heading: "Result", body: "it worked" }] })) : undefined);
    const button = await screen.findByTestId("inbox-detail-btn");
    await userEvent.click(button);
    const dialog = await screen.findByTestId("inbox-detail-dialog");
    expect(await within(dialog).findByText("it worked")).toBeTruthy();
    expect(within(dialog).getAllByTestId("inbox-citation-link")).toHaveLength(1);
    expect(dialog.textContent).toContain("Unsafe");
    await userEvent.click(within(dialog).getByTestId("inbox-detail-close-btn"));
    await waitFor(() => expect(screen.queryByTestId("inbox-detail-dialog")).toBeNull());
    expect(document.activeElement).toBe(button);
  });

  it("opens the detail full-screen on a phone", async () => {
    setViewport(375);
    open("/inbox", [proposal("p1")], (request) => request.path === "/v1/proposals/p1" ? json(200, proposal("p1")) : undefined);
    await userEvent.click(await screen.findByTestId("inbox-detail-btn"));
    expect((await screen.findByTestId("inbox-detail-dialog")).classList.contains("dialog-fullscreen")).toBe(true);
  });

  it("an admin reads only their own proposals (user=me): no audited cross-user read", async () => {
    const { requests } = open("/inbox", [proposal("p1")], (request) =>
      request.path === "/v1/proposals/p1" ? json(200, proposal("p1")) : undefined, "admin");
    await userEvent.click(await screen.findByTestId("inbox-detail-btn"));
    await screen.findByTestId("inbox-detail-dialog");
    const reads = requests.filter((request) => request.path.startsWith("/v1/proposals"));
    expect(reads.length).toBe(2);
    expect(reads.every((request) => request.query.get("user") === "me")).toBe(true);
  });
});
