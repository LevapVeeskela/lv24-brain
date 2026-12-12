// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderRoutes, testPrincipal } from "@/entities/session/testing";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { TokensPage } from "./TokensPage";

useDom();

const SECRET = "brn_example_secret_value_0002";
const row = (id: string, extra: Record<string, unknown> = {}) => ({ id, name: `token ${id}`, role: "member", prefix: "brn_ex", createdAt: "2026-12-01T10:00:00Z", ...extra });

function open(handler: FakeHandler) {
  const { api, requests } = fakeApi((request) => (request.path === "/v1/projects" ? json(200, { items: [{ id: "apollo", name: "Apollo" }] }) : handler(request)));
  return { ...renderRoutes([{ path: "/tokens", element: <TokensPage /> }], "/tokens", api), requests };
}

function storageValues(): string[] {
  const values: string[] = [];
  for (const storage of [window.localStorage, window.sessionStorage]) {
    for (let index = 0; index < storage.length; index += 1) {
      const key = storage.key(index) ?? "";
      values.push(key, storage.getItem(key) ?? "");
    }
  }
  return values;
}

describe("tokens page", () => {
  it("shows the four states", async () => {
    let answer = (): Response => apiError(500, "internal");
    const view = open(() => answer());
    expect(await screen.findByTestId("tokens-loading")).toBeTruthy();
    await screen.findByTestId("tokens-error");
    answer = () => json(200, { items: [] });
    await userEvent.click(screen.getByTestId("tokens-error-retry-btn"));
    expect(await screen.findByTestId("tokens-empty")).toBeTruthy();
    view.unmount();
    open(() => json(200, { items: [row("t1", { lastUsedAt: "2026-12-12T11:00:00Z", scopes: ["read"] }), row("t2", { machineId: "m1" })] }));
    const table = await screen.findByTestId("tokens-table");
    expect(within(table).getAllByTestId("tokens-row-prefix")[0]?.textContent).toBe("brn_ex…");
    expect(within(table).getAllByTestId("tokens-revoke-btn")).toHaveLength(1);
    expect(screen.getByTestId("tokens-machine-link").getAttribute("href")).toBe("/machines");
  });

  it("shows a new token once, with a copy button, and forgets it when the dialog closes", async () => {
    const view = open((request) => (request.method === "POST" ? json(201, { token: SECRET, apiToken: row("t9", { name: "ci" }) }) : json(200, { items: [] })));
    const user = userEvent.setup();
    await screen.findByTestId("tokens-empty");
    await user.type(screen.getByTestId("tokens-name-input"), "ci");
    await user.click(screen.getByTestId("tokens-scope-read"));
    await user.click(screen.getByTestId("tokens-create-btn"));
    const value = await screen.findByTestId("tokens-reveal-value");
    expect((value as HTMLInputElement).value).toBe(SECRET);
    expect(screen.getByTestId("tokens-reveal-once").textContent).toContain("You will not see it again");
    expect(screen.getByTestId("tokens-reveal-copy-btn")).toBeTruthy();
    expect(screen.getByTestId("tokens-row-name").textContent).toBe("ci");
    await user.click(screen.getByTestId("tokens-reveal-done-btn"));
    await waitFor(() => expect(screen.queryByTestId("tokens-reveal-dialog")).toBeNull());
    expect(document.documentElement.outerHTML).not.toContain(SECRET);
    expect([...document.querySelectorAll("input")].some((input) => input.value.includes(SECRET))).toBe(false);
    expect(storageValues().some((item) => item.includes(SECRET))).toBe(false);
    expect(`${view.router.state.location.pathname}${view.router.state.location.search}${view.router.state.location.hash}`).not.toContain(SECRET);
    expect(view.requests.find((request) => request.method === "POST")?.body).toEqual({ name: "ci", expiresInDays: 90, scopes: ["read"] });
  });

  it("shows the secret of a token whose row is unreadable, and warns when only the secret is unreadable", async () => {
    let answer = (): Response => json(201, { token: SECRET, apiToken: "nonsense" });
    open((request) => (request.method === "POST" ? answer() : json(200, { items: [] })));
    const user = userEvent.setup();
    await screen.findByTestId("tokens-empty");
    await user.type(screen.getByTestId("tokens-name-input"), "ci");
    await user.click(screen.getByTestId("tokens-create-btn"));
    expect(((await screen.findByTestId("tokens-reveal-value")) as HTMLInputElement).value).toBe(SECRET);
    await user.click(screen.getByTestId("tokens-reveal-done-btn"));
    await waitFor(() => expect(screen.queryByTestId("tokens-reveal-dialog")).toBeNull());
    answer = () => json(201, { apiToken: row("t9") });
    await user.type(screen.getByTestId("tokens-name-input"), "ci");
    await user.click(screen.getByTestId("tokens-create-btn"));
    expect((await screen.findByTestId("tokens-create-uncertain")).textContent).toContain("may have been created");
    expect(screen.queryByTestId("tokens-reveal-dialog")).toBeNull();
  });

  it("offers a viewer no write scope, and admin only to administrators", async () => {
    const { api } = fakeApi((request) => (request.path === "/v1/projects" ? json(200, { items: [] }) : json(200, { items: [] })));
    const view = renderRoutes([{ path: "/tokens", element: <TokensPage /> }], "/tokens", api, { principal: testPrincipal("viewer") });
    await screen.findByTestId("tokens-empty");
    expect(screen.getByTestId("tokens-scope-read")).toBeTruthy();
    expect(screen.queryByTestId("tokens-scope-write")).toBeNull();
    expect(screen.queryByTestId("tokens-scope-admin")).toBeNull();
    view.unmount();
    renderRoutes([{ path: "/tokens", element: <TokensPage /> }], "/tokens", api, { principal: testPrincipal("admin") });
    await screen.findByTestId("tokens-empty");
    expect(screen.getByTestId("tokens-scope-write")).toBeTruthy();
    expect(screen.getByTestId("tokens-scope-admin")).toBeTruthy();
  });

  it("refuses an empty name without a request and shows the server's validation error", async () => {
    const view = open((request) => (request.method === "POST" ? apiError(400, "invalid_argument", "token.name: must be between 1 and 100 characters") : json(200, { items: [] })));
    const user = userEvent.setup();
    await screen.findByTestId("tokens-empty");
    await user.click(screen.getByTestId("tokens-create-btn"));
    expect(screen.getByText("Enter a name.")).toBeTruthy();
    expect(view.requests.some((request) => request.method === "POST")).toBe(false);
    await user.type(screen.getByTestId("tokens-name-input"), "x");
    await user.click(screen.getByTestId("tokens-create-btn"));
    expect((await screen.findByTestId("tokens-create-error")).textContent).toContain("must be between 1 and 100 characters");
    expect(screen.queryByTestId("tokens-reveal-dialog")).toBeNull();
  });

  it("revokes only after a confirm", async () => {
    const view = open((request) => (request.method === "DELETE" ? new Response(null, { status: 204 }) : json(200, { items: [row("t1")] })));
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("tokens-revoke-btn"));
    expect(screen.getByTestId("tokens-revoke-consequence").textContent).toContain("refused from its next request");
    await user.click(screen.getByTestId("tokens-revoke-cancel-btn"));
    expect(view.requests.some((request) => request.method === "DELETE")).toBe(false);
    await user.click(screen.getByTestId("tokens-revoke-btn"));
    await user.click(screen.getByTestId("tokens-revoke-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("tokens-row-state").getAttribute("data-state")).toBe("revoked"));
  });

  it("shows cards at phone width", async () => {
    setViewport(375);
    open(() => json(200, { items: [row("t1")] }));
    expect((await screen.findByTestId("tokens-table")).getAttribute("data-layout")).toBe("cards");
  });
});
