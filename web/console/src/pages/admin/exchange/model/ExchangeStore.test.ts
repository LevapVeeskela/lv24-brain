import { describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { ExchangeStore, MAX_IMPORT_BYTES, exportQuery, toImportSummary, type ArchiveFile } from "./ExchangeStore";

const dayStart = (day: string) => `${day}T00:00:00.000Z`;
const PLAN = { dryRun: true, complete: true, visibility: "private", projects: { created: 1, existing: 2, refused: 0 },
  kinds: { note: { created: 3, unchanged: 1, conflicts: 0, refused: 0 } }, totals: { created: 3, unchanged: 1, conflicts: 1, refused: 0 },
  items: [{ kind: "note", id: "n1", projectId: "p", action: "conflict" }], itemsTruncated: false, droppedFields: { note: ["x"] } };

const archive = (content = "PK\u0003\u0004"): ArchiveFile => {
  const blob = new Blob([content], { type: "application/zip" });
  return { name: "brain.zip", size: blob.size, arrayBuffer: () => blob.arrayBuffer() };
};

describe("export", () => {
  it("maps options to the query", () => {
    expect(exportQuery({ scope: "user", userId: "u-1", project: "p", since: "2026-12-01", includeSessions: true }, dayStart))
      .toEqual({ scope: "user:u-1", project: "p", since: "2026-12-01T00:00:00.000Z", includeSessions: true });
    expect(exportQuery({ scope: "me", userId: "", project: "", since: "", includeSessions: false }, dayStart)).toEqual({ scope: "me" });
  });

  it("hands the archive to save as a Blob and asks for a reason when the server needs one", async () => {
    let reasonAsked = false;
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/export") return undefined;
      if (!request.headers.get("X-Access-Reason-Encoded")) { reasonAsked = true; return apiError(400, "access_reason_required"); }
      return new Response(new Blob(["PK zip"]), { status: 200, headers: { "Content-Type": "application/zip" } });
    });
    const save = vi.fn();
    const store = new ExchangeStore(api, dayStart);
    store.editExport({ scope: "org" });
    expect(await store.runExport(save)).toBe(false);
    expect(reasonAsked && store.exportReasonRequired).toBe(true);
    expect(await store.runExport(save, "migration")).toBe(true);
    const [blob, name] = save.mock.calls[0] ?? [];
    expect(blob).toBeInstanceOf(Blob);
    expect(name).toMatch(/^brain-export-org-\d{4}-\d{2}-\d{2}\.zip$/);
    expect(store.exportState).toMatchObject({ kind: "done", bytes: 6 });
    expect(requests.at(-1)?.query.get("scope")).toBe("org");
  });
});

describe("import", () => {
  it("plans with a dry run and writes the same file with the same options only after the plan", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/import") return undefined;
      const dry = request.query.get("dryRun") === "true";
      return json(200, { ...PLAN, dryRun: dry });
    });
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    store.editImport({ visibility: "project", createProjects: true });
    await store.write();
    expect(requests).toHaveLength(0);
    await store.plan();
    expect(store.importState.kind).toBe("planned");
    await store.write();
    expect(store.importState).toMatchObject({ kind: "written" });
    expect(requests.map((request) => request.query.get("dryRun"))).toEqual(["true", "false"]);
    expect(requests.every((request) => request.query.get("visibility") === "project" && request.query.get("createProjects") === "true")).toBe(true);
    expect(requests[0]?.headers.get("Content-Type")).toBe("application/zip");
  });

  it("writes the bytes the dry run checked, even when the file changed on disk afterwards", async () => {
    const { api, requests } = fakeApi((request) => (request.path === "/v1/import" ? json(200, PLAN) : undefined));
    let reads = 0;
    const changing: ArchiveFile = { name: "brain.zip", size: 6, arrayBuffer: () => new Blob([reads++ === 0 ? "PK-one" : "PK-two"]).arrayBuffer() };
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(changing);
    await store.plan();
    await store.write();
    expect(requests.map((request) => request.body)).toEqual(["PK-one", "PK-one"]);
    expect(reads).toBe(1);
    await store.write();
    expect(requests).toHaveLength(2);
  });

  it("drops the plan when the options change", async () => {
    const { api } = fakeApi((request) => (request.path === "/v1/import" ? json(200, PLAN) : undefined));
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    await store.plan();
    store.editImport({ visibility: "org" });
    expect(store.importState.kind).toBe("idle");
  });

  it("refuses a file above the limit before uploading", async () => {
    const { api, requests } = fakeApi(() => undefined);
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile({ ...archive(), size: MAX_IMPORT_BYTES + 1 });
    await store.plan();
    expect(store.fileTooLarge).toBe(true);
    expect(requests).toHaveLength(0);
  });

  it("reports the partial result of an import that stopped", async () => {
    const { api } = fakeApi((request) => {
      if (request.path !== "/v1/import") return undefined;
      if (request.query.get("dryRun") === "true") return json(200, PLAN);
      return json(500, { error: { code: "import_incomplete", message: "stopped" }, result: { ...PLAN, dryRun: false, complete: false } });
    });
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    await store.plan();
    await store.write();
    expect(store.importState).toMatchObject({ kind: "incomplete", result: { complete: false } });
  });

  it("parses the summary defensively", () => {
    const summary = toImportSummary(PLAN);
    expect(summary.kinds).toEqual([["note", { created: 3, unchanged: 1, conflicts: 0, refused: 0 }]]);
    expect(summary.droppedFields).toEqual([["note", ["x"]]]);
    expect(toImportSummary({}).totals).toEqual({ created: 0, unchanged: 0, conflicts: 0, refused: 0 });
  });
});
