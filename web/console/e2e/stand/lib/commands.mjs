// The stand's commands: up, seed, status, down, creds. Side effects come in
// through `deps`, so the refusal rules can be tested without Docker.

import fs from "node:fs";
import path from "node:path";
import {
  REPO_ROOT, RefusalError, assertNoForeignDatabase, assertStateDirOutsideRepo, serverEnvironment, standNames,
} from "./config.mjs";
import { createApi, itemsOf, signIn } from "./api.mjs";
import { createDocker } from "./docker.mjs";
import { USERS } from "./plan.mjs";
import { seed } from "./seed.mjs";
import { StateDir, randomSecret, writePrivate } from "./state.mjs";

/**
 * @typedef {object} Deps
 * @property {import("./system.mjs").System} sys
 * @property {ReturnType<typeof import("./scrub.mjs").createOutput>} out
 * @property {Record<string, string | undefined>} env
 * @property {string} [repoRoot]
 * @property {string} [tmpdir]
 */

const DIST_INDEX = path.join("internal", "adapters", "webconsole", "dist", "index.html");

/**
 * @param {import("./config.mjs").StandArgs} args
 * @param {Deps} deps
 */
export async function runCommand(args, deps) {
  const names = standNames(args.name, { tmpdir: deps.tmpdir });
  assertStateDirOutsideRepo(names.stateDir, deps.repoRoot ?? REPO_ROOT);
  const stateDir = new StateDir(names.stateDir, deps.tmpdir);
  // Every secret the stand knows is registered before anything is printed.
  const secrets = stateDir.readSecrets();
  if (secrets) registerSecrets(deps.out.scrubber, secrets);
  switch (args.command) {
    case "up":
      return up(args, deps, names, stateDir);
    case "seed":
      return seedCommand(args, deps, stateDir);
    case "status":
      return args.json ? statusJSON(deps, args.name, names, stateDir) : status(deps, names, stateDir);
    case "down":
      return down(args, deps, names, stateDir);
    case "creds":
      return args.dir ? credsDir(deps, stateDir) : creds(/** @type {string} */ (args.login), deps, stateDir);
    default:
      throw new Error(`unknown command ${args.command}`);
  }
}

/**
 * @param {import("./scrub.mjs").Scrubber} scrubber
 * @param {import("./state.mjs").StandSecrets} secrets
 */
function registerSecrets(scrubber, secrets) {
  scrubber.add(secrets.pgPassword);
  scrubber.add(secrets.jwtSecret);
  for (const value of Object.values(secrets.passwords ?? {})) scrubber.add(value);
  for (const value of Object.values(secrets.machineTokens ?? {})) scrubber.add(value);
}

/**
 * The checks of `up` that need no Docker and no build: a foreign database
 * URL, a port in use, a missing console build, a missing image.
 * @param {import("./config.mjs").StandArgs} args
 * @param {Deps} deps
 * @param {{alreadyRunning: boolean}} context
 */
export async function preflightUp(args, deps, context) {
  assertNoForeignDatabase(deps.env);
  const repoRoot = deps.repoRoot ?? REPO_ROOT;
  if (!context.alreadyRunning && !(await deps.sys.portFree(args.port))) {
    throw new RefusalError(`port ${args.port} on 127.0.0.1 is in use; pick another with --port`);
  }
  const hasConsole = fs.existsSync(path.join(repoRoot, DIST_INDEX));
  if (!hasConsole && !args.placeholderOk) {
    throw new RefusalError(
      "no console build in internal/adapters/webconsole/dist (index.html is missing). " +
        "Build it with `npm run build` in web/console, or pass --placeholder-ok to start with the placeholder page",
    );
  }
  await createDocker(deps.sys).assertImage();
  return { hasConsole };
}

/**
 * @param {import("./config.mjs").StandArgs} args
 * @param {Deps} deps
 * @param {{container: string, stateDir: string}} names
 * @param {StateDir} stateDir
 */
