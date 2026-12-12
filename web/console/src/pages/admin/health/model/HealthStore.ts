import { makeAutoObservable, runInAction } from "mobx";
import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, boolOf, fieldsOf, numberOf, textOf, toLoadError } from "@/shared/lib";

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
}

export function toServerStatus(value: unknown): ServerStatus {
  const raw = fieldsOf(value, () => new InvalidAnswerError("server status"));
  const build = raw.build !== null && typeof raw.build === "object" ? fieldsOf(raw.build, () => new InvalidAnswerError("server status")) : {};
  if (typeof raw.ready !== "boolean") throw new InvalidAnswerError("server status");
  return {
    version: textOf(build.version), commit: textOf(build.commit), date: textOf(build.date), go: textOf(build.go),
    ready: boolOf(raw.ready), schemaVersion: numberOf(raw.schemaVersion), supportedSchemaVersion: numberOf(raw.supportedSchemaVersion),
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
