// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import type { Principal } from "@/entities/session";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminDatasetsPage } from "./AdminDatasetsPage";

useDom(1280);

const admin = testPrincipal("admin");
const superadmin: Principal = { ...admin, id: "u-root", role: "superadmin", capabilities: [...admin.capabilities, "datasets.run", "datasets.own"] };
const job = (id: string, status: string, userId = "u-root", dryRun = false) => ({ id, userId, scope: "me", status, request: { recipe: "decision-rationale", format: "chat", dryRun },
  result: status === "succeeded" ? { examples: 12, train: 10, validation: 2, rejected: 1, bytes: 2048 } : undefined, createdAt: "2026-12-12T09:00:00Z", expiresAt: "2026-12-19T09:00:00Z" });

const RECIPES = {
  items: [
    { name: "takeaways-sft", version: 1, shape: "instruction", summary: "One takeaway as an instruction example", labels: [], limits: [], needs: ["S2"], formats: ["chat", "alpaca"], defaultFormat: "chat" },
    { name: "preference-pairs", version: 2, shape: "preference", summary: "Chosen and rejected answers", labels: [], limits: [], needs: [], formats: ["dpo"], defaultFormat: "dpo" },
  ],
  scopes: [{ scope: "me", capability: "datasets.own", userConsent: "none", allowed: true }, { scope: "org", capability: "datasets.run", userConsent: "org", allowed: false }],
};

function open(path = "/admin/datasets", recipes: unknown = RECIPES) {
  const jobs = [job("d-1", "succeeded"), job("d-2", "running"), job("d-3", "succeeded", "u-alice"), { ...job("d-4", "failed"), request: { recipe: "retired-recipe" } }];
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/users") return json(200, { items: [{ id: "u-alice", login: "alice", displayName: "Alice", role: "member" }] });
    if (request.path === "/v1/datasets/consent" && request.method === "GET") return json(200, { consent: "own", requireUserConsent: true });
    if (request.path === "/v1/datasets/consent" && request.method === "PUT") return json(200, { consent: (request.body as { consent: string }).consent, requireUserConsent: true });
    if (request.path === "/v1/datasets/recipes") return json(200, recipes);
    if (request.path === "/v1/datasets" && request.method === "GET") return json(200, { items: request.query.get("all") === "true" ? jobs : [jobs[0], jobs[1], jobs[3]] });
    if (request.path === "/v1/datasets" && request.method === "POST") return json(202, job("d-9", "queued", "u-root", true));
    if (request.path === "/v1/datasets/d-1/download-link") return json(201, { url: "/v1/datasets/d-1/download?link=one-time", link: "one-time", expiresAt: "2026-12-12T10:15:00Z" });
    if (request.path === "/v1/datasets/d-2/cancel") return json(200, job("d-2", "cancelled"));
    if (request.path === "/v1/datasets/d-1" && request.method === "DELETE") return new Response(null, { status: 204 });
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/datasets", element: <AdminDatasetsPage /> }], path, api, { principal: superadmin });
  return { ...view, requests };
}

afterEach(() => { vi.restoreAllMocks(); });

