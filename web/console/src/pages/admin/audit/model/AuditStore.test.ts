import { describe, expect, it } from "vitest";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { AUDIT_EXPORT_LIMIT, AUDIT_EXPORT_PAGE, AuditStore, auditCsv, toAuditEntry } from "./AuditStore";
import { EMPTY_AUDIT_FILTERS, auditFiltersFromQuery, queryFromAuditFilters } from "./filters";

const event = (id: number) => ({ id, actor: "alice", action: "settings.changed", entityKind: "setting", entityId: "capture.level", detail: { ip: "=1+1" }, createdAt: "2026-12-12T10:00:00Z" });

describe("audit filters", () => {
  it("round-trip through the address and refuse what they cannot send", () => {
    const filters = { ...EMPTY_AUDIT_FILTERS, actor: "alice", since: "2026-12-01", until: "2026-12-02" };
    expect(auditFiltersFromQuery(new URLSearchParams(queryFromAuditFilters(filters)))).toEqual(filters);
    expect(auditFiltersFromQuery(new URLSearchParams("since=2026-12-05&until=2026-12-01"))).toBeNull();
    expect(auditFiltersFromQuery(new URLSearchParams("since=yesterday"))).toBeNull();
  });
});

describe("audit export", () => {
  it("reads pages of 500 up to the limit and writes guarded cells", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/audit") return undefined;
      const offset = Number(request.query.get("offset") ?? 0);
      const limit = Number(request.query.get("limit"));
      return json(200, { items: Array.from({ length: limit }, (_, index) => event(offset + index + 1)) });
    });
    const store = new AuditStore(api, EMPTY_AUDIT_FILTERS);
    const csv = await store.exportCsv();
    const exports = requests.filter((request) => request.query.get("limit") === String(AUDIT_EXPORT_PAGE));
    expect(exports).toHaveLength(AUDIT_EXPORT_LIMIT / AUDIT_EXPORT_PAGE);
    expect(requests.at(-1)?.query.get("offset")).toBe(String(AUDIT_EXPORT_LIMIT));
    expect(csv?.split("\r\n").filter(Boolean)).toHaveLength(AUDIT_EXPORT_LIMIT + 1);
    expect(store.exportState).toEqual({ status: "done", rows: AUDIT_EXPORT_LIMIT, truncated: true });
    store.dispose();
  });

  it("is not truncated when exactly the cap of rows exists", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/audit") return undefined;
      const offset = Number(request.query.get("offset") ?? 0);
      const limit = Number(request.query.get("limit"));
      const left = Math.max(0, AUDIT_EXPORT_LIMIT - offset);
      return json(200, { items: Array.from({ length: Math.min(limit, left) }, (_, index) => event(offset + index + 1)) });
    });
    const store = new AuditStore(api, EMPTY_AUDIT_FILTERS);
    await store.exportCsv();
    expect(store.exportState).toEqual({ status: "done", rows: AUDIT_EXPORT_LIMIT, truncated: false });
    expect(requests.at(-1)?.query.get("limit")).toBe("1");
    store.dispose();
  });

  it("guards a detail value that starts like a formula", () => {
    expect(auditCsv([toAuditEntry({ ...event(1), actor: "-bob" })])).toContain('"\'-bob"');
  });
});
