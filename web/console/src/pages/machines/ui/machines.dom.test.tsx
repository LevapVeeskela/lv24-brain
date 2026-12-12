// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderRoutes } from "@/entities/session/testing";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { setViewport, useDom } from "@/shared/lib/testing/dom";
import { MachinesPage } from "./MachinesPage";

useDom();

const raw = (id: string, extra: Record<string, unknown> = {}) => ({
  id, userId: "u-member", name: `box-${id}`, os: "linux", arch: "amd64", engineVersion: "0.33.0", status: "active", revision: 1,
  lastSeen: "2026-12-12T11:00:00Z", ...extra,
});

function open(handler: FakeHandler) {
  const { api, requests } = fakeApi(handler);
  return { ...renderRoutes([{ path: "/machines", element: <MachinesPage /> }], "/machines", api), requests };
}

describe("machines page", () => {
  it("shows the four states", async () => {
    let answer = (): Response => apiError(500, "internal");
    const view = open(() => answer());
    expect(await screen.findByTestId("machines-loading")).toBeTruthy();
    await screen.findByTestId("machines-error");
    answer = () => json(200, { items: [] });
    await userEvent.click(screen.getByTestId("machines-error-retry-btn"));
    expect(await screen.findByTestId("machines-empty")).toBeTruthy();
    view.unmount();
    open(() => json(200, { items: [raw("m1"), raw("m2", { lastSeen: "", engineVersion: "" })] }));
    const table = await screen.findByTestId("machines-table");
    expect(table.textContent).toContain("0.33.0");
    expect(table.textContent).toContain("Not yet");
    expect(table.textContent).toContain("Not reported");
    expect(screen.getByTestId("machines-gaps").textContent).toContain("at most once a minute");
  });

  it("renames through a dialog and refuses an empty name before any request", async () => {
    const view = open((request) => (request.method === "GET" ? json(200, { items: [raw("m1")] }) : json(200, raw("m1", { name: "desk", revision: 2 }))));
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("machines-rename-btn"));
    const input = screen.getByTestId("machines-rename-input");
    await user.clear(input);
    expect((screen.getByTestId("machines-rename-confirm-btn") as HTMLButtonElement).disabled).toBe(true);
    await user.type(input, "desk");
    await user.click(screen.getByTestId("machines-rename-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("machines-row-name").textContent).toBe("desk"));
    expect(screen.queryByTestId("machines-rename-dialog")).toBeNull();
    expect(view.requests.filter((request) => request.method === "PATCH")).toHaveLength(1);
  });

  it("offers no rename on a revoked machine; a rename 409 shows the fresh name and can be retried", async () => {
    let fresh = false;
    open((request) => {
      if (request.method === "GET") return json(200, { items: [fresh ? raw("m1", { name: "elsewhere", revision: 2 }) : raw("m1"), raw("m2", { status: "revoked" })] });
      if (!fresh) {
        fresh = true;
        return apiError(409, "revision_conflict");
      }
      return json(200, raw("m1", { name: "desk", revision: 3 }));
    });
    const user = userEvent.setup();
    const buttons = await screen.findAllByTestId("machines-rename-btn");
    expect(buttons).toHaveLength(1);
    await user.click(buttons[0]!);
    const input = screen.getByTestId("machines-rename-input");
    await user.clear(input);
    await user.type(input, "desk");
    await user.click(screen.getByTestId("machines-rename-confirm-btn"));
    expect((await screen.findByTestId("machines-rename-conflict")).textContent).toContain("“elsewhere”");
    expect(screen.queryByTestId("machines-rename-error")).toBeNull();
    await user.click(screen.getByTestId("machines-rename-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("machines-rename-dialog")).toBeNull());
    expect(screen.getAllByTestId("machines-row-name")[0]?.textContent).toBe("desk");
  });

  it("revokes only after a confirm that states the consequence; a 409 stays in the dialog", async () => {
    let answer = (): Response => apiError(409, "revision_conflict");
    const view = open((request) => (request.method === "GET" ? json(200, { items: [raw("m1")] }) : answer()));
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("machines-revoke-btn"));
    expect(screen.getByTestId("machines-revoke-consequence").textContent).toContain("every token bound to it stop working");
    await user.click(screen.getByTestId("machines-revoke-cancel-btn"));
    expect(view.requests.some((request) => request.method === "POST")).toBe(false);
    await user.click(screen.getByTestId("machines-revoke-btn"));
    await user.click(screen.getByTestId("machines-revoke-confirm-btn"));
    expect(await screen.findByTestId("machines-revoke-error")).toBeTruthy();
    answer = () => json(200, raw("m1", { status: "revoked", revision: 2 }));
    await user.click(screen.getByTestId("machines-revoke-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("machines-row-status").getAttribute("data-status")).toBe("revoked"));
    expect(screen.queryByTestId("machines-revoke-btn")).toBeNull();
  });

  it("shows cards with the actions at phone width", async () => {
    setViewport(375);
    open(() => json(200, { items: [raw("m1")] }));
    const table = await screen.findByTestId("machines-table");
    expect(table.getAttribute("data-layout")).toBe("cards");
    expect(within(table).getByTestId("machines-revoke-btn")).toBeTruthy();
  });
});
