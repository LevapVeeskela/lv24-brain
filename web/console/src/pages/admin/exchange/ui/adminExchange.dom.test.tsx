// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SessionRetryError } from "@/shared/api";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { axeCheck } from "@/shared/lib/testing/axe";
import { useDom } from "@/shared/lib/testing/dom";
import type { Principal } from "@/entities/session";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminExchangePage } from "./AdminExchangePage";

useDom(1280);

const admin = testPrincipal("admin");
const superadmin: Principal = { ...admin, role: "superadmin", capabilities: [...admin.capabilities, "exchange.export", "exchange.import"] };
const exporter: Principal = { ...admin, capabilities: [...admin.capabilities, "exchange.export"] };
const PLAN = { planHash: "c".repeat(64), dryRun: true, complete: true, visibility: "private", projects: { created: 0, existing: 1, refused: 0 },
  kinds: { note: { created: 2, unchanged: 0, conflicts: 1, refused: 0 } }, totals: { created: 2, unchanged: 0, conflicts: 1, refused: 0 },
  items: [{ kind: "note", id: "n-1", projectId: "p", action: "conflict" }], itemsTruncated: false };

function open(principal: Principal = superadmin, expiredUpload = false, planChangedOnce = false) {
  let changed = planChangedOnce;
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/export/link") return json(201, { url: "/v1/export/download?link=xpl_test", link: "xpl_test", expiresAt: "2026-12-13T10:15:00Z" });
    if (request.path === "/v1/import" && request.query.get("planHash") && changed) {
      changed = false;
      return json(409, { error: { code: "plan_changed", message: "the plan changed", details: { planHash: "d".repeat(64) } } });
    }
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
  it("exports through a single-use link handed to the download manager, never shown or put in the address", async () => {
    const hrefs: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function click(this: HTMLAnchorElement) { hrefs.push(this.getAttribute("href") ?? ""); });
    const { requests, router } = open();
    await userEvent.click(await screen.findByTestId("admin-exchange-export-btn"));
    await waitFor(() => expect(hrefs).toEqual(["/v1/export/download?link=xpl_test"]));
    expect(requests.find((request) => request.path === "/v1/export/link")?.query.get("scope")).toBe("me");
    expect(screen.getByTestId("admin-exchange-export-status").textContent).toMatch(/handed to your browser/);
    expect(document.body.textContent).not.toContain("xpl_test");
    expect(router.state.location.search).toBe("");
    expect(screen.getByTestId("admin-exchange-export-btn").textContent).toBe("Export again");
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
    expect(within(dialog).getByTestId("admin-exchange-confirm-body").textContent).toBe("2 records from “brain.zip (4 byte)” will be written with the visibility “Private (only me)”.");
    await userEvent.click(within(dialog).getByTestId("admin-exchange-confirm-btn"));
    await screen.findByTestId("admin-exchange-result");
    expect(requests.map((request) => request.query.get("dryRun"))).toEqual(["true", "false"]);
  });

  it("on a plan change since the preview plans again and asks for a new confirmation", async () => {
    const { requests } = open(superadmin, false, true);
    await userEvent.upload(await screen.findByTestId("admin-exchange-file-input"), zip());
    await userEvent.click(screen.getByTestId("admin-exchange-plan-btn"));
    await userEvent.click(await screen.findByTestId("admin-exchange-write-btn"));
    // axe runs serialised: this run starts after the dialog's own check, so that state is checked before it closes.
    await axeCheck();
    await userEvent.click(within(screen.getByTestId("admin-exchange-confirm-dialog")).getByTestId("admin-exchange-confirm-btn"));
    await waitFor(() => expect(screen.getByTestId("admin-exchange-plan-changed").textContent).toContain("confirm again"));
    expect(screen.queryByTestId("admin-exchange-result")).toBeNull();
    expect(requests.map((request) => request.query.get("dryRun"))).toEqual(["true", "false", "true"]);
    await userEvent.click(screen.getByTestId("admin-exchange-write-btn"));
    await axeCheck();
    await userEvent.click(within(screen.getByTestId("admin-exchange-confirm-dialog")).getByTestId("admin-exchange-confirm-btn"));
    await screen.findByTestId("admin-exchange-result");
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