async function up(args, deps, names, stateDir) {
  const { sys, out } = deps;
  const started = Date.now();
  const previous = stateDir.readState();
  const running = previous?.pid !== undefined && (await isStandServer(sys, previous.pid, previous.binary));
  if (running && previous) {
    out.info(`stand already up at ${previous.url} (pid ${previous.pid}); run down first to restart it`);
    if (args.accessTokenTtl && args.accessTokenTtl !== (previous.accessTokenTtl ?? 0)) {
      out.info(`--access-token-ttl ${args.accessTokenTtl} not applied: the running server keeps its lifetime until down and up`);
    }
    await applyRequireReason(deps, previous.url, stateDir.readSecrets()?.passwords?.alice, args.requireReason);
    printAccess(out, stateDir, previous.url);
    return;
  }
  const port = args.port;
  const { hasConsole } = await preflightUp(args, deps, { alreadyRunning: false });
  const docker = createDocker(sys);
  if (!stateDir.exists() && (await docker.state(names.container)) !== "missing") {
    throw new RefusalError(`container ${names.container} exists without a state directory; run down first`);
  }
  stateDir.ensure();
  /** @type {import("./state.mjs").StandSecrets} */
  const secrets = stateDir.readSecrets() ?? {
    pgPassword: randomSecret(24),
    jwtSecret: randomSecret(48),
    passwords: { alice: randomSecret(18) },
  };
  stateDir.writeSecrets(secrets);
  registerSecrets(out.scrubber, secrets);

  const binary = path.join(stateDir.dir, sys.platform === "win32" ? "brain-server.exe" : "brain-server");
  out.info(`building brain-server${hasConsole ? "" : " (no console build: placeholder page)"} ...`);
  const build = await sys.run("go", ["build", "-o", binary, "./cmd/brain-server"], {
    cwd: deps.repoRoot ?? REPO_ROOT,
    env: serverEnvironment(deps.env, {}),
  });
  if (build.code !== 0) throw new Error(`go build failed:\n${tail(build.stderr || build.stdout, 20)}`);

  const containerState = await docker.state(names.container);
  if (containerState === "missing") {
    writePrivate(stateDir.pgEnvPath, `POSTGRES_USER=brain\nPOSTGRES_DB=brain\nPOSTGRES_PASSWORD=${secrets.pgPassword}\n`);
    await docker.start(names.container, stateDir.pgEnvPath);
  } else if (containerState !== "running") {
    await docker.resume(names.container);
  }
  const pgPort = await docker.hostPort(names.container);
  await docker.waitReady(names.container);

  const url = `http://127.0.0.1:${port}`;
  const env = serverEnvironment(deps.env, {
    BRAIN_ADDR: `127.0.0.1:${port}`,
    // With --dev-port the browser talks to `vite dev`, which proxies to this server:
    // the public address (the Origin the cookie calls must carry) is the dev server.
    BRAIN_PUBLIC_URL: args.devPort ? `http://127.0.0.1:${args.devPort}` : url,
    BRAIN_CONSOLE_INSECURE_COOKIES: "1",
    BRAIN_JWT_SECRET: secrets.jwtSecret,
    BRAIN_BOOTSTRAP_ADMIN_LOGIN: "alice",
    BRAIN_BOOTSTRAP_ADMIN_PASSWORD: /** @type {string} */ (secrets.passwords.alice),
    BRAIN_DATABASE_URL: `postgres://brain:${secrets.pgPassword}@127.0.0.1:${pgPort}/brain?sslmode=disable`,
    BRAIN_DATABASE_BACKUP_CONFIRMED: "1",
    BRAIN_DATA_DIR: stateDir.dataDir,
    BRAIN_METRICS_ENABLED: "0",
    BRAIN_NO_UPDATE: "1",
    // Off by default: the seed signs in every user. --login-rate-limit turns it on.
    BRAIN_LOGIN_RATE_LIMIT: String(args.loginRateLimit),
    BRAIN_MAX_BODY_BYTES: String(4 * 1024 * 1024),
    // --access-token-ttl: the server's own knob, validated there too.
    ...(args.accessTokenTtl ? { BRAIN_ACCESS_TTL: `${args.accessTokenTtl}s` } : {}),
  });
  const pid = sys.spawnDetached(binary, { cwd: stateDir.dir, env, logFile: stateDir.logPath });
  stateDir.writeState({
    name: args.name, port, url, container: names.container, pgPort, binary, pid,
    anchor: previous?.anchor, startedAt: new Date().toISOString(), loginRateLimit: args.loginRateLimit,
    accessTokenTtl: args.accessTokenTtl,
  });
  await waitReady(sys, url, pid, stateDir);
  await applyRequireReason(deps, url, secrets.passwords.alice, args.requireReason);
  out.info(`stand up in ${((Date.now() - started) / 1000).toFixed(1)} s`);
  printAccess(out, stateDir, url);
}

