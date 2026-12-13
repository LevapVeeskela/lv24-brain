import { after, test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { RefusalError, parseStandArgs, standNames } from "./lib/config.mjs";
import { REQUIRE_REASON_SETTING, applyRequireReason, isStandServer, preflightUp, runCommand, samePath } from "./lib/commands.mjs";
import { parsePublishedPort } from "./lib/docker.mjs";
import { Scrubber, createOutput } from "./lib/scrub.mjs";
import { StateDir, assertRemovable } from "./lib/state.mjs";

const created = [];
after(() => {
  for (const dir of created) fs.rmSync(dir, { recursive: true, force: true });
});

/** @param {string} prefix */
function tempDir(prefix) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  created.push(dir);
  return dir;
}

/** A fake repository root, with or without a console build. */
function fakeRepo(withConsole) {
  const root = tempDir("stand-test-repo-");
  const dist = path.join(root, "internal", "adapters", "webconsole", "dist");
  fs.mkdirSync(dist, { recursive: true });
  if (withConsole) fs.writeFileSync(path.join(dist, "index.html"), "<!doctype html>");
  return root;
}

/** A fake system: every call is recorded, nothing touches Docker or the network. */
function fakeSystem({ portFree = true, image = true, alive = () => false, processPath = async () => "" } = {}) {
  const calls = [];
  return {
    calls,
    sys: {
      platform: process.platform,
      run: async (file, args) => {
        calls.push([file, ...args]);
        if (file === "docker" && args[0] === "image") return { code: image ? 0 : 1, stdout: "", stderr: "No such image" };
        if (file === "docker" && args[0] === "container") return { code: 1, stdout: "", stderr: "No such container" };
        return { code: 0, stdout: "", stderr: "" };
      },
      portFree: async () => portFree,
      spawnDetached: () => {
        throw new Error("must not spawn");
      },
      alive,
      processPath,
      kill: (pid) => calls.push(["kill", pid]),
      sleep: async () => {},
      fetch: async () => {
        throw new Error("no network in tests");
      },
    },
  };
}

function output() {
  const lines = [];
  return { out: createOutput(new Scrubber(), { out: (t) => lines.push(t), err: (t) => lines.push(t) }), lines };
}

const upArgs = (extra = []) => parseStandArgs(["up", ...extra]);

test("up refuses a database URL from the environment", async () => {
  const { sys } = fakeSystem();
  await assert.rejects(
    preflightUp(upArgs(), { sys, out: output().out, env: { BRAIN_DATABASE_URL: "postgres://real" }, repoRoot: fakeRepo(true) }, { alreadyRunning: false }),
    RefusalError,
  );
});

test("up refuses a port in use", async () => {
  const { sys } = fakeSystem({ portFree: false });
  await assert.rejects(
    preflightUp(upArgs(), { sys, out: output().out, env: {}, repoRoot: fakeRepo(true) }, { alreadyRunning: false }),
    /port 18451 .* in use/,
  );
});

test("up refuses without a console build unless --placeholder-ok", async () => {
  const { sys } = fakeSystem();
  const deps = { sys, out: output().out, env: {}, repoRoot: fakeRepo(false) };
  await assert.rejects(preflightUp(upArgs(), deps, { alreadyRunning: false }), /npm run build/);
  const result = await preflightUp(upArgs(["--placeholder-ok"]), deps, { alreadyRunning: false });
  assert.equal(result.hasConsole, false);
});

test("up refuses a missing image and never pulls", async () => {
  const { sys, calls } = fakeSystem({ image: false });
  await assert.rejects(
    preflightUp(upArgs(), { sys, out: output().out, env: {}, repoRoot: fakeRepo(true) }, { alreadyRunning: false }),
    /not available locally/,
  );
  assert.ok(!calls.some((call) => call.includes("pull") && call[1] === "pull"), "no docker pull");
});

test("every command refuses a state directory inside the repository", async () => {
  const { sys } = fakeSystem();
  const repoRoot = fakeRepo(true);
  await assert.rejects(
    runCommand(parseStandArgs(["status"]), { sys, out: output().out, env: {}, repoRoot, tmpdir: path.join(repoRoot, "tmp") }),
    /inside the repository/,
  );
});

