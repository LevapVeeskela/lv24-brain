// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, RouterProvider } from "react-router";
import { InMemorySessionGateway, SessionProvider, SessionStore } from "@/entities/session";
import { ApiProvider, type ApiClient } from "@/shared/api";
import type { Capability } from "@/shared/config";
import { I18nProvider } from "@/shared/i18n";
import { KnowledgePage } from "./KnowledgePage";
import { KnowledgeRecordPage } from "./KnowledgeRecordPage";
import { apiError, fakeApi, json, type FakeHandler } from "@/entities/record/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";

useDom();

const MEMBER: Capability[] = ["records.read_shared", "records.read_own_private", "records.write", "records.share_own", "machines.read_own"];
const ADMIN: Capability[] = [...MEMBER, "records.read_others_private", "users.manage", "projects.manage", "audit.read"];

/** The page on a memory router with the providers app/ gives it (session, language, API client). */
function renderPage(path: string, api: ApiClient, role: "member" | "admin" = "member") {
  const principal = { id: `u-${role}`, login: role, displayName: role, role, capabilities: role === "admin" ? ADMIN : MEMBER };
  const session = new SessionStore(new InMemorySessionGateway(principal));
  void session.bootstrap();
  const router = createMemoryRouter([{ path: "/knowledge", element: <KnowledgePage /> }, { path: "/knowledge/:kind/:id", element: <KnowledgeRecordPage /> }], { initialEntries: [path] });
  return {
    router,
    ...render(
      <I18nProvider locale="en" onLocaleChange={() => undefined}>
        <SessionProvider session={session}><ApiProvider client={api}><RouterProvider router={router} /></ApiProvider></SessionProvider>
      </I18nProvider>,
    ),
  };
}

const ME = "u-member";
const projects = () => json(200, { items: [{ id: "apollo", name: "Apollo" }, { id: "borealis", name: "Borealis" }] });
const note = (id: string, extra: Record<string, unknown> = {}) => ({ id, projectId: "apollo", title: `Note ${id}`, createdBy: ME, visibility: "project", revision: 1, ...extra });

function open(path: string, handler: FakeHandler) {
  const { api, requests } = fakeApi(handler);
  return { ...renderPage(path, api), requests };
}