/** The setting `up --require-reason` turns on and a plain `up` turns off. */
export const REQUIRE_REASON_SETTING = "access.require_reason";

/**
 * Sets access.require_reason as the bootstrap superadmin (alice).
 * @param {Deps} deps
 * @param {string} url
 * @param {string | undefined} password alice's password from the state directory
 * @param {boolean} on
 */
export async function applyRequireReason(deps, url, password, on) {
  const { sys, out } = deps;
  if (!password) throw new RefusalError("no password for alice in the state directory; run down and up again");
  const api = createApi(url, sys.fetch);
  const session = await signIn(api, "alice", password, sys.sleep);
  await api.request("PUT", `/v1/settings/${REQUIRE_REASON_SETTING}`, { token: session.accessToken, body: { value: on } });
  out.info(`${REQUIRE_REASON_SETTING}: ${on ? "on" : "off"}`);
}

/**
 * @param {import("./system.mjs").System} sys
 * @param {string} url
 * @param {number} pid
 * @param {StateDir} stateDir
 */
async function waitReady(sys, url, pid, stateDir) {
  const deadline = Date.now() + 60_000;
  while (Date.now() < deadline) {
    if (!sys.alive(pid)) break;
    try {
      const response = await sys.fetch(`${url}/ready`);
      if (response.ok) return;
    } catch {
      // not listening yet
    }
    await sys.sleep(300);
  }
  const log = fs.existsSync(stateDir.logPath) ? fs.readFileSync(stateDir.logPath, "utf8") : "";
  throw new Error(`the server did not become ready; last log lines:\n${tail(log, 20)}`);
}

/**
 * @param {ReturnType<typeof import("./scrub.mjs").createOutput>} out
 * @param {StateDir} stateDir
 * @param {string} url
 */
function printAccess(out, stateDir, url) {
  out.info(`url:         ${url}`);
  out.info(`credentials: ${stateDir.credsDir}${path.sep}<login>.txt (one password per file)`);
  for (const user of USERS) out.info(`  ${user.login.padEnd(6)} ${user.role}${user.bootstrap ? " (bootstrap admin)" : ""}`);
  const seeded = Object.keys(stateDir.readSecrets()?.passwords ?? {}).length >= USERS.length;
  if (!seeded) out.info("passwords of users other than alice exist after the first seed");
}

/**
 * Whether pid is alive and runs the stand's own binary.
 * @param {import("./system.mjs").System} sys
 * @param {number} pid
 * @param {string} binary
 */
export async function isStandServer(sys, pid, binary) {
  if (!sys.alive(pid)) return false;
  const actual = await sys.processPath(pid);
  return samePath(actual, binary, sys.platform);
}

/**
 * @param {string} a
 * @param {string} b
 * @param {NodeJS.Platform} platform
 */
export function samePath(a, b, platform) {
  if (!a || !b) return false;
  const norm = (/** @type {string} */ p) => {
    const resolved = path.resolve(p);
    return platform === "win32" ? resolved.toLowerCase() : resolved;
  };
  return norm(a) === norm(b);
}

/**
 * @param {import("./config.mjs").StandArgs} args
 * @param {Deps} deps
 * @param {StateDir} stateDir
 */