describe("admin datasets page", () => {
  it("starts only a scope the server allows, switching to it, and says when none is", async () => {
    const onlyOrg = { ...RECIPES, scopes: RECIPES.scopes.map((scope) => ({ ...scope, allowed: scope.scope === "org" })) };
    open("/admin/datasets", onlyOrg);
    const select = await screen.findByTestId("admin-datasets-recipe-select");
    await waitFor(() => expect((select as HTMLSelectElement).disabled).toBe(false));
    const scope = screen.getByTestId("admin-datasets-scope-select") as HTMLSelectElement;
    await waitFor(() => expect(scope.value).toBe("org"));
    expect([...scope.options].find((option) => option.value === "me")?.disabled).toBe(true);
    expect(screen.queryByTestId("admin-datasets-no-scope")).toBeNull();
  });

  it("refuses to start any job when neither scope is allowed", async () => {
    open("/admin/datasets", { ...RECIPES, scopes: RECIPES.scopes.map((scope) => ({ ...scope, allowed: false })) });
    expect(await screen.findByTestId("admin-datasets-no-scope")).toBeTruthy();
    await userEvent.selectOptions(screen.getByTestId("admin-datasets-recipe-select"), "takeaways-sft");
    expect((screen.getByTestId("admin-datasets-create-btn") as HTMLButtonElement).disabled).toBe(true);
  });

  it("lists own jobs; every user's jobs only on request, with the audit note", async () => {
    const { requests } = open();
    await screen.findByTestId("admin-datasets-table");
    expect(requests.find((request) => request.path === "/v1/datasets")?.query.get("all")).toBe("false");
    await userEvent.selectOptions(screen.getByTestId("admin-datasets-owner-select"), "all");
    await waitFor(() => expect(screen.getAllByTestId("admin-datasets-row-status")).toHaveLength(4));
    expect(screen.getByTestId("admin-datasets-all-audited")).toBeTruthy();
    expect(requests.filter((request) => request.query.get("all") === "true")).toHaveLength(1);
    expect(screen.getAllByTestId("admin-datasets-download-btn")).toHaveLength(1);
  });

  it("never reads every user's jobs from the address", async () => {
    const { requests } = open("/admin/datasets?all=1");
    await screen.findByTestId("admin-datasets-table");
    expect(requests.some((request) => request.path === "/v1/datasets" && request.query.get("all") === "true")).toBe(false);
    expect((screen.getByTestId("admin-datasets-owner-select") as HTMLSelectElement).value).toBe("mine");
  });

  it("downloads through the single-use link as a plain browser download", async () => {
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => undefined);
    open();
    await userEvent.click(await screen.findByTestId("admin-datasets-download-btn"));
    await waitFor(() => expect(click).toHaveBeenCalledOnce());
    const anchor = click.mock.contexts[0] as HTMLAnchorElement;
    expect(anchor.getAttribute("href")).toBe("/v1/datasets/d-1/download?link=one-time");
    expect(anchor.download).toBe("brain-dataset-decision-rationale-d-1.zip");
    expect(document.querySelector("a[download]")).toBeNull();
  });

  it("cancels a running job and deletes after a confirmation", async () => {
    const { requests } = open();
    await userEvent.click(await screen.findByTestId("admin-datasets-cancel-btn"));
    const cancelDialog = screen.getByTestId("admin-datasets-cancel-dialog");
    expect(requests.some((request) => request.path.endsWith("/cancel"))).toBe(false);
    await userEvent.click(within(cancelDialog).getByTestId("admin-datasets-cancel-confirm-btn"));
    await waitFor(() => expect(screen.queryByTestId("admin-datasets-cancel-btn")).toBeNull());
    await userEvent.click(screen.getAllByTestId("admin-datasets-delete-btn")[0] as HTMLElement);
    const dialog = screen.getByTestId("admin-datasets-delete-dialog");
    expect(dialog.textContent).toContain("cannot be undone");
    await userEvent.click(within(dialog).getByTestId("admin-datasets-delete-confirm-btn"));
    await waitFor(() => expect(requests.some((request) => request.method === "DELETE")).toBe(true));
  });

  it("offers the server's recipes and their formats, starts a dry-run job and changes consent", async () => {
    const { requests } = open();
    const recipe = await screen.findByTestId("admin-datasets-recipe-select");
    await waitFor(() => expect((recipe as HTMLSelectElement).disabled).toBe(false));
    expect([...(recipe as HTMLSelectElement).options].map((option) => option.value)).toEqual(["", "takeaways-sft", "preference-pairs"]);
    expect((screen.getByTestId("admin-datasets-create-btn") as HTMLButtonElement).disabled).toBe(true);
    const org = [...(screen.getByTestId("admin-datasets-scope-select") as HTMLSelectElement).options].find((option) => option.value === "org");
    expect(org?.disabled).toBe(true);
    await userEvent.selectOptions(recipe, "preference-pairs");
    expect([...(screen.getByTestId("admin-datasets-format-select") as HTMLSelectElement).options].map((option) => option.value)).toEqual(["", "dpo"]);
    expect(screen.getByTestId("admin-datasets-new-form").textContent).toContain("Chosen and rejected answers");
    await userEvent.selectOptions(recipe, "takeaways-sft");
    await userEvent.click(screen.getByTestId("admin-datasets-create-btn"));
    await waitFor(() => expect(requests.find((request) => request.method === "POST" && request.path === "/v1/datasets")?.body)
      .toEqual({ scope: "me", recipe: "takeaways-sft", validationPercent: 10, strict: true, dryRun: true }));
    // A job of a recipe the server no longer lists still shows by its id.
    expect(screen.getByTestId("admin-datasets-table").textContent).toContain("retired-recipe");
    await userEvent.selectOptions(screen.getByTestId("admin-datasets-consent-select"), "org");
    await userEvent.click(screen.getByTestId("admin-datasets-consent-save-btn"));
    await waitFor(() => expect(requests.find((request) => request.method === "PUT")?.body).toEqual({ consent: "org" }));
  });
});
