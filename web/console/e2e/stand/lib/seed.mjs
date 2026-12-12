// Applies the seed plan through the public API only, as each user with that
// user's own bearer token. Every step reads first and writes only what is
// missing, so a second run changes nothing (or tops up a larger graph).

import fs from "node:fs";
import path from "node:path";
import { ApiError, itemsOf, signIn } from "./api.mjs";
import { graphFixture } from "./generate.mjs";
import {
  ADMIN_LISTS, ADMIN_READS, MACHINES, MEMBERS, PROJECTS, PROPOSALS, RELATIONS, SESSIONS, SETTINGS, TAKEAWAYS, TOKENS, USERS,
  idempotencyKey, missing, proposalBody, records, sessionEvents, sessionShape, takeawayBody, takeawayTransitions,
} from "./plan.mjs";
import { randomSecret } from "./state.mjs";

/**
 * @typedef {object} SeedContext
 * @property {ReturnType<typeof import("./api.mjs").createApi>} api
 * @property {import("./state.mjs").StateDir} stateDir
 * @property {import("./state.mjs").StandSecrets} secrets
 * @property {Date} anchor
 * @property {number} graphNodes
 * @property {(line: string) => void} log
 * @property {(ms: number) => Promise<void>} sleep
 */

/** @param {SeedContext} ctx */
export async function seed(ctx) {
  const run = new SeedRun(ctx);
  return run.all();
}

class SeedRun {
  /** @param {SeedContext} ctx */
  constructor(ctx) {
    this.ctx = ctx;
    this.api = ctx.api;
    /** @type {Map<string, string>} login -> access token */
    this.tokens = new Map();
    /** @type {Map<string, string>} login -> user id */
    this.userIds = new Map();
    /** @type {Map<string, {id: string, kind: string, project: string, owner: string}>} */
    this.records = new Map();
    /** @type {Map<string, string>} session plan key -> id */
    this.sessionIds = new Map();
    /** @type {string[]} */
    this.skipped = [];
    /** @type {Record<string, number>} */
    this.timings = {};
  }

  async all() {
    await this.step("users", () => this.users());
    await this.step("projects", () => this.projects());
    await this.step("machines", () => this.machines());
    await this.step("sessions", () => this.sessions());
    await this.step("records", () => this.knowledge());
    await this.step("relations", () => this.relations());
    await this.step("takeaways", () => this.takeaways());
    await this.step("proposals", () => this.proposals());
    await this.step("tokens", () => this.apiTokens());
    await this.step("settings", () => this.settings());
    await this.step("dataset", () => this.dataset());
    await this.step("admin reads", () => this.adminReads());
    await this.step("export", () => this.exportBundle());
    await this.step("graph", () => this.graph());
    return { skipped: this.skipped, timings: this.timings, userIds: this.userIds, login: (/** @type {string} */ l) => this.login(l) };
  }

  /**
   * @param {string} name
   * @param {() => Promise<void>} fn
   */
  async step(name, fn) {
    const started = Date.now();
    await fn();
    this.timings[name] = Date.now() - started;
    this.ctx.log(`seeded ${name} (${((Date.now() - started) / 1000).toFixed(1)} s)`);
  }

  /** @param {string} login */
  async login(login) {
    const cached = this.tokens.get(login);
    if (cached) return cached;
    const password = this.ctx.secrets.passwords[login];
    if (!password) throw new Error(`no password for ${login} in the state directory`);
    const data = await signIn(this.api, login, password, this.ctx.sleep);
    this.tokens.set(login, data.accessToken);
    if (data.user?.id) this.userIds.set(login, data.user.id);
    return /** @type {string} */ (data.accessToken);
  }

  async users() {
    const admin = await this.login("alice");
    const existing = await this.api.list("/v1/users", admin);
    for (const user of existing) this.userIds.set(user.login, user.id);
    for (const user of missing(USERS.filter((u) => !u.bootstrap), existing.map((u) => u.login), (u) => u.login)) {
      const password = (this.ctx.secrets.passwords[user.login] ??= randomSecret(18));
      this.ctx.stateDir.writeSecrets(this.ctx.secrets);
      const { data } = await this.api.request("POST", "/v1/users", {
        token: admin, body: { login: user.login, displayName: user.displayName, password, role: user.role },
      });
      this.userIds.set(user.login, data.id);
    }
    for (const user of USERS) await this.login(user.login);
  }

