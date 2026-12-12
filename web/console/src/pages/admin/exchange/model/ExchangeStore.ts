import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, needsAccessReason, toApiError, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, ResourceStore, fieldsOf, numberOf, textOf, toLoadError } from "@/shared/lib";
import { accessReasonHeaders, isSafeSegment } from "@/entities/record";
import { listUsers, type User } from "@/entities/user";

/** The import route's compressed limit (POST /v1/import): a larger file is refused before upload. */
export const MAX_IMPORT_BYTES = 64 * 1024 * 1024;
/**
 * An export is prepared in the browser before it is saved. The server bounds
 * an archive to 256 MiB decompressed; above the import limit the page warns
 * that this console cannot import the file back.
 */
export const EXPORT_WARN_BYTES = MAX_IMPORT_BYTES;
const DAY = /^\d{4}-\d{2}-\d{2}$/;

export type ExportScope = "me" | "org" | "user";
export interface ExportOptions {
  scope: ExportScope;
  /** The user id for scope "user". */
  userId: string;
  project: string;
  /** A local day ("" for everything). */
  since: string;
  includeSessions: boolean;
}

export const EMPTY_EXPORT: ExportOptions = { scope: "me", userId: "", project: "", since: "", includeSessions: false };

export function exportProblem(options: ExportOptions): "user" | "project" | "since" | null {
  if (options.scope === "user" && !isSafeSegment(options.userId)) return "user";
  if (options.project && !isSafeSegment(options.project)) return "project";
  if (options.since && !DAY.test(options.since)) return "since";
  return null;
}

export type DayStart = (day: string) => string | undefined;

export function exportQuery(options: ExportOptions, dayStart: DayStart) {
  const since = options.since ? dayStart(options.since) : undefined;
  return {
    scope: options.scope === "user" ? `user:${options.userId}` : options.scope,
    ...(options.project ? { project: options.project } : {}),
    ...(since ? { since } : {}),
    ...(options.includeSessions ? { includeSessions: true } : {}),
  };
}

export type ImportVisibility = "private" | "project" | "org";
export const IMPORT_VISIBILITIES: readonly ImportVisibility[] = ["private", "project", "org"];
export interface ImportOptions {
  visibility: ImportVisibility;
  createProjects: boolean;
}

export interface ImportCounts { created: number; unchanged: number; conflicts: number; refused: number }
export interface ImportItem { kind: string; id: string; projectId: string; action: string; reason: string }
export interface ImportSummary {
  dryRun: boolean;
  complete: boolean;
  visibility: string;
  projects: { created: number; existing: number; refused: number };
  kinds: Array<[string, ImportCounts]>;
  totals: ImportCounts;
  items: ImportItem[];
  itemsTruncated: boolean;
  droppedFields: Array<[string, string[]]>;
}

const object = (value: unknown): Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? fieldsOf(value, () => new InvalidAnswerError("import summary")) : {};

function toCounts(value: unknown): ImportCounts {
  const raw = object(value);
  return { created: numberOf(raw.created), unchanged: numberOf(raw.unchanged), conflicts: numberOf(raw.conflicts), refused: numberOf(raw.refused) };
}

export function toImportSummary(value: unknown): ImportSummary {
  const raw = fieldsOf(value, () => new InvalidAnswerError("import summary"));
  const projects = object(raw.projects);
  const items = Array.isArray(raw.items) ? raw.items.map((item) => {
    const line = object(item);
    return { kind: textOf(line.kind), id: textOf(line.id), projectId: textOf(line.projectId), action: textOf(line.action), reason: textOf(line.reason) };
  }) : [];
  const dropped = Object.entries(object(raw.droppedFields))
    .map(([kind, fields]): [string, string[]] => [kind, Array.isArray(fields) ? fields.filter((field): field is string => typeof field === "string") : []])
    .sort(([a], [b]) => a.localeCompare(b));
  return {
    dryRun: raw.dryRun === true, complete: raw.complete === true, visibility: textOf(raw.visibility),
    projects: { created: numberOf(projects.created), existing: numberOf(projects.existing), refused: numberOf(projects.refused) },
    kinds: Object.entries(object(raw.kinds)).map(([kind, counts]): [string, ImportCounts] => [kind, toCounts(counts)]).sort(([a], [b]) => a.localeCompare(b)),
    totals: toCounts(raw.totals), items, itemsTruncated: raw.itemsTruncated === true, droppedFields: dropped,
  };
}

