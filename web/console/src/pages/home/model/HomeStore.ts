import { expectBody, expectData, SessionChangingError, type ApiClient, type components } from "@/shared/api";
import { ResourceStore } from "@/shared/lib";
import { InvalidRecordError, projectDirectory, listRecords, toItems, type KnowledgeRecord, type ProjectRef, type RecordKind } from "@/entities/record";

type WorkSession = components["schemas"]["WorkSession"];

/** Sessions in the "last sessions" block. */
export const LAST_SESSIONS = 5;
/** Projects whose last handoff the home page reads (one request each). */
export const MAX_HANDOFF_PROJECTS = 12;
/**
 * Every list the home page reads is limited to the viewer's own items
 * (createdBy=me), so an admin opening the overview reads nothing of another
 * user and writes no access-audit row.
 */
const MINE = "me";

/** GET /v1/stats/mine: counts of the viewer's own items, nothing of another user. */
export interface MyStats {
  records: Readonly<Record<RecordKind, number>>;
  recordsTotal: number;
  takeawaysProposed: number;
  /** Sessions started since `sessionsSince` (the server's 7-day window). */
  sessions: number;
  sessionsSince: string;
}

const count = (value: unknown): number => (typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : 0);

export function toMyStats(value: unknown): MyStats {
  if (value === null || typeof value !== "object") throw new InvalidRecordError("stats");
  const raw = value as Record<string, unknown>;
  const kinds = (raw.records !== null && typeof raw.records === "object" ? raw.records : {}) as Record<string, unknown>;
  const records = { note: count(kinds.notes), decision: count(kinds.decisions), attempt: count(kinds.attempts), handoff: count(kinds.handoffs) };
  return {
    records,
    recordsTotal: records.note + records.decision + records.attempt + records.handoff,
    takeawaysProposed: count(raw.takeawaysProposed),
    sessions: count(raw.sessions),
    sessionsSince: typeof raw.sessionsSince === "string" ? raw.sessionsSince : "",
  };
}

export interface MachineHealth {
  id: string;
  name: string;
  status: string;
  engineVersion: string;
  lastSeen: string;
  lastEventAt: string;
  stale: boolean;
  harnesses: readonly string[];
}

export interface CaptureHealth {
  machines: MachineHealth[];
  /** The server's staleness window, in hours (from `staleAfter`, a Go duration). */
  staleAfterHours: number | null;
}

export interface HandoffOverview {
  items: ProjectHandoff[];
  remaining: ProjectRef[];
  total: number | null;
}

export interface ProjectHandoff {
  projectId: string;
  projectName: string;
  /** The newest handoff, null when the project has none; `failed` when it could not be read. */
  handoff: KnowledgeRecord | null;
  failed: boolean;
}

const text = (value: unknown) => (typeof value === "string" ? value : "");

/** `"24h0m0s"` → 24; anything else → null. */
export function durationHours(value: unknown): number | null {
  const match = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+(?:\.\d+)?)s)?$/.exec(text(value));
  if (!match || !text(value)) return null;
  return Number(match[1] ?? 0) + Number(match[2] ?? 0) / 60 + Number(match[3] ?? 0) / 3600;
}

export function toCaptureHealth(value: unknown, userId: string): CaptureHealth {
  const raw = value !== null && typeof value === "object" ? value as Record<string, unknown> : {};
  const machines = toItems(value, "hook health").flatMap((item): MachineHealth[] => {
    if (item === null || typeof item !== "object") return [];
    const row = item as Record<string, unknown>;
    // An admin's answer covers every machine: the home page shows the viewer's own.
    if (text(row.userId) && text(row.userId) !== userId) return [];
    const harnesses = Array.isArray(row.harnesses)
      ? row.harnesses.map((entry) => text((entry as Record<string, unknown> | null)?.harness)).filter(Boolean)
      : [];
    return [{
      id: text(row.machineId), name: text(row.name) || text(row.machineId), status: text(row.status),
      engineVersion: text(row.engineVersion), lastSeen: text(row.lastSeen), lastEventAt: text(row.lastEventAt),
      stale: row.stale === true, harnesses,
    }];
  });
  return { machines, staleAfterHours: durationHours(raw.staleAfter) };
}

/**
 * "My brain": each block is its own resource with its own four states, so a
 * failing block never blanks the page. Loaded once on mount; no polling.
 */
export class HomeStore {
  /** The three counters: one exact server count of the viewer's own items (GET /v1/stats/mine). */
  readonly stats: ResourceStore<MyStats>;
  readonly lastSessions: ResourceStore<WorkSession[]>;
  readonly handoffs: ResourceStore<HandoffOverview>;
  readonly capture: ResourceStore<CaptureHealth>;

  constructor(api: ApiClient, userId: string) {
    this.stats = new ResourceStore(async (signal) => toMyStats(await expectBody(api.GET("/v1/stats/mine", { signal }))));
    this.lastSessions = new ResourceStore(async (signal) => {
      const data = await expectData(api.GET("/v1/sessions", { params: { query: { limit: LAST_SESSIONS, createdBy: MINE } }, signal }));
      return data.items ?? [];
    });
    this.handoffs = new ResourceStore(async (signal) => {
      const directory = await projectDirectory(api, signal);
      const projects = directory.items.slice(0, MAX_HANDOFF_PROJECTS);
      const results = await Promise.allSettled(projects.map((project) =>
        listRecords(api, { project: project.id, kind: "handoff", limit: 1, offset: 0, createdBy: MINE, signal })));
      const items = projects.map((project, index): ProjectHandoff => {
        const result = results[index];
        if (result?.status === "rejected" && result.reason instanceof SessionChangingError) throw result.reason;
        return result?.status === "fulfilled"
          ? { projectId: project.id, projectName: project.name, handoff: result.value[0] ?? null, failed: false }
          : { projectId: project.id, projectName: project.name, handoff: null, failed: true };
      });
      return { items, remaining: directory.items.slice(MAX_HANDOFF_PROJECTS), total: directory.total };
    });
    // userId keeps an admin to its own machines: without it the route answers every user's machines and audits the read.
    this.capture = new ResourceStore(async (signal) => toCaptureHealth(
      await expectBody(api.GET("/v1/hooks/health", { params: { query: { userId } }, signal })), userId));

  }

  get blocks(): ResourceStore<unknown>[] {
    return [this.stats, this.lastSessions, this.handoffs, this.capture];
  }

  /** Every block on its own: one failure does not stop the others. */
  load(): Promise<void> {
    return Promise.all(this.blocks.map((block) => block.load())).then(() => undefined);
  }

  dispose(): void {
    for (const block of this.blocks) block.dispose();
  }
}



