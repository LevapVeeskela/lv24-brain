import { makeAutoObservable, runInAction } from "mobx";
import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, boolOf, fieldsOf, numberOf, textOf, timeOf, toLoadError } from "@/shared/lib";

/** `GET /v1/admin/status`: the build, whether the database answers, and the schema versions. */
export interface ServerStatus {
  version: string;
  commit: string;
  date: string;
  go: string;
  ready: boolean;
  /** 0 when the store has none or the database does not answer. */
  schemaVersion: number;
  /** 0 outside the Postgres server. */
  supportedSchemaVersion: number;
  /** The retention job; null in memory mode or when the database does not answer. */
  retention: RetentionStatus | null;
  /** Bounded row counts; null like retention, and before the first successful count. */
  counts: TableCounts | null;
}

/** Tables a retention run deletes from, in the server's order. */
export const RETENTION_TABLES = ["audit_events", "access_audit", "revisions", "auth_revocations", "refresh_tokens", "api_tokens"] as const;

export interface RetentionRun {
  startedAt: string;
  finishedAt: string;
  outcome: "completed" | "failed";
  removed: ReadonlyArray<readonly [string, number]>;
  /** A failed run's message, redacted by the server; "" otherwise. */
  error: string;
}

export interface RetentionStatus {
  enabled: boolean;
  intervalSeconds: number;
  /** "" when disabled or while a run is in progress. */
  nextRunAt: string;
  lastRun: RetentionRun | null;
}

export interface TableCount {
  table: string;
  rows: number;
  /** Counting stopped at the cap: the table holds more than `rows`. */
  atLeast: boolean;
  /** The count failed or timed out and no earlier pass of this process counted the table (rows is 0). */
  unknown: boolean;
  /** The latest pass could not count the table: `rows`/`atLeast` are an earlier pass's, `ageSeconds` old. */
  stale: boolean;
  /** With `stale`: how old `rows` is, in seconds; 0 otherwise. */
  ageSeconds: number;
}

export interface TableCounts {
  limit: number;
  countedAt: string;
  ageSeconds: number;
  tables: TableCount[];
}

const invalidStatus = () => new InvalidAnswerError("server status");
const objectOrNull = (value: unknown) => (value !== null && typeof value === "object" && !Array.isArray(value) ? fieldsOf(value, invalidStatus) : null);
const includes = (list: readonly string[], value: string) => list.includes(value);
const count = (value: unknown) => (typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : 0);

function toRetentionRun(value: unknown): RetentionRun | null {
  const raw = objectOrNull(value);
  if (!raw) return null;
  const outcome = raw.outcome === "completed" || raw.outcome === "failed" ? raw.outcome : null;
  const finishedAt = timeOf(raw.finishedAt);
  if (!outcome || !finishedAt) throw invalidStatus();
  const removed = objectOrNull(raw.removed) ?? {};
  return {
    startedAt: timeOf(raw.startedAt), finishedAt, outcome, error: outcome === "failed" ? textOf(raw.error) : "",
    // Known tables in their order, then any table a newer server reports, by its raw name.
    removed: [...RETENTION_TABLES, ...Object.keys(removed).filter((table) => !includes(RETENTION_TABLES, table)).sort()]
      .map((table) => [table, count(removed[table])] as const),
  };
}

export function toRetention(value: unknown): RetentionStatus | null {
  const raw = objectOrNull(value);
  if (!raw) return null;
  if (typeof raw.enabled !== "boolean") throw invalidStatus();
  return { enabled: raw.enabled, intervalSeconds: count(raw.intervalSeconds), nextRunAt: timeOf(raw.nextRunAt), lastRun: toRetentionRun(raw.lastRun) };
}

