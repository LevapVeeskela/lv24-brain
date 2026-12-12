// The seed as data: who exists, what each user writes, and the small pure
// planning rules that make a second run idempotent. Times are offsets from
// the stand's anchor (state.json), fixed at the first seed run, so ids
// derived from a date stay the same on every later run.

import { hostileMarkdown, proposalId, sessionId, stableULID, takeawayId } from "./generate.mjs";

/** @typedef {"superadmin" | "admin" | "member" | "viewer"} Role */

/** @type {{login: string, role: Role, displayName: string, bootstrap?: boolean}[]} */
export const USERS = [
  { login: "alice", role: "superadmin", displayName: "Alice (stand)", bootstrap: true },
  { login: "bob", role: "admin", displayName: "Bob (stand)" },
  { login: "carol", role: "member", displayName: "Carol (stand)" },
  { login: "dave", role: "viewer", displayName: "Dave (stand)" },
  { login: "erin", role: "member", displayName: "Erin (stand)" },
];

export const PROJECTS = [
  { id: "apollo", name: "Apollo", kind: "app", restricted: false },
  { id: "borealis", name: "Borealis", kind: "service", restricted: false },
  { id: "cassini", name: "Cassini (restricted)", kind: "repository", restricted: true },
  { id: "graph-fixture", name: "Graph fixture", kind: "other", restricted: false },
];

/** Members of the restricted project; carol is deliberately not one. */
export const MEMBERS = [
  { project: "cassini", login: "erin", role: "maintainer" },
  { project: "cassini", login: "dave", role: "viewer" },
];

/**
 * @typedef {object} MachinePlan
 * @property {string} key
 * @property {string} owner
 * @property {string} name host name
 * @property {string} id ULID
 * @property {string} os
 * @property {string} arch
 * @property {string} engineVersion
 * @property {string} [revokedBy] login of the admin who revokes it
 */

/** @type {MachinePlan[]} */
export const MACHINES = [
  machine("carol-laptop-1", "carol", "laptop-1", "linux", "amd64"),
  machine("carol-desktop-1", "carol", "desktop-1", "windows", "amd64"),
  machine("erin-laptop-2", "erin", "laptop-2", "darwin", "arm64"),
  // Enrolled, never reports: stale on the capture health page.
  machine("erin-tablet-1", "erin", "tablet-1", "linux", "arm64"),
  { ...machine("bob-laptop-3", "bob", "laptop-3", "linux", "amd64"), revokedBy: "alice" },
];

/**
 * @param {string} key
 * @param {string} owner
 * @param {string} name
 * @param {string} os
 * @param {string} arch
 * @returns {MachinePlan}
 */
function machine(key, owner, name, os, arch) {
  return { key, owner, name, id: stableULID(`machine:${key}`), os, arch, engineVersion: "0.34.0-stand" };
}

/**
 * A time relative to the anchor.
 * @param {Date} anchor
 * @param {number} minutesAgo
 */
export function ago(anchor, minutesAgo) {
  return new Date(anchor.getTime() - minutesAgo * 60_000);
}

/**
 * @typedef {object} SessionPlan
 * @property {string} key
 * @property {string} owner
 * @property {string} machine machine plan key
 * @property {string} harness
 * @property {string} project
 * @property {"open" | "closed" | "abandoned"} status
 * @property {"success" | "partial" | "failed" | "abandoned"} [outcome]
 * @property {string} [outcomeNote]
 * @property {"private" | "project"} visibility
 * @property {number} startedMinutesAgo
 * @property {number} durationMinutes
 * @property {number} toolCalls
 * @property {boolean} [failingTool]
 */

