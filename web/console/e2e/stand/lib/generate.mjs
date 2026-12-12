// Deterministic generators of the seed: a seeded PRNG, ids derived the way
// the server derives them, and synthetic text. The same seed always gives
// the same data, so a second seed run addresses the same records.

import { createHash } from "node:crypto";

export const SEED = 20261212;
const ULID_ALPHABET = "0123456789abcdefghjkmnpqrstvwxyz";

/**
 * mulberry32: a tiny seeded PRNG, enough for synthetic text.
 * @param {number} seed
 * @returns {() => number} values in [0, 1)
 */
export function prng(seed) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/**
 * @template T
 * @param {() => number} random
 * @param {readonly T[]} items
 * @returns {T}
 */
export function pick(random, items) {
  return /** @type {T} */ (items[Math.floor(random() * items.length)]);
}

/** @param {string} value */
export function sha256Hex(value) {
  return createHash("sha256").update(value).digest("hex");
}

/**
 * A lowercase ULID derived from a name: valid alphabet and length, stable.
 * @param {string} name
 */
export function stableULID(name) {
  const digest = createHash("sha256").update(name).digest();
  let out = "";
  for (let i = 0; i < 26; i++) {
    out += ULID_ALPHABET[(digest[i % digest.length] ?? 0) % 32];
  }
  // The first character of a ULID encodes at most 3 bits (timestamp).
  return `${ULID_ALPHABET[(digest[0] ?? 0) % 8]}${out.slice(1)}`;
}

/**
 * The server's Slugify for ASCII text (domain/slug.go).
 * @param {string} value
 */
export function slugify(value) {
  let out = "";
  let lastDash = true;
  for (const char of value.toLowerCase()) {
    if ((char >= "a" && char <= "z") || (char >= "0" && char <= "9")) {
      out += char;
      lastDash = false;
    } else if (!lastDash) {
      if (out.length >= 59) break;
      out += "-";
      lastDash = true;
    }
    if (out.length >= 60) break;
  }
  return out.replace(/^-+|-+$/g, "");
}

/** @param {Date} at */
export function utcDate(at) {
  return at.toISOString().slice(0, 10);
}

/**
 * tk-YYYY-MM-DD-<slug>-<ULID> (domain.NewRecordID).
 * @param {Date} createdAt
 * @param {string} title
 */
export function takeawayId(createdAt, title) {
  return `tk-${utcDate(createdAt)}-${slugify(title)}-${stableULID(`takeaway:${title}`)}`;
}

/**
 * ses-YYYY-MM-DD-<harness>-<key> (domain.NewSessionID).
 * @param {string} harness
 * @param {string} nativeId
 * @param {string} machineId
 * @param {Date} startedAt
 */
export function sessionId(harness, nativeId, machineId, startedAt) {
  const key = sha256Hex(`${harness}\x00${nativeId}\x00${machineId}`).slice(0, 16);
  return `ses-${utcDate(startedAt)}-${harness}-${key}`;
}

/**
 * proposal-<connection>-<12 hex> (domain.ProposalID).
 * @param {string} projectId
 * @param {string} connectionId
 * @param {string} externalId
 */
export function proposalId(projectId, connectionId, externalId) {
  return `proposal-${connectionId}-${sha256Hex(`${projectId}\x00${connectionId}\x00${externalId}`).slice(0, 12)}`;
}

const SUBJECTS = ["the build cache", "the release job", "the import step", "the search index", "the login flow",
  "the retry loop", "the schema check", "the export bundle", "the graph layout", "the session upload"];
const VERBS = ["slows down", "fails on", "skips", "duplicates", "times out on", "needs a lock for", "logs too much in"];
const OBJECTS = ["large inputs", "the first run", "an empty project", "a restart", "a renamed file", "parallel writers"];

/**
 * A synthetic sentence, deterministic for the PRNG state.
 * @param {() => number} random
 */
export function sentence(random) {
  return `${pick(random, SUBJECTS)} ${pick(random, VERBS)} ${pick(random, OBJECTS)}`;
}

/**
 * The note body for spec acceptance 7: raw HTML, a script, an onerror image,
 * a protocol-relative trick link and a 300 kB line of "[". It must render as
 * text.
 */
export function hostileMarkdown() {
  return [
    "# Hostile body (acceptance 7)",
    "",
    "<script>alert('stand-xss-script')</script>",
    "",
    '<img src="x" onerror="alert(\'stand-xss-img\')">',
    "",
    "[x](/..//evil.example.test)",
    "",
    '<a href="javascript:alert(1)">javascript link</a>',
    "",
    "[".repeat(300 * 1024),
    "",
  ].join("\n");
}

export const GRAPH_TAGS = Array.from({ length: 50 }, (_, i) => `topic-${String(i).padStart(2, "0")}`);
/** Nodes the graph fixture adds besides its notes: the tag nodes and the project node. */
export const GRAPH_EXTRA_NODES = GRAPH_TAGS.length + 1;

/**
 * The notes of the graph fixture: node count = notes + 50 tags + 1 project.
 * Every note has two tags; every third note relates to the one before it,
 * every fifteenth relation is pending. Index i's content does not depend on
 * the total, so a larger fixture extends a smaller one.
 * @param {number} nodes
 */
export function graphFixture(nodes) {
  const count = Math.max(0, nodes - GRAPH_EXTRA_NODES);
  return Array.from({ length: count }, (_, i) => {
    const random = prng(SEED + i);
    const first = pick(random, GRAPH_TAGS);
    let second = pick(random, GRAPH_TAGS);
    if (second === first) second = GRAPH_TAGS[(GRAPH_TAGS.indexOf(first) + 1) % GRAPH_TAGS.length] ?? first;
    return {
      index: i,
      key: `stand-graph-${i}`,
      title: `Graph note ${i}: ${sentence(random)}`,
      body: `Fixture note ${i}. ${sentence(random)}; ${sentence(random)}.`,
      tags: [first, second].sort(),
      relatesTo: i > 0 && i % 3 === 0 ? i - 1 : undefined,
      pending: i % 45 === 0,
    };
  });
}
