import { describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { AuditStore } from "./AuditStore";
import { AUDIT_ACTIONS, auditActionLabel } from "./actions";
import { EMPTY_AUDIT_FILTERS, auditFiltersFromQuery, queryFromAuditFilters } from "./filters";

describe("audit filters", () => {
  it("round-trip through the address and refuse what they cannot send", () => {
    const filters = { ...EMPTY_AUDIT_FILTERS, actor: "alice", since: "2026-12-01", until: "2026-12-02" };
    expect(auditFiltersFromQuery(new URLSearchParams(queryFromAuditFilters(filters)))).toEqual(filters);
    expect(auditFiltersFromQuery(new URLSearchParams("since=2026-12-05&until=2026-12-01"))).toBeNull();
    expect(auditFiltersFromQuery(new URLSearchParams("since=yesterday"))).toBeNull();
  });
});

describe("audit export", () => {
  it("mints a CSV link with the current filters and hands only its path to the download manager", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/audit/csv-link" && request.method === "POST") {
        return json(201, { url: "/v1/audit/csv?link=acl_secret", link: "acl_secret", expiresAt: "2026-12-13T10:15:00Z" });
      }
      return undefined;
    });
    const store = new AuditStore(api, { ...EMPTY_AUDIT_FILTERS, actor: "alice", action: "settings.changed" });
    const start = vi.fn();
    expect(await store.exportCsv(start)).toBe(true);
    const mint = requests.find((request) => request.path === "/v1/audit/csv-link");
    expect(mint?.query.get("actor")).toBe("alice");
    expect(mint?.query.get("action")).toBe("settings.changed");
    expect(mint?.query.get("limit")).toBeNull();
    expect(start).toHaveBeenCalledWith("/v1/audit/csv?link=acl_secret", expect.stringMatching(/^brain-audit-\d{8}-\d{4}\.csv$/));
    expect(store.exportState).toEqual({ status: "done", expiresAt: "2026-12-13T10:15:00Z" });
    expect(JSON.stringify(store.exportState)).not.toContain("acl_");
    store.dispose();
  });

  it("reports a refusal and refuses a link that is not the audit CSV route", async () => {
    const answers = [apiError(503, "audit_unavailable"), json(201, { url: "/v1/export/download?link=x", link: "x", expiresAt: "2026-12-13T10:15:00Z" })];
    const { api } = fakeApi((request) => (request.path === "/v1/audit/csv-link" ? answers.shift() : undefined));
    const store = new AuditStore(api, EMPTY_AUDIT_FILTERS);
    const start = vi.fn();
    expect(await store.exportCsv(start)).toBe(false);
    expect(store.exportState).toMatchObject({ status: "error", error: { code: "audit_unavailable" } });
    expect(await store.exportCsv(start)).toBe(false);
    expect(start).not.toHaveBeenCalled();
    store.dispose();
  });
});

describe("audit export after typing", () => {
  it("reads the list with text typed within the debounce before minting, so the file matches the page", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path === "/v1/audit") return json(200, { items: [] });
      if (request.path === "/v1/audit/csv-link") return json(201, { url: "/v1/audit/csv?link=acl_x", link: "acl_x", expiresAt: "2026-12-13T10:15:00Z" });
      return undefined;
    });
    const store = new AuditStore(api, EMPTY_AUDIT_FILTERS);
    store.setText("actor", "bob");
    await store.exportCsv(vi.fn());
    const paths = requests.map((request) => `${request.path}:${request.query.get("actor") ?? ""}`);
    expect(paths).toEqual(["/v1/audit:bob", "/v1/audit/csv-link:bob"]);
    await new Promise((resolve) => setTimeout(resolve, 350));
    expect(requests).toHaveLength(2);
    store.dispose();
  });
});

describe("audit action labels", () => {
  it("labels known actions and leaves unknown ones to their raw id", () => {
    expect(auditActionLabel("settings.changed")).toBe("adminAudit.actionName.settings.changed");
    expect(auditActionLabel("note.review")).toBeUndefined();
    expect(auditActionLabel("constructor")).toBeUndefined();
    expect(AUDIT_ACTIONS).toContain("audit.csv_exported");
  });
});