/** @type {SessionPlan[]} */
export const SESSIONS = [
  { key: "carol-s1", owner: "carol", machine: "carol-laptop-1", harness: "claude", project: "apollo", status: "closed",
    outcome: "success", outcomeNote: "Cache warm-up merged", visibility: "project", startedMinutesAgo: 2 * 24 * 60, durationMinutes: 95, toolCalls: 6 },
  { key: "carol-s2", owner: "carol", machine: "carol-laptop-1", harness: "claude", project: "apollo", status: "closed",
    outcome: "failed", outcomeNote: "Tests kept timing out", visibility: "private", startedMinutesAgo: 26 * 60, durationMinutes: 40, toolCalls: 4, failingTool: true },
  { key: "carol-s3", owner: "carol", machine: "carol-desktop-1", harness: "codex", project: "borealis", status: "open",
    visibility: "project", startedMinutesAgo: 70, durationMinutes: 50, toolCalls: 3 },
  { key: "erin-s4", owner: "erin", machine: "erin-laptop-2", harness: "claude", project: "borealis", status: "closed",
    outcome: "partial", outcomeNote: "Half of the import step done", visibility: "private", startedMinutesAgo: 5 * 60, durationMinutes: 120, toolCalls: 5, failingTool: true },
  { key: "erin-s5", owner: "erin", machine: "erin-laptop-2", harness: "codex", project: "cassini", status: "abandoned",
    outcome: "abandoned", visibility: "project", startedMinutesAgo: 3 * 60, durationMinutes: 15, toolCalls: 1 },
];

/**
 * The session id and times of a plan entry.
 * @param {SessionPlan} plan
 * @param {Date} anchor
 */
export function sessionShape(plan, anchor) {
  const machinePlan = MACHINES.find((m) => m.key === plan.machine);
  if (!machinePlan) throw new Error(`unknown machine ${plan.machine}`);
  const startedAt = ago(anchor, plan.startedMinutesAgo);
  const endedAt = plan.status === "open" ? undefined : ago(anchor, plan.startedMinutesAgo - plan.durationMinutes);
  const nativeId = `stand-${plan.key}`;
  return { id: sessionId(plan.harness, nativeId, machinePlan.id, startedAt), nativeId, machine: machinePlan, startedAt, endedAt };
}

/**
 * The metadata-level events of a session (no prompt text, no tool targets).
 * @param {SessionPlan} plan
 * @param {Date} anchor
 */
export function sessionEvents(plan, anchor) {
  const { startedAt } = sessionShape(plan, anchor);
  const step = Math.max(1, Math.floor((plan.durationMinutes * 60_000) / (plan.toolCalls + 4)));
  /** @type {{seq: number, t: string, e: string, [key: string]: unknown}[]} */
  const events = [];
  let at = startedAt.getTime();
  const push = (/** @type {Record<string, unknown>} */ event) => {
    at += step;
    events.push({ seq: events.length + 1, t: new Date(at).toISOString(), ...event, e: /** @type {string} */ (event.e) });
  };
  push({ e: "start" });
  push({ e: "prompt", n: 1, chars: 180 + plan.toolCalls * 7 });
  const tools = ["Read", "Edit", "Bash", "Grep"];
  for (let i = 0; i < plan.toolCalls; i++) {
    const failing = plan.failingTool === true && i === plan.toolCalls - 1;
    push({ e: "tool", tool: tools[i % tools.length], ok: !failing, ms: 120 + i * 45 });
  }
  if (plan.status !== "open") {
    push({ e: "stop" });
    push({ e: "end" });
  }
  return events;
}

/**
 * @typedef {object} RecordPlan
 * @property {string} key idempotency key and handle for relations
 * @property {"note" | "decision" | "attempt" | "handoff"} kind
 * @property {string} owner
 * @property {string} project
 * @property {"private" | "project" | "org"} visibility
 * @property {Record<string, unknown>} body request body without visibility
 * @property {"private" | "project"} [shareTo] the owner shares it after create
 * @property {string} [session] session plan key for provenance
 */

