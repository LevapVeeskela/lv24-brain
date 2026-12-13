import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, expectBody, needsAccessReason, toApiError, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, ResourceStore, fieldsOf, numberOf, textOf, timeOf, toLoadError } from "@/shared/lib";
import { accessReasonHeaders, isSafeSegment } from "@/entities/record";
import { listUsers, type User } from "@/entities/user";

/** The import route's compressed limit (POST /v1/import): a larger file is refused before upload. */
export const MAX_IMPORT_BYTES = 64 * 1024 * 1024;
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
  /** The plan's hash (a completed run); "" when the server sent none. */
  planHash: string;
  /** A bound import whose applied plan differs from the confirmed one (a concurrent write in between); written as reported. */
  planChanged: boolean;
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
    planHash: /^[0-9a-f]{64}$/.test(textOf(raw.planHash)) ? textOf(raw.planHash) : "", planChanged: raw.planChanged === true,
    dryRun: raw.dryRun === true, complete: raw.complete === true, visibility: textOf(raw.visibility),
    projects: { created: numberOf(projects.created), existing: numberOf(projects.existing), refused: numberOf(projects.refused) },
    kinds: Object.entries(object(raw.kinds)).map(([kind, counts]): [string, ImportCounts] => [kind, toCounts(counts)]).sort(([a], [b]) => a.localeCompare(b)),
    totals: toCounts(raw.totals), items, itemsTruncated: raw.itemsTruncated === true, droppedFields: dropped,
  };
}

/** `POST /v1/export/link`: the single-use link's same-origin path and expiry. The link value itself is never kept. */
export function toDownloadPath(value: unknown): { url: string; expiresAt: string } {
  const raw = fieldsOf(value, () => new InvalidAnswerError("download link"));
  const url = textOf(raw.url);
  if (!url.startsWith("/v1/")) throw new InvalidAnswerError("download link");
  return { url, expiresAt: timeOf(raw.expiresAt) };
}

/** Hands a same-origin path to the browser's download manager (`downloadPath` of shared/lib). */
export type StartDownload = (path: string, name: string) => void;

/** The zip a browser hands over (a File); the type is enough for the store and for tests. */
export interface ArchiveFile { name: string; size: number; arrayBuffer: Blob["arrayBuffer"] }

type ExportState =
  | { kind: "idle" }
  | { kind: "running" }
  /** The download was handed to the browser; the link expires at `expiresAt` and is used once. */
  | { kind: "done"; name: string; expiresAt: string }
  | { kind: "error"; error: unknown };

/** What a plan was computed for: the file (by name and size) and the import options. */
export interface PlanSource { name: string; size: number; options: ImportOptions }

type ImportState =
  | { kind: "idle" }
  /** `replanning`: the server's data changed since the confirmed preview; the dry run runs again. */
  | { kind: "planning"; replanning: boolean }
  /** `changedSincePreview`: this plan replaced one the admin had confirmed; a new confirmation is needed. */
  | { kind: "planned"; plan: ImportSummary; source: PlanSource; changedSincePreview: boolean }
  | { kind: "writing"; plan: ImportSummary; source: PlanSource }
  | { kind: "written"; result: ImportSummary }
  | { kind: "incomplete"; result: ImportSummary | null; error: unknown }
  | { kind: "error"; error: unknown };