  async projects() {
    const admin = await this.login("alice");
    const existing = itemsOf((await this.api.request("GET", "/v1/projects", { token: admin })).data);
    for (const project of missing(PROJECTS, existing.map((p) => p.id), (p) => p.id)) {
      await this.api.request("POST", "/v1/projects", { token: admin, body: { id: project.id, name: project.name, kind: project.kind } });
    }
    for (const member of MEMBERS) {
      const current = itemsOf((await this.api.request("GET", `/v1/projects/${member.project}/members`, { token: admin })).data);
      if (current.some((m) => m.login === member.login && m.role === member.role)) continue;
      await this.api.request("PUT", `/v1/projects/${member.project}/members/${member.login}`, { token: admin, body: { role: member.role } });
    }
    for (const project of PROJECTS.filter((p) => p.restricted)) {
      const current = (await this.api.request("GET", `/v1/projects/${project.id}`, { token: admin })).data;
      if (current?.restricted === true) continue;
      await this.api.request("PUT", `/v1/projects/${project.id}/access`, { token: admin, body: { restricted: true } });
    }
  }

  async machines() {
    const secrets = this.ctx.secrets;
    secrets.machineTokens ??= {};
    for (const plan of MACHINES) {
      const owner = await this.login(plan.owner);
      const mine = await this.api.list("/v1/machines", owner);
      const found = mine.find((m) => m.id === plan.id);
      const token = secrets.machineTokens[plan.id];
      const tokenWorks = token ? (await this.api.request("GET", "/v1/auth/me", { token, accept: [401, 403] })).status === 200 : false;
      if (!found || (found.status === "active" && !tokenWorks)) {
        const { data } = await this.api.request("POST", "/v1/machines", {
          token: owner, body: { id: plan.id, name: plan.name, os: plan.os, arch: plan.arch, engineVersion: plan.engineVersion },
        });
        secrets.machineTokens[plan.id] = data.token;
        this.ctx.stateDir.writeSecrets(secrets);
      }
      if (plan.revokedBy && (found?.status ?? "active") === "active") {
        const admin = await this.login(plan.revokedBy);
        await this.api.request("POST", `/v1/machines/${plan.id}/revoke`, { token: admin });
      }
    }
  }

  async sessions() {
    for (const plan of SESSIONS) {
      const shape = sessionShape(plan, this.ctx.anchor);
      this.sessionIds.set(plan.key, shape.id);
      const token = this.ctx.secrets.machineTokens?.[shape.machine.id];
      if (!token) throw new Error(`no machine token for ${shape.machine.name}`);
      const updatedAt = (shape.endedAt ?? new Date(shape.startedAt.getTime() + plan.durationMinutes * 60_000)).toISOString();
      await this.api.request("PUT", `/v1/sessions/${shape.id}`, {
        token,
        body: {
          id: shape.id, projectId: plan.project, schemaVersion: 1, harness: plan.harness, session: shape.nativeId,
          machine: shape.machine.name, machineId: shape.machine.id, status: plan.status,
          startedAt: shape.startedAt.toISOString(), ...(shape.endedAt ? { endedAt: shape.endedAt.toISOString() } : {}),
          ...(plan.status === "closed" ? { endReason: "exit" } : plan.status === "abandoned" ? { endReason: "idle" } : {}),
          git: { branch: "main" },
          counters: { prompts: 1, toolCalls: plan.toolCalls, toolErrors: plan.failingTool ? 1 : 0, filesTouched: Math.ceil(plan.toolCalls / 2) },
          model: plan.harness === "claude" ? "stand-model-a" : "stand-model-b",
          ...(plan.outcome ? { outcome: plan.outcome } : {}), ...(plan.outcomeNote ? { outcomeNote: plan.outcomeNote } : {}),
          capture: "metadata", updatedAt, visibility: plan.visibility,
        },
      });
      await this.api.request("POST", `/v1/sessions/${shape.id}/events`, {
        token, headers: { "Idempotency-Key": idempotencyKey("events", plan.key) }, body: { events: sessionEvents(plan, this.ctx.anchor) },
      });
    }
  }