async function seedCommand(args, deps, stateDir) {
  const { sys, out } = deps;
  const state = stateDir.readState();
  const secrets = stateDir.readSecrets();
  if (!state || !secrets || state.pid === undefined || !(await isStandServer(sys, state.pid, state.binary))) {
    throw new RefusalError("the stand is not up; run up first");
  }
  const anchor = state.anchor ? new Date(state.anchor) : new Date(Math.floor(Date.now() / 60_000) * 60_000);
  if (!state.anchor) stateDir.writeState({ ...state, anchor: anchor.toISOString() });
  const api = createApi(state.url, sys.fetch);
  const started = Date.now();
  const result = await seed({
    api, stateDir, secrets, anchor, graphNodes: args.graphNodes,
    log: (line) => out.info(line),
    sleep: sys.sleep,
  });
  registerSecrets(out.scrubber, secrets);
  out.info(`seed done in ${((Date.now() - started) / 1000).toFixed(1)} s`);
  for (const line of result.skipped) out.info(`skipped: ${line}`);
  await printSummary(api, out, result.login, result.userIds);
}

/**
 * Counts per kind per user, read back from the API with each user's own token.
 * @param {ReturnType<typeof createApi>} api
 * @param {ReturnType<typeof import("./scrub.mjs").createOutput>} out
 * @param {(login: string) => Promise<string>} login
 * @param {Map<string, string>} userIds
 */
export async function printSummary(api, out, login, userIds) {
  const table = await summary(api, login, userIds);
  const kinds = Object.keys(table.rows[0]?.counts ?? {});
  out.info("");
  out.info(["user  ", ...kinds.map((k) => k.padStart(9))].join(" "));
  for (const row of table.rows) out.info([row.login.padEnd(6), ...kinds.map((k) => String(row.counts[k]).padStart(9))].join(" "));
  out.info(`graph fixture (project graph-fixture): ${table.graph.nodes} nodes, ${table.graph.edges} edges${table.graph.truncated ? " (truncated at the limit)" : ""}`);
  out.info(`audit: ${table.audit} rows besides ${table.signIns} sign-ins; access audit: ${table.accessAudit} rows`);
}

/**
 * @param {ReturnType<typeof createApi>} api
 * @param {(login: string) => Promise<string>} login
 * @param {Map<string, string>} userIds
 */
export async function summary(api, login, userIds) {
  const rows = [];
  for (const user of USERS) {
    const token = await login(user.login);
    const id = userIds.get(user.login);
    // scope=me holds only the caller's own items, so no admin read is audited.
    const own = (await api.request("GET", `/v1/graph?scope=me&kinds=${OWNED_KINDS.join(",")}&limit=5000`, { token })).data ?? {};
    /** @type {Record<string, number>} */
    const counts = Object.fromEntries(OWNED_KINDS.map((kind) => [kind, 0]));
    for (const node of own.nodes ?? []) if (node.kind in counts) counts[node.kind] = (counts[node.kind] ?? 0) + 1;
    let proposals = 0;
    let takeaways = 0;
    // The graph holds accepted takeaways only, so takeaways are listed with
    // createdBy=me: only the caller's own rows, never an audited admin read.
    // The client-side owner check stays as a second line.
    for (const project of itemsOf((await api.request("GET", "/v1/projects", { token })).data)) {
      proposals += (await api.list(`/v1/proposals?project=${project.id}`, token).catch(() => [])).length;
      const listed = await api.list(`/v1/takeaways?project=${project.id}&createdBy=me`, token).catch(() => []);
      takeaways += listed.filter((t) => (t.userId ?? t.createdBy) === id).length;
    }
    counts.takeaway = takeaways;
    counts.proposal = proposals;
    counts.machine = itemsOf((await api.request("GET", `/v1/machines?userId=${id}`, { token })).data).filter((m) => m.userId === id).length;
    counts.token = itemsOf((await api.request("GET", "/v1/tokens", { token })).data).filter((t) => !t.machineId && t.userId === id).length;
    rows.push({ login: user.login, counts });
  }
  const admin = await login("alice");
  // The fixture project holds no private data of other users: reading it is not audited.
  const graph = (await api.request("GET", "/v1/graph?scope=project:graph-fixture&limit=5000", { token: admin })).data ?? {};
  const counts = await auditCounts(api, admin);
  return {
    rows,
    graph: { nodes: graph.nodes?.length ?? 0, edges: graph.edges?.length ?? 0, truncated: graph.truncated === true },
    ...counts,
  };
}

