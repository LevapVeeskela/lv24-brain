import { test } from "node:test";
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import {
  GRAPH_EXTRA_NODES, graphFixture, hostileMarkdown, prng, proposalId, sessionId, slugify, stableULID, takeawayId,
} from "./lib/generate.mjs";

test("the PRNG is deterministic per seed", () => {
  const a = prng(42);
  const b = prng(42);
  const c = prng(43);
  const seqA = Array.from({ length: 10 }, a);
  assert.deepEqual(seqA, Array.from({ length: 10 }, b));
  assert.notDeepEqual(seqA, Array.from({ length: 10 }, c));
  assert.ok(seqA.every((v) => v >= 0 && v < 1));
});

test("stable ULIDs are valid lowercase ULIDs", () => {
  const id = stableULID("machine:x");
  assert.match(id, /^[0-7][0-9a-hjkmnp-tv-z]{25}$/);
  assert.equal(id, stableULID("machine:x"));
  assert.notEqual(id, stableULID("machine:y"));
});

test("slugify matches the server's rules", () => {
  assert.equal(slugify("Warm the build cache, before the first job!"), "warm-the-build-cache-before-the-first-job");
  assert.ok(slugify("x".repeat(100)).length <= 60);
  assert.equal(slugify("  --A b--  "), "a-b");
});

test("ids follow the server's derivations", () => {
  const at = new Date("2026-12-10T08:00:00Z");
  assert.match(takeawayId(at, "Warm the cache"), /^tk-2026-12-10-warm-the-cache-[0-9a-z]{26}$/);
  const key = createHash("sha256").update("claude\x00native\x00machine").digest("hex").slice(0, 16);
  assert.equal(sessionId("claude", "native", "machine", at), `ses-2026-12-10-claude-${key}`);
  assert.match(sessionId("claude", "native", "machine", at), /^ses-2026-12-10-claude-[0-9a-f]{16}$/);
  assert.match(proposalId("apollo", "github", "pr-1"), /^proposal-github-[0-9a-f]{12}$/);
  assert.equal(proposalId("apollo", "github", "pr-1"), proposalId("apollo", "github", "pr-1"));
});

test("the graph fixture has the requested node count and is stable", () => {
  const small = graphFixture(300);
  assert.equal(small.length + GRAPH_EXTRA_NODES, 300);
  const large = graphFixture(5000);
  assert.equal(large.length + GRAPH_EXTRA_NODES, 5000);
  // A larger fixture extends a smaller one: the same note at the same index.
  assert.deepEqual(large.slice(0, small.length), small);
  assert.deepEqual(graphFixture(300), small);
  for (const note of large) {
    assert.equal(note.tags.length, 2);
    assert.notEqual(note.tags[0], note.tags[1]);
    if (note.relatesTo !== undefined) assert.ok(note.relatesTo < note.index);
  }
});

test("the 5,000-node fixture reaches 15,000 edges", () => {
  const notes = graphFixture(5000);
  const tagged = notes.length * 2;
  const inProject = notes.length;
  const links = notes.filter((n) => n.relatesTo !== undefined).length;
  assert.ok(tagged + inProject + links >= 15000, `${tagged + inProject + links} edges`);
});

test("the hostile body carries every payload", () => {
  const body = hostileMarkdown();
  assert.ok(body.includes("<script>"));
  assert.ok(body.includes("onerror="));
  assert.ok(body.includes("[x](/..//evil.example.test)"));
  assert.ok(body.includes("[".repeat(300 * 1024)));
  assert.ok(Buffer.byteLength(body) < 1024 * 1024, "fits the default body limit");
});