  async knowledge() {
    for (const plan of records()) {
      const token = await this.login(plan.owner);
      const session = plan.session ? SESSIONS.find((s) => s.key === plan.session) : undefined;
      const provenance = session
        ? { provenance: { origin: "human", session: this.sessionIds.get(session.key), harness: session.harness } }
        : {};
      const { data } = await this.api.request("POST", `/v1/projects/${plan.project}/${plan.kind}s`, {
        token, headers: { "Idempotency-Key": idempotencyKey(plan.kind, plan.key) },
        body: { ...plan.body, ...provenance, visibility: plan.visibility },
      });
      this.records.set(plan.key, { id: data.id, kind: plan.kind, project: plan.project, owner: plan.owner });
      if (plan.shareTo) {
        const current = (await this.api.request("GET", `/v1/${plan.kind}s/${data.id}`, { token })).data;
        if (current.visibility !== plan.shareTo) {
          await this.api.request("POST", `/v1/records/${plan.kind}/${data.id}/share`, { token, body: { visibility: plan.shareTo } });
        }
      }
    }
  }

  async relations() {
    /** @type {Map<string, typeof RELATIONS>} */
    const bySource = new Map();
    for (const relation of RELATIONS) bySource.set(relation.source, [...(bySource.get(relation.source) ?? []), relation]);
    for (const [sourceKey, list] of bySource) {
      const source = this.record(sourceKey);
      const token = await this.login(source.owner);
      await this.api.request("POST", "/v1/relations", {
        token,
        body: {
          projectId: source.project, id: source.id,
          relations: list.map((r) => ({ target: this.record(r.target).id, relation: r.relation, status: r.status })),
        },
      });
    }
  }

  /** @param {string} key */
  record(key) {
    const record = this.records.get(key);
    if (!record) throw new Error(`record ${key} was not seeded`);
    return record;
  }

  async takeaways() {
    for (const plan of TAKEAWAYS) {
      const token = await this.login(plan.owner);
      const body = takeawayBody(plan, this.ctx.anchor, (key) => this.sessionIds.get(key), (key) => this.records.get(key));
      await this.api.request("POST", "/v1/takeaways", {
        token, headers: { "Idempotency-Key": idempotencyKey("takeaway", plan.key) }, body, accept: [409],
      });
      let current = (await this.api.request("GET", `/v1/takeaways/${body.id}`, { token })).data;
      for (const status of takeawayTransitions(current.status, plan.status)) {
        current = (await this.api.request("POST", `/v1/takeaways/${body.id}/status`, {
          token,
          body: { status, reviewer: "human", ...(status === "rejected" ? { reason: "Retrying blindly hides the cause" } : {}),
            ...(status === "retired" ? { reason: "The index lock is gone in the new store" } : {}) },
        })).data;
      }
      for (const vote of plan.feedback) {
        const voter = await this.login(vote.login);
        await this.api.request("POST", `/v1/takeaways/${body.id}/feedback`, { token: voter, body: { helpful: vote.helpful }, accept: [409] });
      }
    }
  }

  async proposals() {
    for (const plan of PROPOSALS) {
      const token = await this.login(plan.owner);
      const body = proposalBody(plan);
      const current = (await this.api.request("PUT", `/v1/proposals/${body.id}`, { token, body })).data;
      const status = current?.status ?? current?.proposal?.status;
      if (status !== "pending") continue;
      if (plan.outcome === "promoted" && plan.promoteTo) {
        await this.api.request("POST", `/v1/proposals/${body.id}/promote`, {
          token, body: { projectId: plan.project, recordId: this.record(plan.promoteTo).id },
        });
      } else if (plan.outcome === "dismissed") {
        await this.api.request("POST", `/v1/proposals/${body.id}/reject`, { token, body: { projectId: plan.project, reason: plan.reason } });
      }
    }
  }

  async apiTokens() {
    for (const plan of TOKENS) {
      const token = await this.login(plan.owner);
      const existing = itemsOf((await this.api.request("GET", "/v1/tokens", { token })).data)
        .filter((t) => t.name === plan.name && t.userId === this.userIds.get(plan.owner));
      let record = existing[0];
      if (!record) {
        // The raw token is shown once and discarded: nothing uses it.
        record = (await this.api.request("POST", "/v1/tokens", {
          token, body: { name: plan.name, scopes: plan.scopes, expiresInDays: plan.expiresInDays },
        })).data.apiToken;
      }
      if (plan.revoked && !record.revokedAt && !record.revoked) {
        await this.api.request("DELETE", `/v1/tokens/${record.id}`, { token, accept: [404] });
      }
    }
  }