test("down never kills a process that is not the stand's binary, and is safe twice", async () => {
  const tmpdir = tempDir("stand-test-tmp-");
  const stateDir = new StateDir(path.join(tmpdir, "lv24-brain-console-stand"));
  stateDir.ensure();
  stateDir.writeState({ name: "", port: 1, url: "http://127.0.0.1:1", container: "brain-console-stand-pg", pgPort: 2, binary: path.join(stateDir.dir, "brain-server"), pid: 4242 });
  const { sys, calls } = fakeSystem({ alive: () => true, processPath: async () => "/usr/bin/something-else" });
  const { out, lines } = output();
  const deps = { sys, out, env: {}, repoRoot: fakeRepo(true), tmpdir };
  await runCommand(parseStandArgs(["down"]), deps);
  assert.ok(!calls.some((call) => call[0] === "kill"), "no kill");
  assert.ok(lines.join("").includes("left alone"));
  assert.ok(!stateDir.exists());
  await runCommand(parseStandArgs(["down"]), deps);
  const removals = calls.filter((call) => call[0] === "docker" && call[1] === "rm");
  assert.equal(removals.length, 0, "container was already missing");
  assert.ok(calls.filter((c) => c[0] === "docker").every((c) => c.includes("brain-console-stand-pg") || c[1] === "image"), "exact name only");
});

test("isStandServer compares the process path with the recorded binary", async () => {
  const binary = path.join(os.tmpdir(), "x", "brain-server.exe");
  const { sys } = fakeSystem({ alive: () => true, processPath: async () => binary.toUpperCase() });
  assert.equal(await isStandServer(sys, 1, binary), process.platform === "win32");
  assert.equal(samePath("", binary, "linux"), false);
});

test("creds prints only the path of the user's file", async () => {
  const tmpdir = tempDir("stand-test-tmp-");
  const stateDir = new StateDir(path.join(tmpdir, "lv24-brain-console-stand"));
  stateDir.ensure();
  const password = "carol-password-value-123";
  stateDir.writeSecrets({ pgPassword: "pg-password-value", jwtSecret: "jwt-secret-value-xyz", passwords: { carol: password } });
  const { sys } = fakeSystem();
  const { out, lines } = output();
  await runCommand(parseStandArgs(["creds", "carol"]), { sys, out, env: {}, repoRoot: fakeRepo(true), tmpdir });
  assert.equal(lines.join("").trim(), stateDir.credsPath("carol"));
  assert.equal(fs.readFileSync(stateDir.credsPath("carol"), "utf8"), password);
  await assert.rejects(runCommand(parseStandArgs(["creds", "zed"]), { sys, out, env: {}, repoRoot: fakeRepo(true), tmpdir }), /unknown login/);
});

test("creds --dir prints the credentials directory, once it exists", async () => {
  const tmpdir = tempDir("stand-test-tmp-");
  const stateDir = new StateDir(path.join(tmpdir, "lv24-brain-console-stand"));
  const { sys } = fakeSystem();
  const { out, lines } = output();
  const deps = { sys, out, env: {}, repoRoot: fakeRepo(true), tmpdir };
  await assert.rejects(runCommand(parseStandArgs(["creds", "--dir"]), deps), /run up first/);
  stateDir.ensure();
  stateDir.writeSecrets({ pgPassword: "pg-password-value", jwtSecret: "jwt-secret-value-xyz", passwords: { alice: "alice-password-value-1" } });
  await runCommand(parseStandArgs(["creds", "--dir"]), deps);
  assert.equal(lines.join("").trim(), stateDir.credsDir);
});

test("status --json without a stand reports it is not up", async () => {
  const tmpdir = tempDir("stand-test-tmp-");
  const { sys } = fakeSystem();
  const { out, lines } = output();
  await runCommand(parseStandArgs(["status", "--json"]), { sys, out, env: {}, repoRoot: fakeRepo(true), tmpdir });
  const report = JSON.parse(lines.join(""));
  assert.equal(report.up, false);
  assert.equal(report.url, null);
  assert.equal(report.version, null);
  assert.equal(report.containerState, "missing");
});

/** A fake server: /ready, /version, sign-in and the require-reason setting. */
function fakeServer(password) {
  const requests = [];
  let requireReason = false;
  const fetch = async (url, init = {}) => {
    const { pathname } = new URL(url);
    const body = init.body ? JSON.parse(init.body) : undefined;
    requests.push({ method: init.method ?? "GET", pathname, body, auth: init.headers?.Authorization });
    const json = (status, data) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
    if (pathname === "/ready") return json(200, { status: "ready" });
    if (pathname === "/version") return json(200, { version: "0.34.0-test", commit: "abc1234" });
    if (pathname === "/v1/auth/login") {
      return body?.login === "alice" && body?.password === password ? json(200, { accessToken: "access-token-value-1", user: { id: "u1" } }) : json(401, { error: { code: "invalid_credentials" } });
    }
    if (pathname === `/v1/settings/${REQUIRE_REASON_SETTING}`) {
      if (init.method === "PUT") requireReason = body.value;
      return json(200, { key: REQUIRE_REASON_SETTING, value: requireReason, version: 1 });
    }
    return json(404, { error: { code: "not_found" } });
  };
  return { fetch, requests };
}

