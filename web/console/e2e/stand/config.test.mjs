import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import {
  DEFAULT_GRAPH_NODES, DEFAULT_PORT, MAX_ACCESS_TOKEN_TTL, MIN_ACCESS_TOKEN_TTL, REPO_ROOT, RefusalError, UsageError, assertNoForeignDatabase,
  assertStateDirOutsideRepo, parseStandArgs, serverEnvironment, standNames,
} from "./lib/config.mjs";

test("parses a command with defaults", () => {
  const args = parseStandArgs(["up"]);
  assert.deepEqual(args, {
    command: "up", name: "", port: DEFAULT_PORT, placeholderOk: false, keepData: false, graphNodes: DEFAULT_GRAPH_NODES,
    loginRateLimit: 0,
    devPort: 0,
    accessTokenTtl: 0, requireReason: false, json: false, dir: false,
  });
});

test("up takes --access-token-ttl in seconds and --require-reason", () => {
  const args = parseStandArgs(["up", "--access-token-ttl", "30", "--require-reason"]);
  assert.equal(args.accessTokenTtl, 30);
  assert.equal(args.requireReason, true);
  assert.equal(parseStandArgs(["up", "--access-token-ttl", String(MAX_ACCESS_TOKEN_TTL)]).accessTokenTtl, MAX_ACCESS_TOKEN_TTL);
  for (const value of ["9", "86401", "1.5", "-10", "30s", ""]) {
    assert.throws(() => parseStandArgs(["up", "--access-token-ttl", value]), UsageError, value);
  }
  assert.equal(MIN_ACCESS_TOKEN_TTL, 10);
});

test("status --json and creds --dir", () => {
  assert.equal(parseStandArgs(["status", "--json"]).json, true);
  const dir = parseStandArgs(["creds", "--dir"]);
  assert.equal(dir.dir, true);
  assert.equal(dir.login, undefined);
  assert.throws(() => parseStandArgs(["creds", "--dir", "carol"]), UsageError);
});

test("the new options belong to their command only", () => {
  for (const argv of [
    ["seed", "--access-token-ttl", "30"], ["status", "--require-reason"], ["up", "--json"], ["seed", "--json"],
    ["status", "--dir"], ["up", "--dir"],
  ]) {
    assert.throws(() => parseStandArgs(argv), UsageError, argv.join(" "));
  }
});

test("parses every option", () => {
  const args = parseStandArgs(["seed", "--name", "two", "--port", "18461", "--graph-nodes", "5000", "--placeholder-ok", "--keep-data"]);
  assert.equal(args.name, "two");
  assert.equal(args.port, 18461);
  assert.equal(args.graphNodes, 5000);
  assert.equal(args.placeholderOk, true);
  assert.equal(args.keepData, true);
});

test("creds takes exactly one login", () => {
  assert.equal(parseStandArgs(["creds", "carol"]).login, "carol");
  assert.throws(() => parseStandArgs(["creds"]), UsageError);
  assert.throws(() => parseStandArgs(["creds", "a", "b"]), UsageError);
});

test("rejects unknown commands, options and bad values", () => {
  for (const argv of [
    [], ["start"], ["up", "--force"], ["up", "--port", "80"], ["up", "--port", "abc"], ["up", "--port", "70000"],
    ["seed", "--graph-nodes", "10"], ["seed", "--graph-nodes", "5001"], ["status", "extra"],
    ["up", "--login-rate-limit", "0"], ["up", "--login-rate-limit", "x"], ["up", "--login-rate-limit", "-1"],
  ]) {
    assert.throws(() => parseStandArgs(argv), UsageError, argv.join(" "));
  }
});

test("names a second stand by suffix", () => {
  const one = standNames("", { tmpdir: "/tmp" });
  const two = standNames("two", { tmpdir: "/tmp" });
  assert.equal(one.container, "brain-console-stand-pg");
  assert.equal(two.container, "brain-console-stand-pg-two");
  assert.equal(one.stateDir, path.join("/tmp", "lv24-brain-console-stand"));
  assert.equal(two.stateDir, path.join("/tmp", "lv24-brain-console-stand-two"));
});

test("refuses a state directory inside the repository", () => {
  assert.throws(() => assertStateDirOutsideRepo(path.join(REPO_ROOT, "tmp", "stand")), RefusalError);
  assert.throws(() => assertStateDirOutsideRepo(REPO_ROOT), RefusalError);
  assert.doesNotThrow(() => assertStateDirOutsideRepo(path.join(path.dirname(REPO_ROOT), "elsewhere")));
  assert.doesNotThrow(() => assertStateDirOutsideRepo(`${REPO_ROOT}-sibling`));
});

test("the repository root holds go.mod", async () => {
  const fs = await import("node:fs");
  assert.ok(fs.existsSync(path.join(REPO_ROOT, "go.mod")));
});

test("refuses a database URL from the environment", () => {
  assert.throws(() => assertNoForeignDatabase({ BRAIN_DATABASE_URL: "postgres://x" }), RefusalError);
  assert.throws(() => assertNoForeignDatabase({ DATABASE_URL: "postgres://x" }), RefusalError);
  assert.doesNotThrow(() => assertNoForeignDatabase({ BRAIN_DATABASE_URL: " ", PATH: "/bin" }));
});

test("the server environment drops inherited BRAIN_* and DATABASE_URL", () => {
  const env = serverEnvironment(
    { PATH: "/bin", BRAIN_TOKEN: "t", BRAIN_DATA_DIR: "/real", DATABASE_URL: "postgres://real", HOME: "/h" },
    { BRAIN_DATA_DIR: "/stand" },
  );
  assert.deepEqual(env, { PATH: "/bin", HOME: "/h", BRAIN_DATA_DIR: "/stand" });
});

test("--name accepts only [a-z0-9-]{1,20}", () => {
  for (const name of ["two", "a", "x-1", "0-9", "-", "a".repeat(20)]) assert.equal(parseStandArgs(["up", "--name", name]).name, name);
  for (const name of ["", "Bad", "a_b", "../x", "a/b", "a\\b", "a.b", "a b", "a".repeat(21), "\u00e4", "x\n"]) {
    assert.throws(() => parseStandArgs(["up", "--name", name]), UsageError, JSON.stringify(name));
  }
  assert.throws(() => standNames("../escape"), UsageError);
});

test("--login-rate-limit is off by default and takes a positive number", () => {
  assert.equal(parseStandArgs(["up"]).loginRateLimit, 0);
  assert.equal(parseStandArgs(["up", "--login-rate-limit", "5"]).loginRateLimit, 5);
  assert.equal(parseStandArgs(["up", "--dev-port", "5173"]).devPort, 5173);
  assert.throws(() => parseStandArgs(["up", "--dev-port", "80"]), UsageError);
  assert.throws(() => parseStandArgs(["up", "--dev-port", "x"]), UsageError);
});