/** @returns {RecordPlan[]} */
export function records() {
  return [
    note("apollo-cache", "carol", "apollo", "project", "Build cache warm-up",
      "Warm the build cache before the first job of the day.\n\n- saves about 4 minutes\n- needs the shared volume", ["build", "cache"], "carol-s1"),
    note("apollo-carol-private", "carol", "apollo", "private", "Carol's scratch notes", "Private scratch notes about flaky tests.", ["scratch"]),
    { ...note("apollo-carol-shared", "carol", "apollo", "private", "Carol's draft, shared later", "Drafted private, then shared to the project.", ["draft"]), shareTo: "project" },
    note("apollo-erin-private", "erin", "apollo", "private", "Erin's private notes on the import step",
      "Private: the import step re-reads the archive twice.", ["import"]),
    note("apollo-hostile", "alice", "apollo", "project", "Hostile markdown sample", hostileMarkdown(), ["security"]),
    decision("apollo-queue-shared", "erin", "apollo", "project", "Use one shared queue", "superseded",
      "A single queue for every tenant.", ["one queue per tenant"], ["noisy neighbours"]),
    decision("apollo-queue-tenant", "erin", "apollo", "project", "Use one queue per tenant", "accepted",
      "Tenants no longer block each other.", ["one shared queue"], ["more queues to watch"]),
    decision("apollo-release-day", "bob", "apollo", "org", "Release on Tuesdays", "accepted",
      "A fixed day keeps the release notes predictable.", ["release on demand"], ["a fix can wait up to a week"]),
    decision("apollo-proposed-cdn", "carol", "apollo", "project", "Move assets to a CDN", "proposed",
      "Faster first load for remote users.", ["keep serving assets from the app"], ["one more vendor"]),
    attempt("apollo-shards", "carol", "apollo", "project", "Parallel test shards",
      "Eight shards halve the test time.", "Shards fought over one database.", "The fixtures are not isolated."),
    attempt("apollo-erin-attempt", "erin", "apollo", "private", "Retry the import without a lock",
      "The lock is not needed.", "Two writers corrupted the index.", "The lock is needed."),
    handoff("apollo-handoff", "carol", "apollo", "project", "Cache work is merged; shards are blocked on fixtures.",
      "Isolate the fixtures, then retry the shards."),
    note("borealis-erin", "erin", "borealis", "project", "Borealis import step", "The import step reads 2 GB per run.", ["import"]),
    note("borealis-carol", "carol", "borealis", "project", "Borealis health checks", "Health checks run every 30 seconds.", ["ops"]),
    note("borealis-bob-org", "bob", "borealis", "org", "Organisation rule: logs stay 30 days", "Applies to every service.", ["policy"]),
    handoff("borealis-handoff", "erin", "borealis", "project", "Import step half done; the second pass is next.",
      "Finish the second pass of the import step."),
    note("cassini-checklist", "erin", "cassini", "project", "Cassini launch checklist", "Restricted project: only members see this.", ["launch"]),
    decision("cassini-region", "erin", "cassini", "project", "Run Cassini in one region", "accepted",
      "Latency is fine for every member team.", ["two regions"], ["no regional failover"]),
  ];
}

/**
 * @param {string} key
 * @param {string} owner
 * @param {string} project
 * @param {"private" | "project" | "org"} visibility
 * @param {string} title
 * @param {string} body
 * @param {string[]} tags
 * @param {string} [session]
 * @returns {RecordPlan}
 */
function note(key, owner, project, visibility, title, body, tags, session) {
  return { key, kind: "note", owner, project, visibility, body: { title, body, tags }, session };
}

/**
 * @param {string} key
 * @param {string} owner
 * @param {string} project
 * @param {"private" | "project" | "org"} visibility
 * @param {string} title
 * @param {string} status
 * @param {string} context
 * @param {string[]} alternatives
 * @param {string[]} consequences
 * @returns {RecordPlan}
 */
function decision(key, owner, project, visibility, title, status, context, alternatives, consequences) {
  return { key, kind: "decision", owner, project, visibility, body: { title, status, context, alternatives, consequences } };
}

/**
 * @param {string} key
 * @param {string} owner
 * @param {string} project
 * @param {"private" | "project" | "org"} visibility
 * @param {string} title
 * @param {string} hypothesis
 * @param {string} result
 * @param {string} reason
 * @returns {RecordPlan}
 */
function attempt(key, owner, project, visibility, title, hypothesis, result, reason) {
  return { key, kind: "attempt", owner, project, visibility, body: { title, hypothesis, result, reason } };
}

/**
 * @param {string} key
 * @param {string} owner
 * @param {string} project
 * @param {"private" | "project" | "org"} visibility
 * @param {string} summary
 * @param {string} nextAction
 * @returns {RecordPlan}
 */
function handoff(key, owner, project, visibility, summary, nextAction) {
  return { key, kind: "handoff", owner, project, visibility, body: { summary, nextAction, gitContext: "main @ 1a2b3c4" } };
}