describe("knowledge page", () => {
  it("shows loading, then the filled list with record links", async () => {
    open("/knowledge", (request) => request.path === "/v1/projects" ? projects() : json(200, { items: [note("n1"), note("n2", { createdBy: "u-other", visibility: "private" })] }));
    expect(await screen.findByTestId("knowledge-browse-page-root")).toBeTruthy();
    const table = await screen.findByTestId("knowledge-list-table");
    const links = within(table).getAllByTestId("knowledge-record-link");
    expect(links.map((link) => link.getAttribute("href"))).toEqual(["/knowledge/note/n1", "/knowledge/note/n2"]);
    expect(table.textContent).toContain("You");
    expect(table.textContent).toContain("Another user");
  });

  it("shows cards instead of a table at phone width", async () => {
    setViewport(375);
    open("/knowledge", (request) => request.path === "/v1/projects" ? projects() : json(200, { items: [note("n1")] }));
    expect((await screen.findByTestId("knowledge-list-table")).getAttribute("data-layout")).toBe("cards");
    expect(screen.getByTestId("knowledge-record-link").getAttribute("href")).toBe("/knowledge/note/n1");
  });

  it("tells an empty project apart from a search without results", async () => {
    const view = open("/knowledge?project=borealis&kind=attempt", (request) => request.path === "/v1/projects" ? projects() : json(200, { items: [] }));
    expect(await screen.findByTestId("knowledge-empty")).toBeTruthy();
    expect(view.requests.some((request) => request.path === "/v1/projects/borealis/attempts")).toBe(true);
    cleanup();
    open("/knowledge?q=nothing", (request) => request.path === "/v1/projects" ? projects() : json(200, { items: [] }));
    expect((await screen.findByTestId("knowledge-no-results")).textContent).toContain("nothing");
    expect(screen.queryByTestId("knowledge-empty")).toBeNull();
  });

  it("shows the error state with a retry", async () => {
    let fail = true;
    open("/knowledge", (request) => {
      if (request.path === "/v1/projects") return projects();
      return fail ? apiError(500, "internal") : json(200, { items: [note("n1")] });
    });
    await screen.findByTestId("knowledge-list-error");
    fail = false;
    await userEvent.setup().click(screen.getByTestId("knowledge-list-error-retry-btn"));
    expect(await screen.findByTestId("knowledge-list-table")).toBeTruthy();
  });

  it("writes the filters into the URL and reads them back", async () => {
    const view = open("/knowledge", (request) => request.path === "/v1/projects" ? projects() : json(200, { items: [note("n1")] }));
    await screen.findByTestId("knowledge-list-table");
    const user = userEvent.setup();
    await user.selectOptions(screen.getByTestId("knowledge-kind-select"), "decision");
    await user.selectOptions(screen.getByTestId("knowledge-project-select"), "borealis");
    await waitFor(() => expect(view.router.state.location.search).toBe("?project=borealis&kind=decision"));
    await waitFor(() => expect(view.requests.some((request) => request.path === "/v1/projects/borealis/decisions")).toBe(true));
    await view.router.navigate("/knowledge?project=apollo&kind=handoff");
    await waitFor(() => expect((screen.getByTestId("knowledge-kind-select") as HTMLSelectElement).value).toBe("handoff"));
    await waitFor(() => expect(view.requests.some((request) => request.path === "/v1/projects/apollo/handoffs")).toBe(true));
  });

  it("follows back and forward through filter changes", async () => {
    const view = open("/knowledge", (request) => request.path === "/v1/projects" ? projects() : json(200, { items: [note("n1")] }));
    await screen.findByTestId("knowledge-list-table");
    const user = userEvent.setup();
    await user.selectOptions(screen.getByTestId("knowledge-kind-select"), "attempt");
    await user.selectOptions(screen.getByTestId("knowledge-kind-select"), "handoff");
    await waitFor(() => expect(view.router.state.location.search).toBe("?kind=handoff"));
    await view.router.navigate(-1);
    await waitFor(() => expect((screen.getByTestId("knowledge-kind-select") as HTMLSelectElement).value).toBe("attempt"));
    await view.router.navigate(-1);
    await waitFor(() => expect((screen.getByTestId("knowledge-kind-select") as HTMLSelectElement).value).toBe("note"));
    await view.router.navigate(1);
    await waitFor(() => expect((screen.getByTestId("knowledge-kind-select") as HTMLSelectElement).value).toBe("attempt"));
    await waitFor(() => expect(view.requests.filter((request) => request.path === "/v1/projects/apollo/attempts").length).toBeGreaterThanOrEqual(2));
  });

  it.each(["", "&q=queue"])("does not substitute an unavailable project or broaden the query %s", async (query) => {
    const { api, requests } = fakeApi((request) => request.path === "/v1/projects" ? projects() : json(200, { items: [] }));
    const { router } = renderPage(`/knowledge?project=removed${query}`, api, "admin");
    await screen.findByTestId("knowledge-project-unavailable");
    const select = screen.getByTestId("knowledge-project-select") as HTMLSelectElement;
    expect(select.value).toBe("removed");
    expect(select.selectedOptions[0]?.disabled).toBe(true);
    expect(select.selectedOptions[0]?.textContent).toContain("Unavailable project");
    expect(requests.map(({ path }) => path)).toEqual(["/v1/projects"]);
    expect(screen.queryByTestId("knowledge-audit-notice")).toBeNull();
    await userEvent.setup().selectOptions(select, "borealis");
    await screen.findByTestId(query ? "knowledge-no-results" : "knowledge-empty");
    expect(requests.map(({ path }) => path)).toEqual(["/v1/projects", query ? "/v1/search" : "/v1/projects/borealis/notes"]);
    if (query) expect(requests[1]?.query.get("projectId")).toBe("borealis");
    await act(() => router.navigate(-1));
    expect(await screen.findByTestId("knowledge-project-unavailable")).toBeTruthy();
    expect(requests).toHaveLength(2);
  });

  it("shows a bad project or kind in the URL as not found, without any request", async () => {
    for (const path of ["/knowledge?project=..", "/knowledge?kind=state", "/knowledge?project=%252e%252e"]) {
      const view = open(path, () => json(200, { items: [] }));
      expect((await screen.findByTestId("knowledge-invalid-address")).textContent).toContain("Not found");
      expect(view.requests).toHaveLength(0);
      cleanup();
    }
  });

  it("offers an admin the scope control, Mine by default, and the audit notice for Everyone", async () => {
    const { api, requests } = fakeApi((request) => request.path === "/v1/projects" ? projects() : json(200, { items: [note("n1")] }));
    const view = renderPage("/knowledge", api, "admin");
    await screen.findByTestId("knowledge-list-table");
    expect((screen.getByTestId("knowledge-scope-select") as HTMLSelectElement).value).toBe("mine");
    expect(screen.queryByTestId("knowledge-audit-notice")).toBeNull();
    await userEvent.setup().selectOptions(screen.getByTestId("knowledge-scope-select"), "all");
    expect((await screen.findByTestId("knowledge-audit-notice")).textContent).toContain("recorded while access auditing is on");
    await waitFor(() => expect(view.router.state.location.search).toBe("?scope=all"));
    const lists = requests.filter((request) => request.path.endsWith("/notes"));
    expect(lists.map((request) => request.query.get("createdBy"))).toEqual(["me", null]);
  });

  it("gives a member no scope control and no notice", async () => {
    open("/knowledge", (request) => request.path === "/v1/projects" ? projects() : json(200, { items: [note("n1")] }));
    await screen.findByTestId("knowledge-list-table");
    expect(screen.queryByTestId("knowledge-scope-select")).toBeNull();
    expect(screen.queryByTestId("knowledge-audit-notice")).toBeNull();
    expect(screen.getByTestId("knowledge-result-count").textContent).toBe("1 record shown");
    expect(screen.getByTestId("knowledge-visibility-legend").textContent).toContain("Everyone who can read the project.");
  });

  it.each(["mine", "all"])("shows search scope while preserving an admin’s %s choice across history and clearing", async (scope) => {
    const { api, requests } = fakeApi((request) => request.path === "/v1/projects" ? projects() : json(200, { items: [] }));
    const view = renderPage(`/knowledge?q=queue&scope=${scope}`, api, "admin");
    const user = userEvent.setup();
    await screen.findByTestId("knowledge-no-results");
    expect(screen.queryByTestId("knowledge-scope-select")).toBeNull();
    expect(screen.getByTestId("knowledge-search-scope").textContent).toContain("no author filter");
    expect(screen.getByTestId("knowledge-audit-notice")).toBeTruthy();
    await user.selectOptions(screen.getByTestId("knowledge-project-select"), "borealis");
    await screen.findByTestId("knowledge-no-results");
    await act(() => view.router.navigate(-1));
    await screen.findByTestId("knowledge-no-results");
    await act(() => view.router.navigate(1));
    await screen.findByTestId("knowledge-no-results");
    const searches = requests.filter((request) => request.path === "/v1/search");
    expect(searches.map(({ query }) => query.get("projectId"))).toEqual([null, "borealis", null, "borealis"]);
    expect(searches.every(({ query }) => !query.has("createdBy") && query.get("q") === "queue")).toBe(true);
    await user.clear(screen.getByTestId("knowledge-search-input"));
    expect(screen.queryByTestId("knowledge-search-scope")).toBeNull();
    expect(screen.queryByTestId("knowledge-no-results")).toBeNull();
    expect((screen.getByTestId("knowledge-scope-select") as HTMLSelectElement).value).toBe(scope);
    await screen.findByTestId("knowledge-empty");
    const lists = requests.filter(({ path }) => path.endsWith("/notes"));
    expect(lists.map(({ query }) => query.get("createdBy"))).toEqual([scope === "mine" ? "me" : null]);
    expect(lists[0]?.path).toBe("/v1/projects/borealis/notes");
  });

  it("shows search hits with the no-tier note", async () => {
    open("/knowledge?q=queue", (request) => request.path === "/v1/projects" ? projects()
      : json(200, { items: [{ id: "d1", projectId: "apollo", kind: "decision", title: "Queue", snippet: "retry", score: 1, tier: "" }] }));
    const table = await screen.findByTestId("knowledge-results-table");
    expect(within(table).getByTestId("knowledge-record-link").getAttribute("href")).toBe("/knowledge/decision/d1");
    expect(screen.getByTestId("knowledge-search-tier-note")).toBeTruthy();
    expect(screen.getByTestId("knowledge-search-scope").textContent).toContain("all records you can read");
    expect(screen.queryByTestId("knowledge-audit-notice")).toBeNull();
    expect(screen.queryByTestId("knowledge-scope-select")).toBeNull();
  });
});

