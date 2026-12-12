// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SessionRetryError } from "@/shared/api";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import type { Principal } from "@/entities/session";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminExchangePage } from "./AdminExchangePage";

useDom(1280);

const admin = testPrincipal("admin");
const superadmin: Principal = { ...admin, role: "superadmin", capabilities: [...admin.capabilities, "exchange.export", "exchange.import"] };
const exporter: Principal = { ...admin, capabilities: [...admin.capabilities, "exchange.export"] };
const PLAN = { dryRun: true, complete: true, visibility: "private", projects: { created: 0, existing: 1, refused: 0 },
  kinds: { note: { created: 2, unchanged: 0, conflicts: 1, refused: 0 } }, totals: { created: 2, unchanged: 0, conflicts: 1, refused: 0 },
  items: [{ kind: "note", id: "n-1", projectId: "p", action: "conflict" }], itemsTruncated: false };

function open(principal: Principal = superadmin, expiredUpload = false) {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/export") return new Response(new Blob(["PK archive"]), { status: 200, headers: { "Content-Type": "application/zip" } });
    if (request.path === "/v1/import") return json(expiredUpload ? 401 : 200, { ...PLAN, dryRun: request.query.get("dryRun") === "true" });
    return undefined;
  });
  // Like the auth middleware: a 401 on a body too large to replay ends in SessionRetryError.
  if (expiredUpload) api.use({ onResponse: ({ response }) => { if (response.status === 401) throw new SessionRetryError(); } });
  const view = renderRoutes([{ path: "/admin/exchange", element: <AdminExchangePage /> }], "/admin/exchange", api, { principal });
  return { ...view, requests };
}

const zip = () => new File(["PK\u0003\u0004"], "brain.zip", { type: "application/zip" });

afterEach(() => { vi.restoreAllMocks(); });

describe("admin exchange page", () => {
  it("exports, tells that the file is prepared in the browser and saves it with saveBlob", async () => {
    Object.assign(URL, { createObjectURL: vi.fn(() => "blob:test"), revokeObjectURL: vi.fn() });
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    const { requests } = open();
    await userEvent.click(await screen.findByTestId("admin-exchange-export-btn"));
    await waitFor(() => expect(click).toHaveBeenCalledOnce());
    expect(requests.find((request) => request.path === "/v1/export")?.query.get("scope")).toBe("me");
    expect(screen.getByTestId("admin-exchange-export-status").textContent).toMatch(/Saved an archive of/);
  });

  it("imports only after a dry run and a confirmation naming what is written", async () => {
    const { requests } = open();
    await userEvent.upload(await screen.findByTestId("admin-exchange-file-input"), zip());
    expect(screen.getByTestId("admin-exchange-unreviewed")).toBeTruthy();
    await userEvent.click(screen.getByTestId("admin-exchange-plan-btn"));
    await screen.findByTestId("admin-exchange-plan");
    expect(screen.getByTestId("admin-exchange-plan-items").textContent).toContain("Conflict");
    expect(requests.map((request) => request.query.get("dryRun"))).toEqual(["true"]);
    await userEvent.click(screen.getByTestId("admin-exchange-write-btn"));
    const dialog = screen.getByTestId("admin-exchange-confirm-dialog");
    expect(within(dialog).getByTestId("admin-exchange-confirm-body").textContent).toBe("2 records from “brain.zip” will be written with the visibility “Private (only me)”.");
    await userEvent.click(within(dialog).getByTestId("admin-exchange-confirm-btn"));
    await screen.findByTestId("admin-exchange-result");
    expect(requests.map((request) => request.query.get("dryRun"))).toEqual(["true", "false"]);
  });

  it("says try again when the upload met an expired session", async () => {
    open(superadmin, true);
    await userEvent.upload(await screen.findByTestId("admin-exchange-file-input"), zip());
    await userEvent.click(screen.getByTestId("admin-exchange-plan-btn"));
    const error = await screen.findByTestId("admin-exchange-import-error");
    expect(error.getAttribute("data-error-kind")).toBe("session_retry");
  });

  it("hides the import without exchange.import", async () => {
    open(exporter);
    expect(await screen.findByTestId("admin-exchange-import-forbidden")).toBeTruthy();
    expect(screen.queryByTestId("admin-exchange-file-input")).toBeNull();
  });
});
