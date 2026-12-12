import { makeAutoObservable, runInAction } from "mobx";
import { expectBody, needsAccessReason, type ApiClient, type components } from "@/shared/api";
import { InvalidAnswerError, ResourceStore, boolOf, fieldsOf, itemsOf, numberOf, textOf, timeOf, toLoadError, type Unchecked } from "@/shared/lib";
import { accessReasonHeaders, isSafeSegment } from "@/entities/record";
import { listUsers, userLabel, type User } from "@/entities/user";

type RawHealth = Unchecked<components["schemas"]["HookHealth"]>;

export interface HarnessReport {
  harness: string;
  lastEventAt: string;
  sessions: number;
}

/** Capture health of one enrolled machine, from the work-session reports its client uploaded. */
export interface MachineHealth {
  machineId: string;
  userId: string;
  name: string;
  status: string;
  engineVersion: string;
  lastSeen: string;
  /** The newest session report in the last 30 days; "" when none. */
  lastEventAt: string;
  /** Active, but no report within `staleAfter`. */
  stale: boolean;
  harnesses: readonly HarnessReport[];
}

export function toMachineHealth(value: unknown): MachineHealth {
  const raw: Partial<RawHealth> = fieldsOf(value, () => new InvalidAnswerError("hook health"));
  const machineId = textOf(raw.machineId);
  if (!machineId) throw new InvalidAnswerError("hook health");
  const harnesses = Array.isArray(raw.harnesses) ? raw.harnesses.flatMap((item: unknown) => {
    if (item === null || typeof item !== "object") return [];
    const report = fieldsOf(item, () => new InvalidAnswerError("hook health harness"));
    return [{ harness: textOf(report.harness), lastEventAt: timeOf(report.lastEventAt), sessions: numberOf(report.sessions) }];
  }) : [];
  return {
    machineId, userId: textOf(raw.userId), name: textOf(raw.name), status: textOf(raw.status), engineVersion: textOf(raw.engineVersion),
    lastSeen: timeOf(raw.lastSeen), lastEventAt: timeOf(raw.lastEventAt), stale: boolOf(raw.stale), harnesses,
  };
}

export interface HookHealthAnswer {
  items: MachineHealth[];
  staleAfter: string;
  generatedAt: string;
  truncated: boolean;
  limitedToProjects: boolean;
}

/** The thresholds offered; the server takes any Go duration from 1m to 720h. */
export const STALE_AFTER_CHOICES = ["1h", "6h", "24h", "72h", "168h"] as const;
export type StaleAfter = (typeof STALE_AFTER_CHOICES)[number];
export const DEFAULT_STALE_AFTER: StaleAfter = "24h";
export const isStaleAfter = (value: unknown): value is StaleAfter => typeof value === "string" && (STALE_AFTER_CHOICES as readonly string[]).includes(value);

export interface CaptureFilters {
  staleAfter: StaleAfter;
  /** One user's machines; "" every user's. */
  userId: string;
}

export function captureFiltersFromQuery(params: URLSearchParams): CaptureFilters | null {
  const staleAfter = params.get("staleAfter");
  const userId = params.get("user");
  if (staleAfter !== null && !isStaleAfter(staleAfter)) return null;
  if (userId !== null && !isSafeSegment(userId)) return null;
  return { staleAfter: isStaleAfter(staleAfter) ? staleAfter : DEFAULT_STALE_AFTER, userId: userId ?? "" };
}

export function queryFromCaptureFilters(filters: CaptureFilters): Record<string, string> {
  return {
    ...(filters.staleAfter !== DEFAULT_STALE_AFTER ? { staleAfter: filters.staleAfter } : {}),
    ...(filters.userId ? { user: filters.userId } : {}),
  };
}