/** Relations by source record key; the source's owner writes them. */
export const RELATIONS = [
  { source: "apollo-queue-tenant", target: "apollo-queue-shared", relation: "supersedes", status: "accepted" },
  { source: "apollo-cache", target: "apollo-queue-tenant", relation: "relates_to", status: "pending" },
  { source: "apollo-shards", target: "apollo-cache", relation: "depends_on", status: "accepted" },
  { source: "apollo-shards", target: "apollo-queue-shared", relation: "conflicts_with", status: "pending" },
  { source: "apollo-handoff", target: "apollo-shards", relation: "evidences", status: "accepted" },
];

/**
 * @typedef {object} TakeawayPlan
 * @property {string} key
 * @property {string} owner
 * @property {string} project
 * @property {"proposed" | "accepted" | "rejected" | "retired"} status
 * @property {"private" | "project" | "org"} visibility
 * @property {string} trigger
 * @property {string} recommendation
 * @property {"positive" | "negative"} polarity
 * @property {string} category
 * @property {string} [session] session plan key
 * @property {string} evidence record plan key cited as evidence
 * @property {{login: string, helpful: boolean}[]} feedback
 */

/** @type {TakeawayPlan[]} */
export const TAKEAWAYS = [
  { key: "tk-cache", owner: "carol", project: "apollo", status: "proposed", visibility: "project", polarity: "positive", category: "tooling",
    trigger: "When the first build of the day is slow", recommendation: "Warm the build cache before the first job", session: "carol-s1", evidence: "apollo-cache",
    feedback: [{ login: "erin", helpful: true }] },
  { key: "tk-fixtures", owner: "carol", project: "apollo", status: "accepted", visibility: "project", polarity: "negative", category: "verification",
    trigger: "When tests share one database", recommendation: "Isolate the fixtures before sharding the tests", session: "carol-s2", evidence: "apollo-shards",
    feedback: [{ login: "erin", helpful: true }, { login: "bob", helpful: false }] },
  { key: "tk-retry", owner: "carol", project: "apollo", status: "rejected", visibility: "private", polarity: "positive", category: "approach",
    trigger: "When an import fails once", recommendation: "Retry the import three times without a pause", evidence: "apollo-shards", feedback: [] },
  { key: "tk-lock", owner: "erin", project: "borealis", status: "retired", visibility: "project", polarity: "negative", category: "codebase",
    trigger: "When two writers touch the index", recommendation: "Take the index lock before any write", session: "erin-s4", evidence: "apollo-erin-attempt",
    feedback: [{ login: "carol", helpful: true }] },
  { key: "tk-region", owner: "erin", project: "borealis", status: "proposed", visibility: "private", polarity: "positive", category: "environment",
    trigger: "When latency matters for one team", recommendation: "Start with one region and measure", evidence: "borealis-erin", feedback: [] },
];

/**
 * The takeaway create body (domain.Takeaway). The id embeds the anchor date.
 * @param {TakeawayPlan} plan
 * @param {Date} anchor
 * @param {(key: string) => string | undefined} sessionIdOf
 * @param {(key: string) => {id: string, kind: string} | undefined} [recordOf]
 */
export function takeawayBody(plan, anchor, sessionIdOf, recordOf = () => undefined) {
  const cited = recordOf(plan.evidence);
  const session = plan.session ? sessionIdOf(plan.session) : undefined;
  const now = anchor.toISOString();
  return {
    id: takeawayId(anchor, plan.recommendation),
    projectId: plan.project,
    schemaVersion: 1,
    polarity: plan.polarity,
    category: plan.category,
    scope: "project",
    status: "proposed",
    trigger: plan.trigger,
    recommendation: plan.recommendation,
    confidence: 0.7,
    fingerprint: "",
    seen: session ? 1 : 0,
    helpful: { up: 0, down: 0 },
    origin: "human",
    ...(session ? { session, harness: SESSIONS.find((s) => s.key === plan.session)?.harness } : {}),
    evidence: [
      ...(session ? [{ kind: "session", id: session }] : []),
      ...(cited ? [{ kind: cited.kind, id: cited.id }] : []),
    ],
    createdAt: now,
    updatedAt: now,
    visibility: plan.visibility,
  };
}

/**
 * The status moves that take a takeaway from its current status to the
 * planned one, or [] when it is there already or cannot get there.
 * @param {string} current
 * @param {string} target
 * @returns {string[]}
 */
