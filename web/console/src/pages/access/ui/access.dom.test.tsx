// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderRoutes } from "@/entities/session/testing";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { AccessPage } from "./AccessPage";

useDom();

const row = (id: number, extra: Record<string, unknown> = {}) => ({
  id, at: "2026-12-12T11:00:00Z", actorId: "u-bob", actorLogin: "bob", actorDisplayName: "Bob Example", subjectUserId: "u-member", entityKind: "session", entityId: "s1",
  action: "read", route: "GET /v1/sessions/{id}", reason: "Разбор 17", count: 1, ...extra,
});

function open(handler: FakeHandler) {
  const { api, requests } = fakeApi(handler);
  return { ...renderRoutes([{ path: "/access", element: <AccessPage /> }], "/access", api), requests };
}

describe("access page", () => {
  it("tells detail reads from list reads and links the entity", async () => {
    open(() => json(200, { items: [row(2), row(1, { action: "list", entityKind: "note", entityId: "", count: 3, reason: "", route: "GET /v1/notes" })] }));
    const table = await screen.findByTestId("access-table");
    const actions = within(table).getAllByTestId("access-row-action");
    expect(actions.map((item) => item.getAttribute("data-action"))).toEqual(["read", "list"]);
    expect(actions[0]?.textContent).toBe("Opened");
    expect(within(table).getByTestId("access-row-link").getAttribute("href")).toBe("/sessions/s1");
    expect(within(table).getByTestId("access-row-reason").textContent).toBe("Разбор 17");
    expect(table.textContent).toContain("note: 3 items");
    const actor = within(table).getAllByTestId("access-row-actor")[0];
    expect(actor?.textContent).toBe("Bob Example (bob)");
    expect([...(actor?.querySelectorAll("bdi") ?? [])].map((node) => node.textContent)).toEqual(["Bob Example", "bob"]);
    expect(table.textContent).toContain("Not asked for list reads");
  });

  it("explains the page when nobody looked, and shows errors with a retry", async () => {
    let answer = (): Response => apiError(500, "internal");
    open(() => answer());
    await screen.findByTestId("access-error");
    answer = () => json(200, { items: [] });
    await userEvent.click(screen.getByTestId("access-error-retry-btn"));
    expect((await screen.findByTestId("access-empty")).textContent).toContain("Nobody has read your private data");
    expect(screen.getByTestId("access-explainer").textContent).toContain("Administrators can open");
    expect(screen.getByTestId("access-explainer").textContent).not.toContain("user id");
  });

  it("pages with offset", async () => {
    const distinct = (id: number) => row(id, { entityId: `s${id}` });
    const view = open((request) => json(200, { items: request.query.get("offset") === "0" ? Array.from({ length: 50 }, (_, i) => distinct(100 - i)) : [distinct(1)] }));
    const table = await screen.findByTestId("access-table");
    await userEvent.click(screen.getByTestId("access-load-more-btn"));
    await waitFor(() => expect(within(table).getAllByTestId("access-row-link")).toHaveLength(51));
    expect(view.requests[1]?.query.get("offset")).toBe("50");
  });

  it("shows one open of a session as one line with a count and a time range, expandable to its rows", async () => {
    open(() => json(200, { items: [
      row(3, { at: "2026-12-12T11:04:00Z", action: "list", route: "GET /v1/sessions/{id}/records", count: 2 }),
      row(2, { at: "2026-12-12T11:02:00Z", route: "GET /v1/sessions/{id}/events" }),
      row(1, { at: "2026-12-12T11:00:00Z" }),
      row(0, { at: "2026-12-12T10:00:00Z" }),
    ] }));
    const table = await screen.findByTestId("access-table");
    expect(within(table).getAllByTestId("access-row-link")).toHaveLength(2);
    const group = within(table).getByTestId("access-group");
    expect(within(group).getByTestId("access-group-summary").textContent).toBe("3 reads");
    expect(within(group).getAllByTestId("access-group-row")).toHaveLength(3);
    expect(group.textContent).toContain("GET /v1/sessions/{id}/records");
    expect(group.textContent).toContain("(2 items)");
    expect(within(table).getByTestId("access-group-range").textContent).toContain("–");
    expect(group.hasAttribute("open")).toBe(false);
    expect(screen.getByTestId("access-result-count").textContent).toBe("4 reads in 2 lines");
  });

  it("sums the items of a grouped line of list reads", async () => {
    const list = { action: "list", entityKind: "note", entityId: "", reason: "", route: "GET /v1/notes" };
    open(() => json(200, { items: [row(2, { ...list, count: 3, at: "2026-12-12T11:01:00Z" }), row(1, { ...list, count: 4 })] }));
    const table = await screen.findByTestId("access-table");
    expect(table.textContent).toContain("note: 7 items");
    expect(screen.getByTestId("access-result-count").textContent).toBe("2 reads in 1 line");
  });

  it("names the reader by login alone, or as a removed account by id", async () => {
    open(() => json(200, { items: [
      row(2, { actorDisplayName: "", entityId: "s2" }),
      row(1, { actorId: "u-gone", actorLogin: "", actorDisplayName: "" }),
    ] }));
    const actors = within(await screen.findByTestId("access-table")).getAllByTestId("access-row-actor");
    expect(actors.map((actor) => actor.textContent)).toEqual(["bob", "Administrator u-gone (account removed)"]);
  });

  it("shows cards at phone width", async () => {
    setViewport(375);
    open(() => json(200, { items: [row(1)] }));
    expect((await screen.findByTestId("access-table")).getAttribute("data-layout")).toBe("cards");
  });
});