async function readHookHealth(api: ApiClient, filters: CaptureFilters, reason: string | undefined, signal: AbortSignal): Promise<HookHealthAnswer> {
  const body = await expectBody(api.GET("/v1/hooks/health", {
    params: { query: { staleAfter: filters.staleAfter, ...(filters.userId ? { userId: filters.userId } : {}) } },
    headers: accessReasonHeaders(reason),
    signal,
  }));
  const raw = fieldsOf(body, () => new InvalidAnswerError("hook health"));
  return {
    items: itemsOf(body, () => new InvalidAnswerError("hook health")).map(toMachineHealth),
    staleAfter: textOf(raw.staleAfter), generatedAt: timeOf(raw.generatedAt),
    truncated: boolOf(raw.truncated), limitedToProjects: boolOf(raw.limitedToProjects),
  };
}

/**
 * Capture health of the organisation's machines. Reading other users'
 * machines writes one row per user into their access logs, so nothing is
 * read until the admin asks (`show()`); the admin's own machines (`me`)
 * would not be audited, but the page is about everyone's.
 */
export class CaptureStore {
  filters: CaptureFilters;
  /** The admin asked for the answer: later filter changes read again. */
  shown = false;
  status: "idle" | "loading" | "ready" | "error" = "idle";
  answer: HookHealthAnswer | null = null;
  error: unknown = null;
  /** The server wants an access reason (access.require_reason). */
  reasonRequired = false;
  readonly users: ResourceStore<User[]>;
  readonly #api: ApiClient;
  #controller: AbortController | null = null;
  /** The typed reason and the read it was given for (same filters only, like the session pages' same-target rule). */
  #reason: { text: string; target: string } | null = null;

  constructor(api: ApiClient, filters: CaptureFilters) {
    this.#api = api;
    this.filters = filters;
    this.users = new ResourceStore((signal) => listUsers(api, signal));
    makeAutoObservable(this, { users: false }, { autoBind: true });
  }

  load(): Promise<void> {
    return this.users.load();
  }

  userName(id: string): string {
    const user = this.users.value?.find((item) => item.id === id);
    return user ? userLabel(user) : id;
  }

  get staleCount(): number {
    return this.answer?.items.filter((item) => item.stale).length ?? 0;
  }

  show(): Promise<void> {
    this.shown = true;
    return this.#read();
  }

  /** Reads again with the reason the admin typed; it covers this read (these filters) only. */
  showWithReason(reason: string): Promise<void> {
    this.#reason = { text: reason, target: this.#target };
    this.shown = true;
    return this.#read();
  }

  refresh(): Promise<void> {
    return this.shown ? this.#read() : Promise.resolve();
  }

  set(change: Partial<CaptureFilters>): Promise<void> {
    this.filters = { ...this.filters, ...change };
    return this.refresh();
  }

  syncFrom(filters: CaptureFilters): Promise<void> {
    if (filters.staleAfter === this.filters.staleAfter && filters.userId === this.filters.userId) return Promise.resolve();
    this.filters = filters;
    return this.refresh();
  }

  dismissReason() {
    this.reasonRequired = false;
  }

  dispose() {
    this.#controller?.abort();
    this.users.dispose();
  }

  get #target(): string {
    return `${this.filters.userId}|${this.filters.staleAfter}`;
  }

  async #read(): Promise<void> {
    this.#controller?.abort();
    const controller = new AbortController();
    this.#controller = controller;
    this.status = "loading";
    this.error = null;
    try {
      if (this.#reason && this.#reason.target !== this.#target) this.#reason = null;
      const answer = await readHookHealth(this.#api, this.filters, this.#reason?.text, controller.signal);
      runInAction(() => {
        this.answer = answer;
        this.status = "ready";
        this.reasonRequired = false;
      });
    } catch (error) {
      if (controller.signal.aborted) return;
      runInAction(() => {
        if (needsAccessReason(error)) {
          this.reasonRequired = true;
          this.status = this.answer ? "ready" : "idle";
          return;
        }
        this.error = toLoadError(error);
        this.status = "error";
      });
    }
  }
}
