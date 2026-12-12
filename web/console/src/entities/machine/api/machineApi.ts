import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidAnswerError, fieldsOf, itemsOf, numberOf, textOf, timeOf } from "@/shared/lib";

/** An enrolled machine (GET /v1/machines). */
export interface Machine {
  id: string;
  userId: string;
  name: string;
  os: string;
  arch: string;
  /** The engine version the machine reported when it enrolled (re-enrolment refreshes it). */
  engineVersion: string;
  /** active or revoked; another value shows as the server wrote it. */
  status: string;
  firstSeen: string;
  /** Set from requests with the machine's token, at most once a minute. */
  lastSeen: string;
  revision: number;
  revokedBy: string;
}

/** The longest machine name the server accepts (bytes of UTF-8). */
export const MAX_MACHINE_NAME_BYTES = 255;

export function toMachine(value: unknown): Machine {
  const raw = fieldsOf(value, () => new InvalidAnswerError("machine"));
  const id = textOf(raw.id);
  if (!id) throw new InvalidAnswerError("machine");
  return {
    id, userId: textOf(raw.userId), name: textOf(raw.name), os: textOf(raw.os), arch: textOf(raw.arch),
    engineVersion: textOf(raw.engineVersion), status: textOf(raw.status), firstSeen: timeOf(raw.firstSeen),
    lastSeen: timeOf(raw.lastSeen), revision: numberOf(raw.revision), revokedBy: textOf(raw.revokedBy),
  };
}

/** A member gets their own machines; an admin with `userId` one user's, without it every machine. */
export async function listMachines(
  api: ApiClient, page: { limit: number; offset: number; userId?: string }, signal?: AbortSignal,
): Promise<Machine[]> {
  const body = await expectBody(api.GET("/v1/machines", { params: { query: page }, signal }));
  return itemsOf(body, () => new InvalidAnswerError("machine list")).map(toMachine);
}

/** Renames; the revision makes a concurrent change a 409. */
export async function renameMachine(api: ApiClient, machine: Machine, name: string): Promise<Machine> {
  const body = await expectBody(api.PATCH("/v1/machines/{id}", {
    params: { path: { id: machine.id } }, body: { name, ...(machine.revision ? { revision: machine.revision } : {}) },
  }));
  return toMachine(body);
}

/** Revokes the machine and every token bound to it, in one transaction. */
export async function revokeMachine(api: ApiClient, machine: Machine): Promise<Machine> {
  const body = await expectBody(api.POST("/v1/machines/{id}/revoke", {
    params: { path: { id: machine.id }, query: machine.revision ? { revision: machine.revision } : {} },
  }));
  return toMachine(body);
}

/** The name to show: the machine's name, else its id. */
export const machineLabel = (machine: Pick<Machine, "id" | "name">): string => machine.name || machine.id;