export function toCounts(value: unknown): TableCounts | null {
  const raw = objectOrNull(value);
  if (!raw) return null;
  if (!Array.isArray(raw.tables)) throw invalidStatus();
  const tables = raw.tables.map((item): TableCount => {
    const table = fieldsOf(item, invalidStatus);
    const name = textOf(table.table);
    if (!name) throw invalidStatus();
    const stale = table.stale === true && table.unknown !== true;
    return {
      table: name, rows: count(table.rows), atLeast: table.atLeast === true, unknown: table.unknown === true,
      stale, ageSeconds: stale ? count(table.ageSeconds) : 0,
    };
  });
  return { limit: count(raw.limit), countedAt: timeOf(raw.countedAt), ageSeconds: count(raw.ageSeconds), tables };
}

export function toServerStatus(value: unknown): ServerStatus {
  const raw = fieldsOf(value, () => new InvalidAnswerError("server status"));
  const build = raw.build !== null && typeof raw.build === "object" ? fieldsOf(raw.build, () => new InvalidAnswerError("server status")) : {};
  if (typeof raw.ready !== "boolean") throw new InvalidAnswerError("server status");
  return {
    version: textOf(build.version), commit: textOf(build.commit), date: textOf(build.date), go: textOf(build.go),
    ready: boolOf(raw.ready), schemaVersion: numberOf(raw.schemaVersion), supportedSchemaVersion: numberOf(raw.supportedSchemaVersion),
    retention: toRetention(raw.retention), counts: toCounts(raw.counts),
  };
}

/** `GET /ready`: 200 ready, 503 not ready (with the error envelope); anything else could not be checked. */
export type Readiness = { ready: true } | { ready: false; reason: string } | { ready: null; error: unknown };

async function readReadiness(api: ApiClient, signal: AbortSignal): Promise<Readiness> {
  try {
    const { response, error } = await api.GET("/ready", { signal });
    if (response.ok) return { ready: true };
    if (response.status === 503) {
      const envelope = error !== null && typeof error === "object" && "error" in error ? error.error : null;
      const message = envelope !== null && typeof envelope === "object" && "message" in envelope ? textOf(envelope.message) : "";
      return { ready: false, reason: message };
    }
    return { ready: null, error: new InvalidAnswerError(`readiness answered ${response.status}`) };
  } catch (error) {
    if (signal.aborted) throw error;
    return { ready: null, error: toLoadError(error) };
  }
}

/** The server health page: one read of both answers, again only when the admin refreshes (no polling). */
export class HealthStore {
  status: "loading" | "ready" | "error" = "loading";
  server: ServerStatus | null = null;
  readiness: Readiness | null = null;
  error: unknown = null;
  checkedAt = "";
  readonly #api: ApiClient;
  readonly #now: () => Date;
  #controller: AbortController | null = null;

  constructor(api: ApiClient, now: () => Date = () => new Date()) {
    this.#api = api;
    this.#now = now;
    makeAutoObservable(this, {}, { autoBind: true });
  }

  /** The database is older than this binary understands, or newer (a downgrade). */
  get schemaMismatch(): boolean {
    const server = this.server;
    return server !== null && server.schemaVersion > 0 && server.supportedSchemaVersion > 0 && server.schemaVersion !== server.supportedSchemaVersion;
  }

  async load(): Promise<void> {
    this.#controller?.abort();
    const controller = new AbortController();
    this.#controller = controller;
    this.status = "loading";
    this.error = null;
    try {
      const [body, readiness] = await Promise.all([
        expectBody(this.#api.GET("/v1/admin/status", { signal: controller.signal })),
        readReadiness(this.#api, controller.signal),
      ]);
      const server = toServerStatus(body);
      runInAction(() => {
        this.server = server;
        this.readiness = readiness;
        this.checkedAt = this.#now().toISOString();
        this.status = "ready";
      });
    } catch (error) {
      if (controller.signal.aborted) return;
      runInAction(() => {
        this.error = toLoadError(error);
        this.status = "error";
      });
    }
  }

  dispose() {
    this.#controller?.abort();
  }
}
