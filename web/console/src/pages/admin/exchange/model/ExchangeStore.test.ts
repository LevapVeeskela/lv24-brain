import { describe, expect, it, vi } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { ExchangeStore, MAX_IMPORT_BYTES, exportQuery, toImportSummary, type ArchiveFile } from "./ExchangeStore";

const dayStart = (day: string) => `${day}T00:00:00.000Z`;
const HASH = "a".repeat(64);
const HASH2 = "b".repeat(64);
const PLAN = { planHash: HASH, dryRun: true, complete: true, visibility: "private", projects: { created: 1, existing: 2, refused: 0 },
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

  it("mints a link (asking for a reason when the server needs one) and hands only its path to the download manager", async () => {
    let reasonAsked = false;
    let minted = 0;
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/export/link" || request.method !== "POST") return undefined;
      if (!request.headers.get("X-Access-Reason-Encoded")) { reasonAsked = true; return apiError(400, "access_reason_required"); }
      minted += 1;
      return json(201, { url: `/v1/export/download?link=xpl_secret${minted}`, link: `xpl_secret${minted}`, expiresAt: "2026-12-13T10:15:00Z" });
    });
    const start = vi.fn();
    const store = new ExchangeStore(api, dayStart);
    store.editExport({ scope: "org" });
    expect(await store.runExport(start)).toBe(false);
    expect(reasonAsked && store.exportReasonRequired).toBe(true);
    expect(start).not.toHaveBeenCalled();
    expect(await store.runExport(start, "migration")).toBe(true);
    const [path, name] = start.mock.calls[0] ?? [];
    expect(path).toBe("/v1/export/download?link=xpl_secret1");
    expect(name).toMatch(/^brain-export-org-\d{4}-\d{2}-\d{2}\.zip$/);
    expect(store.exportState).toEqual({ kind: "done", name, expiresAt: "2026-12-13T10:15:00Z" });
    expect(JSON.stringify(store.exportState)).not.toContain("xpl_");
    expect(requests.at(-1)?.query.get("scope")).toBe("org");
    expect(requests.some((request) => request.path === "/v1/export")).toBe(false);
    // "Export again" mints a new link; the used one is never sent twice.
    expect(await store.runExport(start, "migration")).toBe(true);
    expect(start.mock.calls[1]?.[0]).toBe("/v1/export/download?link=xpl_secret2");
  });

  it("reports a mint refusal (413 export_too_large, 503 audit_unavailable) and a link that is not an API path", async () => {
    const answers = [apiError(413, "export_too_large"), apiError(503, "audit_unavailable"), json(201, { url: "https://evil.example.test/x", link: "x", expiresAt: "2026-12-13T10:15:00Z" })];
    const { api } = fakeApi((request) => (request.path === "/v1/export/link" ? answers.shift() : undefined));
    const start = vi.fn();
    const store = new ExchangeStore(api, dayStart);
    for (const code of ["export_too_large", "audit_unavailable", "invalid_answer"]) {
      expect(await store.runExport(start)).toBe(false);
      expect(store.exportState.kind).toBe("error");
      if (code !== "invalid_answer") expect(store.exportState).toMatchObject({ error: { code } });
    }
    expect(start).not.toHaveBeenCalled();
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
    expect(requests.map((request) => request.query.get("planHash"))).toEqual([null, HASH]);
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

  it("on 409 plan_changed writes nothing, plans again and asks for a new confirmation", async () => {
    let planned = 0;
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/import") return undefined;
      if (request.query.get("dryRun") === "true") return json(200, { ...PLAN, planHash: planned++ === 0 ? HASH : HASH2 });
      if (request.query.get("planHash") === HASH) return json(409, { error: { code: "plan_changed", message: "changed", details: { planHash: HASH2 } } });
      return json(200, { ...PLAN, dryRun: false, planHash: HASH2 });
    });
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    await store.plan();
    await store.write();
    expect(store.importState).toMatchObject({ kind: "planned", changedSincePreview: true });
    expect(requests.map((request) => request.query.get("dryRun"))).toEqual(["true", "false", "true"]);
    await store.write();
    expect(requests.at(-1)?.query.get("planHash")).toBe(HASH2);
    expect(store.importState).toMatchObject({ kind: "written" });
  });

  it("shows a write applied with a changed plan", async () => {
    const { api } = fakeApi((request) => {
      if (request.path !== "/v1/import") return undefined;
      return json(200, request.query.get("dryRun") === "true" ? PLAN : { ...PLAN, dryRun: false, planHash: HASH2, planChanged: true });
    });
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    await store.plan();
    await store.write();
    expect(store.importState).toMatchObject({ kind: "written", result: { planChanged: true, planHash: HASH2 } });
  });

  it("never sends a real import without the plan's hash", async () => {
    const { api, requests } = fakeApi((request) => (request.path === "/v1/import" ? json(200, { ...PLAN, planHash: undefined }) : undefined));
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    await store.plan();
    expect(store.writable).toBe(false);
    await store.write();
    expect(requests).toHaveLength(1);
  });

  it("drops the plan when the options change", async () => {
    const { api } = fakeApi((request) => (request.path === "/v1/import" ? json(200, PLAN) : undefined));
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    await store.plan();
    store.editImport({ visibility: "org" });
    expect(store.importState.kind).toBe("idle");
  });

  it("drops a preview of a file replaced while it ran: the plan and the write belong to the file on screen", async () => {
    let release: (() => void) | undefined;
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/import") return undefined;
      if (request.body === "PK-old") return new Promise<Response>((resolve) => { release = () => resolve(json(200, PLAN)); });
      return json(200, { ...PLAN, planHash: HASH2 });
    });
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile({ ...archive("PK-old"), name: "old.zip" });
    const running = store.plan();
    await vi.waitFor(() => expect(requests).toHaveLength(1));
    store.chooseFile({ ...archive("PK-new"), name: "new.zip" });
    expect(requests[0]?.signal.aborted).toBe(true);
    release?.();
    await running;
    expect(store.importState.kind).toBe("idle");
    await store.plan();
    expect(store.importState).toMatchObject({ kind: "planned", source: { name: "new.zip", size: 6 } });
    await store.write();
    expect(requests.map((request) => request.body)).toEqual(["PK-old", "PK-new", "PK-new"]);
    expect(requests.at(-1)?.query.get("planHash")).toBe(HASH2);
  });

  it("drops a preview whose file was still being read when another file was chosen", async () => {
    const { api, requests } = fakeApi((request) => (request.path === "/v1/import" ? json(200, PLAN) : undefined));
    let read: ((buffer: ArrayBuffer) => void) | undefined;
    const slow: ArchiveFile = { name: "slow.zip", size: 4, arrayBuffer: () => new Promise<ArrayBuffer>((resolve) => { read = resolve; }) };
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(slow);
    const running = store.plan();
    store.chooseFile(archive());
    read?.(await new Blob(["PK-slow"]).arrayBuffer());
    await running;
    expect(requests).toHaveLength(0);
    expect(store.importState.kind).toBe("idle");
  });

  it("drops a preview when an option changes while it runs, and the plan keeps the options it was made with", async () => {
    let release: (() => void) | undefined;
    const { api, requests } = fakeApi((request) => {
      if (request.path !== "/v1/import") return undefined;
      if (request.query.get("visibility") === "private") return new Promise<Response>((resolve) => { release = () => resolve(json(200, PLAN)); });
      return json(200, PLAN);
    });
    const store = new ExchangeStore(api, dayStart);
    store.chooseFile(archive());
    const running = store.plan();
    await vi.waitFor(() => expect(requests).toHaveLength(1));
    store.editImport({ visibility: "org" });
    release?.();
    await running;
    expect(store.importState.kind).toBe("idle");
    await store.plan();
    expect(store.importState).toMatchObject({ kind: "planned", source: { options: { visibility: "org" } } });
    await store.write();
    expect(requests.at(-1)?.query.get("visibility")).toBe("org");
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
