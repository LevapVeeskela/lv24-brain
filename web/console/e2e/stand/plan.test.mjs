import { test } from "node:test";
import assert from "node:assert/strict";
import {
  ADMIN_READS, MACHINES, PROPOSALS, RELATIONS, SESSIONS, TAKEAWAYS, USERS, idempotencyKey, missing, proposalBody,
  records, sessionEvents, sessionShape, takeawayBody, takeawayTransitions,
} from "./lib/plan.mjs";

const anchor = new Date("2026-12-12T09:00:00Z");

test("missing returns only what is not there yet", () => {
  const wanted = [{ id: "a" }, { id: "b" }, { id: "c" }];
  assert.deepEqual(missing(wanted, ["b"], (x) => x.id), [{ id: "a" }, { id: "c" }]);
  assert.deepEqual(missing(wanted, ["a", "b", "c"], (x) => x.id), []);
});

test("takeaway transitions reach every planned state and are empty once there", () => {
  assert.deepEqual(takeawayTransitions("proposed", "proposed"), []);
  assert.deepEqual(takeawayTransitions("proposed", "accepted"), ["accepted"]);
  assert.deepEqual(takeawayTransitions("proposed", "rejected"), ["rejected"]);
  assert.deepEqual(takeawayTransitions("proposed", "retired"), ["accepted", "retired"]);
  assert.deepEqual(takeawayTransitions("accepted", "retired"), ["retired"]);
  // No way back: a later run does nothing rather than fight the state.
  assert.deepEqual(takeawayTransitions("retired", "accepted"), []);
  assert.deepEqual(new Set(TAKEAWAYS.map((t) => t.status)), new Set(["proposed", "accepted", "rejected", "retired"]));
});

test("idempotency keys are stable and valid", () => {
  for (const plan of records()) {
    const key = idempotencyKey(plan.kind, plan.key);
    assert.match(key, /^[A-Za-z0-9._:-]{1,128}$/);
    assert.equal(key, idempotencyKey(plan.kind, plan.key));
  }
  const keys = records().map((r) => idempotencyKey(r.kind, r.key));
  assert.equal(new Set(keys).size, keys.length, "unique keys");
});

test("session ids and takeaway ids are stable for one anchor", () => {
  for (const plan of SESSIONS) assert.equal(sessionShape(plan, anchor).id, sessionShape(plan, new Date(anchor)).id);
  const ids = TAKEAWAYS.map((t) => takeawayBody(t, anchor, () => undefined).id);
  assert.equal(new Set(ids).size, ids.length);
});

test("sessions cover two users, three machines, two harnesses and several outcomes", () => {
  assert.equal(new Set(SESSIONS.map((s) => s.owner)).size, 2);
  assert.equal(new Set(SESSIONS.map((s) => s.machine)).size, 3);
  assert.equal(new Set(SESSIONS.map((s) => s.harness)).size, 2);
  assert.ok(new Set(SESSIONS.map((s) => s.outcome).filter(Boolean)).size >= 3);
  for (const plan of SESSIONS) {
    const events = sessionEvents(plan, anchor);
    assert.deepEqual(events.map((e) => e.seq), events.map((_, i) => i + 1));
    assert.ok(events.length <= 100);
    assert.ok(events.every((e) => e.text === undefined && e.target === undefined), "metadata level only");
    const shape = sessionShape(plan, anchor);
    assert.ok(events.every((e) => new Date(e.t) >= shape.startedAt));
    if (shape.endedAt) assert.ok(new Date(events.at(-1).t) <= shape.endedAt);
  }
});

test("the plan covers the pages' interesting states", () => {
  const kinds = new Set(records().map((r) => r.kind));
  assert.deepEqual(kinds, new Set(["note", "decision", "attempt", "handoff"]));
  assert.deepEqual(new Set(records().map((r) => r.visibility)), new Set(["private", "project", "org"]));
  assert.ok(records().some((r) => r.body.status === "superseded"));
  assert.ok(RELATIONS.some((r) => r.status === "pending"));
  assert.ok(RELATIONS.some((r) => r.relation === "supersedes"));
  assert.ok(MACHINES.some((m) => m.revokedBy));
  assert.deepEqual(new Set(PROPOSALS.map((p) => p.outcome)), new Set(["pending", "promoted", "dismissed"]));
  const keys = new Set(records().map((r) => r.key));
  for (const read of ADMIN_READS) assert.ok(keys.has(read.record));
  for (const relation of RELATIONS) assert.ok(keys.has(relation.source) && keys.has(relation.target));
  assert.ok(records().some((r) => r.owner === "erin" && r.visibility === "private" && r.project === "apollo"));
});

test("relation sources and targets share a project", () => {
  const byKey = new Map(records().map((r) => [r.key, r]));
  for (const relation of RELATIONS) assert.equal(byKey.get(relation.source)?.project, byKey.get(relation.target)?.project);
});

test("users are synthetic and alice is the bootstrap superadmin", () => {
  assert.deepEqual(USERS.map((u) => u.login), ["alice", "bob", "carol", "dave", "erin"]);
  assert.equal(USERS.find((u) => u.bootstrap)?.role, "superadmin");
});

test("proposal bodies carry the derived id", () => {
  for (const plan of PROPOSALS) {
    const body = proposalBody(plan);
    assert.match(body.id, /^proposal-github-[0-9a-f]{12}$/);
    assert.equal(body.status, "pending");
  }
});