  async settings() {
    const admin = await this.login("alice");
    for (const setting of SETTINGS) {
      const { data } = await this.api.request("GET", `/v1/settings/${setting.key}`, { token: admin });
      if (data?.value !== setting.value) {
        await this.api.request("PUT", `/v1/settings/${setting.key}`, { token: admin, body: { value: setting.value } });
      }
    }
  }

  async dataset() {
    const token = await this.login("carol");
    try {
      const consent = (await this.api.request("GET", "/v1/datasets/consent", { token })).data;
      if (consent?.consent !== "own") {
        await this.api.request("PUT", "/v1/datasets/consent", { token, body: { consent: "own" } });
      }
      const jobs = itemsOf((await this.api.request("GET", "/v1/datasets", { token })).data);
      if (jobs.length > 0) return;
      await this.api.request("POST", "/v1/datasets", { token, body: { scope: "me", recipe: "takeaways-sft", format: "chat", seed: 1 } });
    } catch (error) {
      if (!(error instanceof ApiError) || error.status >= 500 && error.status !== 503) throw error;
      this.skipped.push(`dataset job: ${error.message}`);
    }
  }

  async adminReads() {
    for (const read of ADMIN_READS) {
      const reader = await this.login(read.reader);
      const target = this.record(read.record);
      const readerId = this.userIds.get(read.reader);
      const rows = await this.api.list(`/v1/access-audit?actor=${readerId}`, reader);
      if (rows.some((row) => row.action === "read" && row.entityId === target.id)) continue;
      await this.api.request("GET", `/v1/${read.kind}s/${target.id}`, { token: reader, headers: { "X-Access-Reason": read.reason } });
    }
    // One admin list read of a project that holds another user's private
    // records: the list rows of /admin/access-audit. Written once.
    for (const read of ADMIN_LISTS) {
      const reader = await this.login(read.reader);
      const readerId = this.userIds.get(read.reader);
      const rows = await this.api.list(`/v1/access-audit?actor=${readerId}`, reader);
      if (rows.some((row) => row.action === "list" && row.reason === read.reason)) continue;
      await this.api.request("GET", `/v1/projects/${read.project}/${read.kind}s?limit=200`, {
        token: reader, headers: { "X-Access-Reason": read.reason },
      });
    }
  }

  async exportBundle() {
    const file = path.join(this.ctx.stateDir.dir, "exports", "carol-lvef.zip");
    if (fs.existsSync(file)) return;
    const token = await this.login("carol");
    const { bytes } = await this.api.request("POST", "/v1/export?scope=me&includeSessions=true", { token, raw: true });
    fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
    fs.writeFileSync(file, bytes ?? new Uint8Array(), { mode: 0o600 });
  }

  async graph() {
    const token = await this.login("alice");
    const notes = graphFixture(this.ctx.graphNodes);
    /** @type {string[]} */
    const ids = new Array(notes.length);
    await mapLimit(notes, 8, async (note) => {
      const { data } = await this.api.request("POST", "/v1/projects/graph-fixture/notes", {
        token, headers: { "Idempotency-Key": idempotencyKey("graph", String(note.index)) },
        body: { title: note.title, body: note.body, tags: note.tags, visibility: "project" },
      });
      ids[note.index] = data.id;
    });
    await mapLimit(notes.filter((n) => n.relatesTo !== undefined), 8, async (note) => {
      await this.api.request("POST", "/v1/relations", {
        token,
        body: {
          projectId: "graph-fixture", id: ids[note.index],
          relations: [{ target: ids[/** @type {number} */ (note.relatesTo)], relation: "relates_to", status: note.pending ? "pending" : "accepted" }],
        },
      });
    });
    this.timings.graphNotes = notes.length;
  }
}

/**
 * Runs fn over items with at most `limit` in flight.
 * @template T
 * @param {T[]} items
 * @param {number} limit
 * @param {(item: T) => Promise<void>} fn
 */
export async function mapLimit(items, limit, fn) {
  let next = 0;
  const workers = Array.from({ length: Math.min(limit, items.length) }, async () => {
    while (next < items.length) {
      const item = /** @type {T} */ (items[next++]);
      await fn(item);
    }
  });
  await Promise.all(workers);
}