/**
 * The exchange page. An export is a single-use link minted with the
 * export's filters (`POST /v1/export/link`) and handed to the browser's
 * download manager; the link value is never kept, logged or shown, and
 * "export again" mints a new one. An import always runs as a dry run first
 * and writes only after the admin confirms the plan: the write is bound to
 * that plan by its `planHash`, and is never sent without it. The bytes are
 * copied once when the plan is made, and that copy is what the dry run
 * checked and what the write sends: a file changed on disk afterwards is
 * not uploaded unseen. The copy and the hash are dropped with the plan.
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
  /** The hash of the plan on screen; the write sends it. */
  #planHash = "";
  /**
   * Bumped by every change of the file or the import options: an answer of
   * a dry run started under an older generation is dropped, so a plan only
   * ever belongs to the file and options on screen.
   */
  #importGeneration = 0;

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

  /** The plan on screen can be written: the server named it with a hash. */
  get writable(): boolean {
    return this.importState.kind === "planned" && this.#planHash !== "" && this.#copy !== null;
  }

  editExport(change: Partial<ExportOptions>) {
    this.exportOptions = { ...this.exportOptions, ...change };
    if (this.exportState.kind !== "running") this.exportState = { kind: "idle" };
  }

  /**
   * Mints a single-use export link with the export's filters (and the access
   * reason, when the server asked for one) and hands its path to `start`,
   * the browser's download manager. Every call mints a new link: a link is
   * used once and expires after 15 minutes. Returns false when a reason is
   * needed or the mint failed (413 export_too_large, 503 audit_unavailable…).
   */
  async runExport(start: StartDownload, reason?: string): Promise<boolean> {
    if (this.exportProblem || this.busy) return false;
    const controller = this.#fresh();
    this.exportState = { kind: "running" };
    try {
      const body = await expectBody(this.#api.POST("/v1/export/link", {
        params: { query: exportQuery(this.exportOptions, this.#dayStart) },
        headers: accessReasonHeaders(reason),
        signal: controller.signal,
      }));
      const link = toDownloadPath(body);
      const name = `brain-export-${this.exportOptions.scope}-${new Date().toISOString().slice(0, 10)}.zip`;
      start(link.url, name);
      runInAction(() => {
        this.exportReasonRequired = false;
        this.exportState = { kind: "done", name, expiresAt: link.expiresAt };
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

  /** Another file: a running preview is cancelled and its answer dropped. Refused while writing. */
  chooseFile(file: ArchiveFile | null) {
    if (this.importState.kind === "writing") return;
    this.file = file;
    this.#cancelPlanning();
    this.#dropPlan();
  }

  /** Other options: a plan holds for the options it was made with, so a plan or a running preview is dropped. Refused while writing. */
  editImport(change: Partial<ImportOptions>) {
    if (this.importState.kind === "writing") return;
    this.importOptions = { ...this.importOptions, ...change };
    const kind = this.importState.kind;
    if (kind === "planned" || kind === "planning") {
      this.#cancelPlanning();
      this.#dropPlan();
    }
  }

  /** Step 1: the server reads and validates the archive and answers what it would write, and the plan's hash. */
  async plan(): Promise<void> {
    const file = this.file;
    if (!file || this.fileTooLarge || this.busy) return;
    const generation = this.#importGeneration;
    const source: PlanSource = { name: file.name, size: file.size, options: { ...this.importOptions } };
    this.importState = { kind: "planning", replanning: false };
    this.#copy = null;
    this.#planHash = "";
    try {
      const copy = new Blob([await file.arrayBuffer()], { type: "application/zip" });
      if (generation !== this.#importGeneration) return;
      if (copy.size > MAX_IMPORT_BYTES) throw new ApiError(413, "archive_too_large", "the file grew above the import limit");
      await this.#dryRun(copy, source, false, generation);
    } catch (error) {
      if (generation !== this.#importGeneration) return;
      runInAction(() => { this.importState = { kind: "error", error: toLoadError(error) }; });
    }
  }

  /**
   * Step 2, after the admin confirmed the plan: the bytes the dry run
   * checked, with the same options and the plan's hash. A 409 plan_changed
   * (nothing written: the server's data changed since the preview) runs the
   * dry run again on the same bytes and asks for a new confirmation. A 200
   * with planChanged was written, but differs from the preview: the result
   * shows it.
   */
  async write(): Promise<void> {
    const copy = this.#copy;
    const planHash = this.#planHash;
    const state = this.importState;
    if (!copy || !planHash || state.kind !== "planned" || this.busy) return;
    const { source } = state;
    const generation = this.#importGeneration;
    this.importState = { kind: "writing", plan: state.plan, source };
    try {
      const result = await this.#send(copy, source.options, false, planHash);
      runInAction(() => {
        this.#dropCopy();
        this.importState = { kind: "written", result };
      });
    } catch (error) {
      if (error instanceof ApiError && error.status === 409 && error.code === "plan_changed") {
        runInAction(() => {
          this.#planHash = "";
          this.importState = { kind: "planning", replanning: true };
        });
        try {
          await this.#dryRun(copy, source, true, generation);
        } catch (replanError) {
          if (generation !== this.#importGeneration) return;
          runInAction(() => {
            this.#dropCopy();
            this.importState = { kind: "error", error: toLoadError(replanError) };
          });
        }
        return;
      }
      runInAction(() => {
        this.#dropCopy();
        this.importState = error instanceof IncompleteImport
          ? { kind: "incomplete", result: error.result, error: error.cause }
          : { kind: "error", error: toLoadError(error) };
      });
    }
  }

  /** A dry run of `copy` with the source's options; its answer is dropped when the file or options changed meanwhile. */
  async #dryRun(copy: Blob, source: PlanSource, changedSincePreview: boolean, generation: number): Promise<void> {
    const plan = await this.#send(copy, source.options, true);
    if (generation !== this.#importGeneration) return;
    runInAction(() => {
      this.#copy = copy;
      this.#planHash = plan.planHash;
      this.importState = { kind: "planned", plan, source, changedSincePreview };
    });
  }

  #cancelPlanning() {
    this.#importGeneration += 1;
    if (this.importState.kind === "planning") this.#controller?.abort();
  }

  #dropCopy() {
    this.#copy = null;
    this.#planHash = "";
  }

  resetImport() {
    this.#dropPlan();
  }

  dispose() {
    this.#dropCopy();
    this.#controller?.abort();
    this.users.dispose();
  }

  #dropPlan() {
    this.#dropCopy();
    this.importState = { kind: "idle" };
  }

  async #send(archive: Blob, options: ImportOptions, dryRun: boolean, planHash?: string): Promise<ImportSummary> {
    const controller = this.#fresh();
    const { createProjects, visibility } = options;
    const { data, error, response } = await this.#api.POST("/v1/import", {
      params: { query: { dryRun, createProjects, visibility, ...(planHash ? { planHash } : {}) } },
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