const HOSTILE = [
  "# Hostile",
  "<script>window.__pwned = true</script>",
  "<img src=x onerror=\"window.__pwned = true\">",
  "[unsafe](javascript:window.__pwned=true)",
  "[evil](https://evil.example.test/x)",
  "[slashes](/..//evil.example.test)",
  "[".repeat(300_000),
].join("\n\n");

describe("record page", () => {
  const relations = () => json(200, { items: [] });

  it("renders a hostile body inert and quickly", async () => {
    const started = performance.now();
    open("/knowledge/note/h1", (request) => {
      if (request.path === "/v1/notes/h1") return json(200, note("h1", { body: HOSTILE, createdBy: "u-alice" }));
      if (request.path === "/v1/relations") return json(200, { items: [] });
      return undefined;
    });
    const body = await screen.findByTestId("knowledge-record-body", {}, { timeout: 5000 });
    expect(performance.now() - started).toBeLessThan(5000);
    expect(body.querySelector("script")).toBeNull();
    for (const element of body.querySelectorAll("*")) {
      for (const attribute of element.getAttributeNames()) expect(attribute.startsWith("on")).toBe(false);
    }
    expect(body.querySelector("img")).toBeNull();
    for (const anchor of body.querySelectorAll("a")) {
      const href = anchor.getAttribute("href") ?? "";
      expect(href.toLowerCase().startsWith("javascript:")).toBe(false);
      if (/^https?:/i.test(href) || href.startsWith("//")) expect(anchor.getAttribute("rel")).toContain("noopener");
    }
    expect(within(body).queryByRole("link", { name: "unsafe" })).toBeNull();
    expect((window as unknown as { __pwned?: boolean }).__pwned).toBeUndefined();
  }, 15_000);

  it("shares an own record after a confirm that states the consequence", async () => {
    open("/knowledge/note/n1", (request) => {
      if (request.path === "/v1/notes/n1") return json(200, note("n1", { visibility: "private", revision: 2 }));
      if (request.path === "/v1/relations") return relations();
      if (request.path === "/v1/records/note/n1/share") return json(200, note("n1", { visibility: "project", revision: 3, changed: true }));
      return undefined;
    });
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("knowledge-share-btn"));
    expect(screen.getByTestId("knowledge-share-consequence").textContent).toContain("More people");
    await user.click(screen.getByTestId("knowledge-share-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("knowledge-record-visibility").getAttribute("data-visibility")).toBe("project"));
  });

  it("shows the mapped error when the share is refused", async () => {
    open("/knowledge/note/n1", (request) => {
      if (request.path === "/v1/notes/n1") return json(200, note("n1", { visibility: "private" }));
      if (request.path === "/v1/relations") return relations();
      return apiError(409, "revision_conflict");
    });
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("knowledge-share-btn"));
    await user.click(screen.getByTestId("knowledge-share-confirm-btn"));
    expect(await screen.findByTestId("knowledge-share-error")).toBeTruthy();
    expect(screen.getByTestId("knowledge-record-visibility").getAttribute("data-visibility")).toBe("private");
  });

  it("tells an admin from the first paint that opening the record may be recorded, then that this read was", async () => {
    let answer: (response: Response) => void = () => undefined;
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/notes/p1") return new Promise<Response>((resolve) => { answer = resolve; });
      return relations();
    });
    renderPage("/knowledge/note/p1", api, "admin");
    const early = await screen.findByTestId("knowledge-record-access-notice");
    expect(early.textContent).toContain("Opening other users’ private records is recorded while access auditing is on");
    expect(requests.filter((request) => request.path === "/v1/notes/p1")).toHaveLength(1);
    expect(screen.getByTestId("knowledge-record-loading")).toBeTruthy();
    await act(async () => {
      answer(json(200, note("p1", { createdBy: "u-erin", visibility: "private" })));
      await Promise.resolve();
    });
    expect((await screen.findByTestId("knowledge-record-audited-read")).textContent).toContain("This read was recorded while access auditing is on");
    expect(screen.queryByTestId("knowledge-record-access-notice")).toBeNull();
    expect(screen.getByTestId("knowledge-relations-audit-note").textContent).toContain("listing them is recorded");
  });

  it("shrinks the admin notice to the relations line for an own or shared record", async () => {
    const own = fakeApi((request) => request.path === "/v1/notes/o1" ? json(200, note("o1", { createdBy: "u-admin", visibility: "private" })) : relations());
    renderPage("/knowledge/note/o1", own.api, "admin");
    expect(await screen.findByTestId("knowledge-relations-audit-note")).toBeTruthy();
    expect(screen.queryByTestId("knowledge-record-access-notice")).toBeNull();
    expect(screen.queryByTestId("knowledge-record-audited-read")).toBeNull();
    cleanup();
    const shared = fakeApi((request) => request.path === "/v1/notes/s1" ? json(200, note("s1", { createdBy: "u-erin", visibility: "project" })) : relations());
    renderPage("/knowledge/note/s1", shared.api, "admin");
    expect(await screen.findByTestId("knowledge-relations-audit-note")).toBeTruthy();
    expect(screen.queryByTestId("knowledge-record-audited-read")).toBeNull();
  });

  it("shows a member no audit notice at all", async () => {
    let answer: (response: Response) => void = () => undefined;
    open("/knowledge/note/m1", (request) => request.path === "/v1/notes/m1" ? new Promise<Response>((resolve) => { answer = resolve; }) : relations());
    expect(await screen.findByTestId("knowledge-record-loading")).toBeTruthy();
    expect(screen.queryByTestId("knowledge-record-access-notice")).toBeNull();
    await act(async () => {
      answer(json(200, note("m1")));
      await Promise.resolve();
    });
    expect(await screen.findByTestId("knowledge-record-relations")).toBeTruthy();
    expect(screen.queryByTestId("knowledge-relations-audit-note")).toBeNull();
    expect(screen.queryByTestId("knowledge-record-audited-read")).toBeNull();
  });

  it("never shows a stale answer for the previous id", async () => {
    let releaseA: (response: Response) => void = () => undefined;
    const view = open("/knowledge/note/a1", (request) => {
      if (request.path === "/v1/notes/a1") return new Promise<Response>((resolve) => { releaseA = resolve; });
      if (request.path === "/v1/notes/b1") return json(200, note("b1", { title: "Record B" }));
      if (request.path === "/v1/relations") return relations();
      return undefined;
    });
    await waitFor(() => expect(view.requests.some((request) => request.path === "/v1/notes/a1")).toBe(true));
    await view.router.navigate("/knowledge/note/b1");
    expect(await screen.findByText("Record B")).toBeTruthy();
    expect(view.requests.find((request) => request.path === "/v1/notes/a1")?.signal.aborted).toBe(true);
    await act(async () => {
      releaseA(json(200, note("a1", { title: "Record A" })));
      await Promise.resolve();
    });
    expect(screen.queryByText("Record A")).toBeNull();
    expect(screen.getByText("Record B")).toBeTruthy();
  });

  it("shows unavailable relations quietly, and a bad id as not found without a request", async () => {
    open("/knowledge/note/n1", (request) => request.path === "/v1/notes/n1" ? json(200, note("n1")) : apiError(403, "forbidden"));
    expect(await screen.findByTestId("knowledge-relations-unavailable")).toBeTruthy();
    expect(screen.queryByTestId("knowledge-relations-error")).toBeNull();
    cleanup();
    const view = open("/knowledge/note/%252e%252e", () => json(200, {}));
    expect(await screen.findByTestId("knowledge-record-invalid-address")).toBeTruthy();
    expect(view.requests).toHaveLength(0);
  });

  it("warns above the body that an unreviewed import is left out of lists, search and context", async () => {
    open("/knowledge/note/q1", (request) => {
      if (request.path === "/v1/notes/q1") return json(200, note("q1", { body: "imported", origin: "import", reviewed: false }));
      if (request.path === "/v1/relations") return relations();
      return undefined;
    });
    const notice = await screen.findByTestId("knowledge-record-unreviewed-notice");
    expect(notice.dataset.review).toBe("unreviewed");
    expect(notice.textContent).toContain("brain record review");
    expect(notice.textContent).toContain("Lists, search and agents' context leave it out");
    // Above the body, and no console action for the review.
    expect(notice.compareDocumentPosition(screen.getByTestId("knowledge-record-body")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(notice).queryByRole("button")).toBeNull();
    expect(screen.getByTestId("knowledge-provenance-reviewed").textContent).toContain("left out of lists");
  });

  it("shows no review notice for a person's record or a reviewed import, and names an unknown origin", async () => {
    open("/knowledge/note/h1", (request) => {
      if (request.path === "/v1/notes/h1") return json(200, note("h1", { body: "typed" }));
      if (request.path === "/v1/relations") return relations();
      return undefined;
    });
    await screen.findByTestId("knowledge-record-body");
    expect(screen.queryByTestId("knowledge-record-unreviewed-notice")).toBeNull();
    expect(screen.getByTestId("knowledge-provenance-reviewed").textContent).toContain("Yes");
    cleanup();
    open("/knowledge/note/r1", (request) => {
      if (request.path === "/v1/notes/r1") return json(200, note("r1", { body: "imported", origin: "import", reviewed: true }));
      if (request.path === "/v1/relations") return relations();
      return undefined;
    });
    await screen.findByTestId("knowledge-record-body");
    expect(screen.queryByTestId("knowledge-record-unreviewed-notice")).toBeNull();
    cleanup();
    open("/knowledge/note/u1", (request) => {
      if (request.path === "/v1/notes/u1") return json(200, note("u1", { body: "odd", origin: "robot", reviewed: true }));
      if (request.path === "/v1/relations") return relations();
      return undefined;
    });
    const notice = await screen.findByTestId("knowledge-record-unreviewed-notice");
    expect(notice.dataset.review).toBe("unknownOrigin");
    expect(notice.textContent).toContain("hand edit");
  });

  it("shows ErrorState for a record the API refuses", async () => {
    open("/knowledge/note/secret", () => apiError(404, "not_found"));
    expect((await screen.findByTestId("knowledge-record-error")).textContent).toContain("Not found");
    expect(screen.queryByTestId("knowledge-share-btn")).toBeNull();
  });

  it("asks an admin for a Cyrillic reason, sends it encoded, and says the read is recorded", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/notes/p1") {
        return request.headers.get("X-Access-Reason-Encoded") ? json(200, note("p1", { createdBy: "u-erin", visibility: "private" })) : apiError(400, "access_reason_required");
      }
      if (request.path === "/v1/relations") return relations();
      return undefined;
    });
    renderPage("/knowledge/note/p1", api, "admin");
    const user = userEvent.setup();
    await user.type(await screen.findByTestId("knowledge-record-reason-dialog-input"), "Разбор обращения 17");
    await user.click(screen.getByTestId("knowledge-record-reason-dialog-confirm-btn"));
    const notice = (await screen.findByTestId("knowledge-record-audited-read")).textContent ?? "";
    expect(notice).toContain("while access auditing is on");
    expect(notice).toContain("Разбор обращения 17");
    expect(requests.filter((request) => request.path === "/v1/notes/p1").map((request) => request.headers.get("X-Access-Reason-Encoded")))
      .toEqual([null, encodeURIComponent("Разбор обращения 17")]);
  });
});