export function takeawayTransitions(current, target) {
  if (current === target) return [];
  /** @type {Record<string, string[]>} */
  const paths = {
    "proposed>accepted": ["accepted"],
    "proposed>rejected": ["rejected"],
    "proposed>retired": ["accepted", "retired"],
    "accepted>retired": ["retired"],
  };
  return paths[`${current}>${target}`] ?? [];
}

/**
 * @typedef {object} ProposalPlan
 * @property {string} key external id
 * @property {string} owner
 * @property {string} project
 * @property {"note" | "decision" | "attempt"} kind
 * @property {string} title
 * @property {string} body
 * @property {"pending" | "promoted" | "dismissed"} outcome
 * @property {string} [promoteTo] record plan key
 * @property {string} [reason]
 */

/** @type {ProposalPlan[]} */
export const PROPOSALS = [
  { key: "pr-1", owner: "carol", project: "apollo", kind: "note", title: "Document the cache volume", body: "The cache volume is shared by every job.", outcome: "pending" },
  { key: "pr-2", owner: "carol", project: "apollo", kind: "decision", title: "Pin the runner image", body: "Pin the runner image to a digest.", outcome: "pending" },
  { key: "pr-3", owner: "carol", project: "apollo", kind: "attempt", title: "Parallel test shards", body: "Eight shards fought over one database.", outcome: "promoted", promoteTo: "apollo-shards" },
  { key: "pr-4", owner: "carol", project: "apollo", kind: "note", title: "Move the logs to a second disk", body: "Not needed: logs stay small.", outcome: "dismissed", reason: "Logs stay small; not worth it" },
  { key: "pr-5", owner: "erin", project: "borealis", kind: "note", title: "Record the import step size", body: "The import step reads 2 GB per run.", outcome: "pending" },
];

export const PROPOSAL_CONNECTION = "github";

/** @param {ProposalPlan} plan */
export function proposalBody(plan) {
  return {
    schemaVersion: 1,
    projectId: plan.project,
    id: proposalId(plan.project, PROPOSAL_CONNECTION, plan.key),
    kind: plan.kind,
    rule: "stand-seed",
    confidence: 0.6,
    connectionId: PROPOSAL_CONNECTION,
    externalId: plan.key,
    title: plan.title,
    body: plan.body,
    payloadHash: "",
    status: "pending",
  };
}

/** API tokens by owner; `revoked` ones are created and then revoked. */
export const TOKENS = [
  { owner: "carol", name: "ci-reader", scopes: ["read"], expiresInDays: 30 },
  { owner: "carol", name: "old-script", scopes: ["read", "write"], expiresInDays: 90, revoked: true },
  { owner: "bob", name: "admin-automation", scopes: ["read", "write", "admin"], expiresInDays: 30 },
];

/** Settings the super-admin changes, so the audit log shows old and new values. */
export const SETTINGS = [
  { key: "retention.audit_days", value: 365 },
  // Needed for the dataset job; the datasets page shows the job.
  { key: "datasets.enabled", value: true },
];

/** Admin reads of another user's private data, with a reason. */
export const ADMIN_READS = [
  { reader: "bob", kind: "note", record: "apollo-erin-private", reason: "stand: support request 17" },
  { reader: "alice", kind: "attempt", record: "apollo-erin-attempt", reason: "stand: incident review 4" },
];

/** Admin list reads that return another user's private records, with a reason. */
export const ADMIN_LISTS = [{ reader: "bob", project: "apollo", kind: "note", reason: "stand: weekly project review" }];

/**
 * The items of `wanted` that `existing` does not have yet, by key.
 * @template T
 * @param {T[]} wanted
 * @param {Iterable<string>} existing
 * @param {(item: T) => string} keyOf
 * @returns {T[]}
 */
export function missing(wanted, existing, keyOf) {
  const have = new Set(existing);
  return wanted.filter((item) => !have.has(keyOf(item)));
}

/**
 * The Idempotency-Key of a seeded write.
 * @param {string} kind
 * @param {string} key
 */
export function idempotencyKey(kind, key) {
  return `stand-${kind}-${key}`.replace(/[^A-Za-z0-9._:-]/g, "-").slice(0, 128);
}