/** The zip a browser hands over (a File); the type is enough for the store and for tests. */
export interface ArchiveFile { name: string; size: number; arrayBuffer: Blob["arrayBuffer"] }

type ExportState =
  | { kind: "idle" }
  | { kind: "running" }
  | { kind: "done"; bytes: number; name: string }
  | { kind: "error"; error: unknown };

type ImportState =
  | { kind: "idle" }
  | { kind: "planning" }
  | { kind: "planned"; plan: ImportSummary }
  | { kind: "writing"; plan: ImportSummary }
  | { kind: "written"; result: ImportSummary }
  | { kind: "incomplete"; result: ImportSummary | null; error: unknown }
  | { kind: "error"; error: unknown };

/**
 * The exchange page: an LvEF export prepared in the browser and saved by the
 * caller, and an import that always runs as a dry run first and writes only
 * after the admin confirms the plan with the same options. The bytes are
 * copied once when the plan is made, and that copy is what the dry run
 * checked and what the write sends: a file changed on disk afterwards is
 * not uploaded unseen. The copy is dropped with the plan.
 */
export class ExchangeStore {
  exportOptions: ExportOptions = { ...EMPTY_EXPORT };
  exportState: ExportState = { kind: "idle" };
  exportReasonRequired = false;
  importOptions: ImportOptions = { visibility: "private", createProjects: false };
  file: ArchiveFile | null = null;
  importState: ImportState = { kind: "idle" };
  /** Loaded when the admin picks "One user" for the export. */
  readonly users: ResourceStore<User[]>;
  readonly #api: ApiClient;
  readonly #dayStart: DayStart;
  #controller: AbortController | null = null;
  /** The archive as read for the plan (at most MAX_IMPORT_BYTES); null without a plan. */
  #copy: Blob | null = null;

  constructor(api: ApiClient, dayStart: DayStart) {
    this.#api = api;
    this.#dayStart = dayStart;
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    makeAutoObservable(this, { users: false }, { autoBind: true });
  }

  /** PageStore: the page reads nothing on its own; every request starts from the admin's action. */
  load(): void {
    // Nothing to read up front.
  }

  get exportProblem() {
    return exportProblem(this.exportOptions);
  }

  get fileTooLarge(): boolean {
    return this.file !== null && this.file.size > MAX_IMPORT_BYTES;
  }

  get busy(): boolean {
    return this.exportState.kind === "running" || this.importState.kind === "planning" || this.importState.kind === "writing";
  }

  editExport(change: Partial<ExportOptions>) {
    this.exportOptions = { ...this.exportOptions, ...change };
    if (this.exportState.kind !== "running") this.exportState = { kind: "idle" };
  }

  /**
   * Reads the archive with `Response.blob()` (one copy, no ArrayBuffer) and
   * hands it to `save`. Returns false when a reason is needed or it failed.
   */
  async runExport(save: (blob: Blob, name: string) => void, reason?: string): Promise<boolean> {
    if (this.exportProblem || this.busy) return false;
    const controller = this.#fresh();
    this.exportState = { kind: "running" };
    try {
      const { data, error, response } = await this.#api.POST("/v1/export", {
        params: { query: exportQuery(this.exportOptions, this.#dayStart) },
        headers: accessReasonHeaders(reason),
        parseAs: "blob",
        signal: controller.signal,
      });
      if (!response.ok) throw toApiError(response.status, error, response.headers.get("Retry-After"));
      if (!(data instanceof Blob) || data.size === 0) throw new ApiError(response.status, "empty_response", "the server answered without an archive");
      const name = `brain-export-${this.exportOptions.scope}-${new Date().toISOString().slice(0, 10)}.zip`;
      save(data, name);
      runInAction(() => {
        this.exportReasonRequired = false;
        this.exportState = { kind: "done", bytes: data.size, name };
      });
      return true;
    } catch (error) {
      if (controller.signal.aborted) return false;
      runInAction(() => {
        if (needsAccessReason(error)) {
          this.exportReasonRequired = true;
          this.exportState = { kind: "idle" };
        } else this.exportState = { kind: "error", error: toLoadError(error) };
      });
      return false;
    }
  }