const OWNED_KINDS = ["note", "decision", "attempt", "handoff", "session", "takeaway"];

/**
 * Row counts of the audit log (without sign-ins) and the access audit.
 * @param {ReturnType<typeof createApi>} api
 * @param {string} adminToken
 */
export async function auditCounts(api, adminToken) {
  const audit = await api.list("/v1/audit", adminToken, 100000);
  const accessAudit = await api.list("/v1/access-audit", adminToken, 100000);
  return {
    audit: audit.filter((row) => !String(row.action).startsWith("auth.login")).length,
    signIns: audit.length - audit.filter((row) => !String(row.action).startsWith("auth.login")).length,
    accessAudit: accessAudit.length,
  };
}

/**
 * @param {Deps} deps
 * @param {{container: string, stateDir: string}} names
 * @param {StateDir} stateDir
 */
async function status(deps, names, stateDir) {
  const { sys, out } = deps;
  const state = stateDir.readState();
  const container = await createDocker(sys).state(names.container);
  if (!state) {
    out.info(`no stand state at ${stateDir.dir}; container ${names.container}: ${container}`);
    return;
  }
  const alive = state.pid !== undefined && (await isStandServer(sys, state.pid, state.binary));
  out.info(`url:       ${state.url}`);
  out.info(`server:    pid ${state.pid ?? "-"} ${alive ? "alive" : "not running"}`);
  out.info(`container: ${names.container} ${container} (127.0.0.1:${state.pgPort})`);
  out.info(`state dir: ${stateDir.dir}`);
  out.info(`sign-in rate limit: ${state.loginRateLimit ? `${state.loginRateLimit} per minute` : "off"}`);
  if (!alive) return;
  const api = createApi(state.url, sys.fetch);
  const version = (await api.request("GET", "/version")).data ?? {};
  const ready = (await api.request("GET", "/ready", { accept: [503] })).data ?? {};
  out.info(`version:   ${version.version ?? "?"} (${version.commit ?? "?"}); ready: ${ready.status ?? "?"}; schema version: not exposed by the API`);
  const secrets = stateDir.readSecrets();
  if (!secrets) return;
  /** @type {Map<string, string>} */
  const tokens = new Map();
  /** @type {Map<string, string>} */
  const userIds = new Map();
  const login = async (/** @type {string} */ name) => {
    const cached = tokens.get(name);
    if (cached) return cached;
    const password = secrets.passwords[name];
    if (!password) throw new Error(`no password for ${name}; run seed first`);
    const data = await signIn(api, name, password, sys.sleep);
    tokens.set(name, data.accessToken);
    userIds.set(name, data.user.id);
    return /** @type {string} */ (data.accessToken);
  };
  if (Object.keys(secrets.passwords).length < USERS.length) {
    out.info("not seeded yet");
    return;
  }
  for (const user of USERS) await login(user.login);
  await printSummary(api, out, login, userIds);
}

/**
 * `status --json`: one JSON object on one line for scripts and the e2e
 * runner. up is true only when the recorded server runs the stand's binary
 * and answers /ready; version and commit come from /version (null when it
 * is not up); requireReason is read from the server as alice (null when it
 * cannot be read). name is the stand asked about (--name, "" for the
 * default), the one the container and state directory belong to, whether
 * or not a state file records it. Nothing secret is included.
 * @param {Deps} deps
 * @param {string} name
 * @param {{container: string, stateDir: string}} names
 * @param {StateDir} stateDir
 */
