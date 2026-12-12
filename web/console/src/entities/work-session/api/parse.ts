import { InvalidAnswerError, fieldsOf, numberOf, textOf, timeOf, type Fields, type Unchecked } from "@/shared/lib";
import { SESSION_COUNTERS, SESSION_STATUSES, SESSION_VISIBILITIES } from "../model/types";
import type {
  ServerWorkSession, SessionCounters, SessionEvent, SessionRecordRef, SessionStatus, SessionVisibility, WorkSession,
} from "../model/types";

type RawSession = Unchecked<ServerWorkSession>;
type RawGit = Unchecked<NonNullable<ServerWorkSession["git"]>>;
type RawCounters = Unchecked<NonNullable<ServerWorkSession["counters"]>>;

const nested = <T>(value: unknown): Partial<T> => (value !== null && typeof value === "object" ? (value as Partial<T>) : {});

const object = (value: unknown, what: string): Fields => fieldsOf(value, () => new InvalidAnswerError(what));

export function isSessionStatus(value: unknown): value is SessionStatus {
  return typeof value === "string" && (SESSION_STATUSES as readonly string[]).includes(value);
}

export function isSessionVisibility(value: unknown): value is SessionVisibility {
  return typeof value === "string" && (SESSION_VISIBILITIES as readonly string[]).includes(value);
}

/**
 * A work session, read tolerantly at the boundary: a missing or mistyped
 * field reads as empty; only a missing id is refused. Field names come from
 * the generated schema type.
 */
export function toWorkSession(value: unknown): WorkSession {
  const raw: Partial<RawSession> = object(value, "work session");
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("work session");
  const git = nested<RawGit>(raw.git);
  const rawCounters = nested<RawCounters>(raw.counters);
  const counters = Object.fromEntries(SESSION_COUNTERS.map((name) => [name, numberOf(rawCounters[name])])) as unknown as SessionCounters;
  return {
    id,
    projectId: textOf(raw.projectId),
    harness: textOf(raw.harness),
    nativeId: textOf(raw.session),
    machine: textOf(raw.machine),
    machineId: textOf(raw.machineId),
    status: textOf(raw.status),
    startedAt: timeOf(raw.startedAt),
    endedAt: timeOf(raw.endedAt),
    endReason: textOf(raw.endReason),
    git: { branch: textOf(git.branch), headStart: textOf(git.headStart), headEnd: textOf(git.headEnd), commits: numberOf(git.commits) },
    counters,
    model: textOf(raw.model),
    capture: textOf(raw.capture),
    outcome: textOf(raw.outcome),
    outcomeNote: textOf(raw.outcomeNote),
    summary: textOf(raw.summary),
    harnessUser: textOf(raw.user),
    visibility: isSessionVisibility(raw.visibility) ? raw.visibility : "private",
    userId: textOf(raw.userId),
    updatedAt: timeOf(raw.updatedAt),
  };
}

const RESERVED = new Set(["seq", "t", "e"]);
const MAX_DETAILS = 12;

/** One event; every other scalar field becomes a detail (objects and lists are left out). */
export function toSessionEvent(value: unknown): SessionEvent {
  const raw = object(value, "session event");
  const seq = raw.seq;
  if (typeof seq !== "number" || !Number.isInteger(seq)) throw new InvalidAnswerError("session event");
  const details: Array<readonly [string, string | number | boolean]> = [];
  for (const [key, field] of Object.entries(raw)) {
    if (RESERVED.has(key) || details.length >= MAX_DETAILS) continue;
    if (typeof field === "string" || typeof field === "boolean" || (typeof field === "number" && Number.isFinite(field))) {
      details.push([key, field]);
    }
  }
  return { seq, at: timeOf(raw.t), kind: textOf(raw.e), details };
}

export function toSessionRecordRef(value: unknown): SessionRecordRef {
  const raw = object(value, "session record");
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("session record");
  return {
    kind: textOf(raw.kind), id, projectId: textOf(raw.projectId), title: textOf(raw.title),
    visibility: textOf(raw.visibility), createdBy: textOf(raw.createdBy),
  };
}