test("applyRequireReason sets the setting as alice, on and off", async () => {
  const password = "alice-password-value-1";
  const server = fakeServer(password);
  const { sys } = fakeSystem();
  const { out, lines } = output();
  const deps = { sys: { ...sys, fetch: server.fetch }, out, env: {} };
  await applyRequireReason(deps, "http://127.0.0.1:18451", password, true);
  await applyRequireReason(deps, "http://127.0.0.1:18451", password, false);
  const puts = server.requests.filter((r) => r.method === "PUT");
  assert.deepEqual(puts.map((r) => r.body), [{ value: true }, { value: false }]);
  assert.ok(puts.every((r) => r.auth === "Bearer access-token-value-1"));
  assert.match(lines.join("\n"), /access\.require_reason: on[\s\S]*access\.require_reason: off/);
  await assert.rejects(applyRequireReason(deps, "http://127.0.0.1:18451", undefined, true), RefusalError);
});

test("status --json reports a running stand without any secret", async () => {
  const tmpdir = tempDir("stand-test-tmp-");
  const stateDir = new StateDir(path.join(tmpdir, "lv24-brain-console-stand"));
  stateDir.ensure();
  const password = "alice-password-value-1";
  stateDir.writeSecrets({ pgPassword: "pg-password-value", jwtSecret: "jwt-secret-value-xyz", passwords: { alice: password } });
  const binary = path.join(stateDir.dir, "brain-server");
  stateDir.writeState({ name: "", port: 18451, url: "http://127.0.0.1:18451", container: "c", pgPort: 5555, binary, pid: 4242, accessTokenTtl: 30 });
  const server = fakeServer(password);
  const { sys } = fakeSystem({ alive: () => true, processPath: async () => binary });
  const scrubber = new Scrubber();
  const lines = [];
  const out = createOutput(scrubber, { out: (t) => lines.push(t), err: (t) => lines.push(t) });
  await runCommand(parseStandArgs(["status", "--json"]), { sys: { ...sys, fetch: server.fetch }, out, env: {}, repoRoot: fakeRepo(true), tmpdir });
  const text = lines.join("");
  const report = JSON.parse(text);
  assert.equal(report.up, true);
  assert.equal(report.url, "http://127.0.0.1:18451");
  assert.equal(report.version, "0.34.0-test");
  assert.equal(report.pid, 4242);
  assert.equal(report.accessTokenTtl, 30);
  assert.equal(report.requireReason, false);
  for (const secret of [password, "pg-password-value", "jwt-secret-value-xyz", "access-token-value-1"]) assert.ok(!text.includes(secret), secret);
});

test("status --json names the stand asked about, with or without a state file", async () => {
  const tmpdir = tempDir("stand-test-tmp-");
  const { sys } = fakeSystem();
  const run = async () => {
    const { out, lines } = output();
    await runCommand(parseStandArgs(["status", "--name", "two", "--json"]), { sys, out, env: {}, repoRoot: fakeRepo(true), tmpdir });
    return JSON.parse(lines.join(""));
  };
  // No state file yet.
  const missing = await run();
  assert.equal(missing.name, "two");
  assert.equal(missing.container, standNames("two", { tmpdir }).container);
  assert.equal(missing.stateDir, standNames("two", { tmpdir }).stateDir);
  // A state file that does not record the name (an older stand wrote it).
  const stateDir = new StateDir(standNames("two", { tmpdir }).stateDir);
  stateDir.ensure();
  stateDir.writeState({ port: 18452, url: "http://127.0.0.1:18452", container: "c", pgPort: 5556, binary: "b" });
  assert.equal((await run()).name, "two");
});

test("parses the published loopback port", () => {
  assert.equal(parsePublishedPort("127.0.0.1:49153\n"), 49153);
  assert.throws(() => parsePublishedPort("0.0.0.0:49153\n"), /127\.0\.0\.1/);
});

test("remove deletes only a stand directory directly under the temp directory", () => {
  const tmpRoot = tempDir("stand-test-tmp-");
  const good = new StateDir(path.join(tmpRoot, "lv24-brain-console-stand-two"), tmpRoot);
  good.ensure();
  good.remove();
  assert.ok(!good.exists());
  good.remove(); // already gone: no error

  const wrongName = path.join(tmpRoot, "something-else");
  fs.mkdirSync(wrongName);
  assert.throws(() => new StateDir(wrongName, tmpRoot).remove(), /refusing to delete/);
  assert.ok(fs.existsSync(wrongName));

  const nested = path.join(tmpRoot, "sub", "lv24-brain-console-stand");
  fs.mkdirSync(nested, { recursive: true });
  assert.throws(() => new StateDir(nested, tmpRoot).remove(), /refusing to delete/);
  assert.ok(fs.existsSync(nested));

  // A path that only looks right but resolves elsewhere through "..".
  const outside = tempDir("lv24-brain-console-stand-outside-");
  const tricky = path.join(tmpRoot, "..", path.basename(outside));
  assert.throws(() => assertRemovable(tricky, tmpRoot), /refusing to delete/);
  assert.ok(fs.existsSync(outside));
});