async function statusJSON(deps, name, names, stateDir) {
  const { sys, out } = deps;
  const state = stateDir.readState();
  const containerState = await createDocker(sys).state(names.container);
  const alive = state?.pid !== undefined && (await isStandServer(sys, state.pid, state.binary));
  /** @type {Record<string, unknown>} */
  const report = {
    name, up: false, url: state?.url ?? null, version: null, commit: null,
    pid: alive ? state?.pid ?? null : null, container: names.container, containerState, stateDir: stateDir.dir,
    loginRateLimit: state?.loginRateLimit ?? 0, accessTokenTtl: state?.accessTokenTtl ?? 0, requireReason: null,
  };
  if (alive && state) {
    const api = createApi(state.url, sys.fetch);
    const ready = await api.request("GET", "/ready", { accept: [503] }).catch(() => undefined);
    report.up = ready?.status === 200;
    const version = (await api.request("GET", "/version").catch(() => undefined))?.data ?? {};
    report.version = version.version ?? null;
    report.commit = version.commit ?? null;
    report.requireReason = await readRequireReason(api, sys, stateDir.readSecrets()?.passwords?.alice);
  }
  out.info(JSON.stringify(report));
}

/**
 * @param {ReturnType<typeof createApi>} api
 * @param {import("./system.mjs").System} sys
 * @param {string | undefined} password
 * @returns {Promise<boolean | null>}
 */
async function readRequireReason(api, sys, password) {
  if (!password) return null;
  try {
    const session = await signIn(api, "alice", password, sys.sleep);
    const setting = (await api.request("GET", `/v1/settings/${REQUIRE_REASON_SETTING}`, { token: session.accessToken })).data;
    return typeof setting?.value === "boolean" ? setting.value : null;
  } catch {
    return null;
  }
}

/**
 * @param {import("./config.mjs").StandArgs} args
 * @param {Deps} deps
 * @param {{container: string, stateDir: string}} names
 * @param {StateDir} stateDir
 */
async function down(args, deps, names, stateDir) {
  const { sys, out } = deps;
  const state = stateDir.readState();
  if (state?.pid !== undefined) {
    if (await isStandServer(sys, state.pid, state.binary)) {
      sys.kill(state.pid);
      const deadline = Date.now() + 15_000;
      while (sys.alive(state.pid) && Date.now() < deadline) await sys.sleep(200);
      out.info(sys.alive(state.pid) ? `server pid ${state.pid} still running` : `stopped server pid ${state.pid}`);
    } else if (sys.alive(state.pid)) {
      out.info(`pid ${state.pid} is not the stand's binary; left alone`);
    }
  }
  const removed = await createDocker(sys).remove(names.container);
  out.info(removed ? `removed container ${names.container}` : `no container ${names.container}`);
  if (args.keepData) {
    out.info(`kept ${stateDir.dir}`);
    return;
  }
  if (stateDir.exists()) {
    stateDir.remove();
    out.info(`removed ${stateDir.dir}`);
  }
}

/**
 * @param {string} login
 * @param {Deps} deps
 * @param {StateDir} stateDir
 */
async function creds(login, deps, stateDir) {
  if (!USERS.some((user) => user.login === login)) {
    throw new RefusalError(`unknown login ${login}; the stand has ${USERS.map((u) => u.login).join(", ")}`);
  }
  const file = stateDir.credsPath(login);
  if (!fs.existsSync(file)) throw new RefusalError(`no password for ${login} yet; run up${login === "alice" ? "" : " and seed"} first`);
  deps.out.info(file);
}

/**
 * `creds --dir`: the directory that holds one <login>.txt per user.
 * @param {Deps} deps
 * @param {StateDir} stateDir
 */
function credsDir(deps, stateDir) {
  if (!fs.existsSync(stateDir.credsDir)) throw new RefusalError("no credentials yet; run up first");
  deps.out.info(stateDir.credsDir);
}

/**
 * @param {string} text
 * @param {number} lines
 */
function tail(text, lines) {
  return text.trimEnd().split(/\r?\n/).slice(-lines).join("\n");
}