  dismissExportReason() {
    this.exportReasonRequired = false;
  }

  chooseFile(file: ArchiveFile | null) {
    this.file = file;
    this.#dropPlan();
  }

  editImport(change: Partial<ImportOptions>) {
    this.importOptions = { ...this.importOptions, ...change };
    // A plan holds for the options it was made with.
    if (this.importState.kind === "planned") this.#dropPlan();
  }

  /** Step 1: the server reads and validates the archive and answers what it would write. */
  async plan(): Promise<void> {
    const file = this.file;
    if (!file || this.fileTooLarge || this.busy) return;
    this.importState = { kind: "planning" };
    this.#copy = null;
    try {
      const copy = new Blob([await file.arrayBuffer()], { type: "application/zip" });
      if (copy.size > MAX_IMPORT_BYTES) throw new ApiError(413, "archive_too_large", "the file grew above the import limit");
      const plan = await this.#send(copy, true);
      runInAction(() => {
        this.#copy = copy;
        this.importState = { kind: "planned", plan };
      });
    } catch (error) {
      runInAction(() => { this.importState = { kind: "error", error: toLoadError(error) }; });
    }
  }

  /** Step 2, after the admin confirmed the plan: the bytes the dry run checked, with the same options, written. */
  async write(): Promise<void> {
    const copy = this.#copy;
    const state = this.importState;
    if (!copy || state.kind !== "planned" || this.busy) return;
    this.importState = { kind: "writing", plan: state.plan };
    this.#copy = null;
    try {
      const result = await this.#send(copy, false);
      runInAction(() => { this.importState = { kind: "written", result }; });
    } catch (error) {
      runInAction(() => {
        this.importState = error instanceof IncompleteImport
          ? { kind: "incomplete", result: error.result, error: error.cause }
          : { kind: "error", error: toLoadError(error) };
      });
    }
  }

  resetImport() {
    this.#dropPlan();
  }

  dispose() {
    this.#copy = null;
    this.#controller?.abort();
    this.users.dispose();
  }

  #dropPlan() {
    this.#copy = null;
    this.importState = { kind: "idle" };
  }

  async #send(archive: Blob, dryRun: boolean): Promise<ImportSummary> {
    const controller = this.#fresh();
    const { createProjects, visibility } = this.importOptions;
    const { data, error, response } = await this.#api.POST("/v1/import", {
      params: { query: { dryRun, createProjects, visibility } },
      // The body is the copy itself (the auth middleware does not replay a body this large after a 401: SessionRetryError).
      body: "",
      bodySerializer: () => archive,
      headers: { "Content-Type": "application/zip" },
      signal: controller.signal,
    });
    // 500 import_incomplete carries the partial result next to the error envelope.
    const body: unknown = error;
    if (response.status === 500 && body !== null && typeof body === "object" && "result" in body) {
      let result: ImportSummary | null = null;
      try { result = toImportSummary(body.result); } catch { result = null; }
      throw new IncompleteImport(result, toApiError(response.status, error, null));
    }
    if (!response.ok) throw toApiError(response.status, error, response.headers.get("Retry-After"));
    return toImportSummary(data);
  }

  #fresh(): AbortController {
    this.#controller?.abort();
    const controller = new AbortController();
    this.#controller = controller;
    return controller;
  }
}

class IncompleteImport extends Error {
  readonly result: ImportSummary | null;
  override readonly cause: unknown;
  constructor(result: ImportSummary | null, cause: unknown) {
    super("import_incomplete");
    this.result = result;
    this.cause = cause;
  }
}
