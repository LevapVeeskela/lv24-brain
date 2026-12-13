import { randomBytes } from "node:crypto";
import { sessionId, stableULID } from "../../stand/lib/generate.mjs";
import { Api } from "../support/api";
import { unique } from "../support/env";

/**
 * A member created for one test, with one private note and one private work
 * session in the open project `apollo`. Each test reads its own subject, so
 * the access-audit rows a test counts are only the ones it caused, also when
 * `--repeat-each` runs copies of it at the same time.
 */
export interface Subject {
  login: string;
  /** Typed into the password field only; never logged or asserted on. */
  password: string;
  api: Api;
  userId: string;
  noteId: string;
  sessionId: string;
}

export async function createSubject(): Promise<Subject> {
  const alice = await Api.as("alice");
  const login = unique("subject").toLowerCase();
  const password = randomBytes(18).toString("base64url");
  await alice.ok("POST", "/v1/users", { login, displayName: "Audited subject", password, role: "member" });
  const api = await Api.signIn(login, password);
  const noteId = await api.createNote("apollo", unique("private-note"), "private");

  // A work session needs a machine-bound token, as a hook would send it.
  const machineId = stableULID(`machine:${login}`);
  const enrolled = await api.ok<{ token: string }>("POST", "/v1/machines", {
    id: machineId, name: "laptop-e2e", os: "linux", arch: "amd64", engineVersion: "0.34.0-e2e",
  });
  const machine = Api.bearer(enrolled.token, api.userId);
  const startedAt = new Date(Date.now() - 30 * 60_000);
  const native = `e2e-${login}`;
  const id = sessionId("claude", native, machineId, startedAt);
  await machine.ok("PUT", `/v1/sessions/${id}`, {
    id, projectId: "apollo", schemaVersion: 1, harness: "claude", session: native, machine: "laptop-e2e", machineId,
    status: "closed", startedAt: startedAt.toISOString(), endedAt: new Date(startedAt.getTime() + 10 * 60_000).toISOString(),
    endReason: "exit", git: { branch: "main" }, counters: { prompts: 1, toolCalls: 1, toolErrors: 0, filesTouched: 1 },
    capture: "metadata", updatedAt: new Date().toISOString(), visibility: "private",
  });
  return { login, password, api, userId: api.userId, noteId, sessionId: id };
}

interface AccessRow {
  entityKind?: string;
  entityId?: string;
  actorId?: string;
  reason?: string;
  action?: string;
  route?: string;
}

/** The subject's own view of who read their data (GET /v1/access-audit/mine). */
export async function readsOf(subject: Subject): Promise<AccessRow[]> {
  const page = await subject.api.ok<{ items: AccessRow[] }>("GET", "/v1/access-audit/mine?limit=200");
  return page.items;
}
