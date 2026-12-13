// Arguments, paths and the refusal rules of the stand. Pure functions only;
// anything that touches the network, Docker or processes is injected.

import { parseArgs } from "node:util";
import path from "node:path";
import os from "node:os";
import { fileURLToPath } from "node:url";

export const DEFAULT_PORT = 18451;
export const CONTAINER_BASE = "brain-console-stand-pg";
export const STATE_BASE = "lv24-brain-console-stand";
export const POSTGRES_IMAGE = "postgres:16-alpine";
export const DEFAULT_GRAPH_NODES = 300;
export const MAX_GRAPH_NODES = 5000;
export const COMMANDS = ["up", "seed", "status", "down", "creds"];
/** The bounds of --access-token-ttl in seconds (the server's refresh lifetime is 30 days). */
export const MIN_ACCESS_TOKEN_TTL = 10;
export const MAX_ACCESS_TOKEN_TTL = 86400;

/** The repository root: web/console/e2e/stand/lib -> five levels up. */
export const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", "..", "..", "..");

export class UsageError extends Error {}
export class RefusalError extends Error {}

/**
 * @typedef {object} StandArgs
 * @property {string} command
 * @property {string} name suffix, "" for the default stand
 * @property {number} port
 * @property {boolean} placeholderOk
 * @property {boolean} keepData
 * @property {number} graphNodes
 * @property {number} loginRateLimit sign-ins per minute for up; 0 turns the limit off
 * @property {number} devPort up: the Vite dev server port the browser uses; 0 = the server itself
 * @property {number} accessTokenTtl up: access-token lifetime in seconds (BRAIN_ACCESS_TTL); 0 = the server default
 * @property {boolean} requireReason up: access.require_reason on (true) or off (false)
 * @property {boolean} json status: one JSON object instead of the text report
 * @property {boolean} dir creds: print the credentials directory instead of one user's file
 * @property {string} [login] the login of `creds`
 */

/**
 * @param {string[]} argv the arguments after the script
 * @returns {StandArgs}
 */
export function parseStandArgs(argv) {
  let parsed;
  try {
    parsed = parseArgs({
      args: argv,
      allowPositionals: true,
      strict: true,
      options: {
        name: { type: "string" },
        port: { type: "string" },
        "placeholder-ok": { type: "boolean" },
        "keep-data": { type: "boolean" },
        "graph-nodes": { type: "string" },
        "login-rate-limit": { type: "string" },
        "dev-port": { type: "string" },
        "access-token-ttl": { type: "string" },
        "require-reason": { type: "boolean" },
        json: { type: "boolean" },
        dir: { type: "boolean" },
        help: { type: "boolean", short: "h" },
      },
    });
  } catch (error) {
    throw new UsageError(/** @type {Error} */ (error).message);
  }
  const { values, positionals } = parsed;
  if (values.help || positionals.length === 0) throw new UsageError(usage());
  const [command, ...rest] = positionals;
  if (!COMMANDS.includes(/** @type {string} */ (command))) throw new UsageError(`unknown command "${command}"\n${usage()}`);
  const args = {
    command: /** @type {string} */ (command),
    name: parseName(values.name),
    port: parsePort(values.port),
    placeholderOk: values["placeholder-ok"] === true,
    keepData: values["keep-data"] === true,
    graphNodes: parseGraphNodes(values["graph-nodes"]),
    loginRateLimit: parseLoginRateLimit(values["login-rate-limit"]),
    devPort: parseDevPort(values["dev-port"]),
    accessTokenTtl: parseAccessTokenTtl(values["access-token-ttl"]),
    requireReason: values["require-reason"] === true,
    json: values.json === true,
    dir: values.dir === true,
  };
  onlyFor(command, "up", { "--access-token-ttl": values["access-token-ttl"] !== undefined, "--require-reason": args.requireReason });
  onlyFor(command, "status", { "--json": args.json });
  onlyFor(command, "creds", { "--dir": args.dir });
  if (command === "creds") {
    if (args.dir) {
      if (rest.length > 0) throw new UsageError("creds --dir takes no login");
      return args;
    }
    if (rest.length !== 1) throw new UsageError("creds needs exactly one login, for example: creds carol");
    return { ...args, login: /** @type {string} */ (rest[0]) };
  }
  if (rest.length > 0) throw new UsageError(`unexpected argument "${rest[0]}"`);
  return args;
}

/** The only names a stand may have: they end up in a directory and a container name. */
export const NAME_PATTERN = /^[a-z0-9-]{1,20}$/;

/** @param {string | undefined} value */
export function parseName(value) {
  if (value === undefined) return "";
  if (!NAME_PATTERN.test(value)) {
    throw new UsageError("--name must be 1-20 characters of a-z, 0-9 and -");
  }
  return value;
}

/**
 * Refuses options given to a command that does not use them.
 * @param {string} command
 * @param {string} owner the command the options belong to
 * @param {Record<string, boolean>} given option -> present
 */
function onlyFor(command, owner, given) {
  if (command === owner) return;
  for (const [option, present] of Object.entries(given)) {
    if (present) throw new UsageError(`${option} applies to ${owner} only`);
  }
}

/** @param {string | undefined} value */
function parseAccessTokenTtl(value) {
  if (value === undefined) return 0;
  const seconds = Number(value);
  if (!/^\d+$/.test(value) || seconds < MIN_ACCESS_TOKEN_TTL || seconds > MAX_ACCESS_TOKEN_TTL) {
    throw new UsageError(`--access-token-ttl must be a number of seconds from ${MIN_ACCESS_TOKEN_TTL} to ${MAX_ACCESS_TOKEN_TTL}`);
  }
  return seconds;
}

/** @param {string | undefined} value */
function parseDevPort(value) {
  if (value === undefined) return 0;
  const port = Number(value);
  if (!/^\d+$/.test(value) || port < 1024 || port > 65535) throw new UsageError("--dev-port must be a port from 1024 to 65535");
  return port;
}

/** @param {string | undefined} value */
function parseLoginRateLimit(value) {
  if (value === undefined) return 0;
  const limit = Number(value);
  if (!/^\d+$/.test(value) || limit < 1 || limit > 10000) throw new UsageError("--login-rate-limit must be a number from 1 to 10000");
  return limit;
}

/** @param {string | undefined} value */
function parsePort(value) {
  if (value === undefined) return DEFAULT_PORT;
  const port = Number(value);
  if (!/^\d+$/.test(value) || port < 1024 || port > 65535) throw new UsageError("--port must be a number from 1024 to 65535");
  return port;
}

/** @param {string | undefined} value */
function parseGraphNodes(value) {
  if (value === undefined) return DEFAULT_GRAPH_NODES;
  const nodes = Number(value);
  if (!/^\d+$/.test(value) || nodes < 50 || nodes > MAX_GRAPH_NODES) {
    throw new UsageError(`--graph-nodes must be a number from 50 to ${MAX_GRAPH_NODES}`);
  }
  return nodes;
}

export function usage() {
  return [
    "usage: node web/console/e2e/stand/stand.mjs <command> [options]",
    "",
    "commands:",
    "  up             build the server, start Postgres and the server on 127.0.0.1",
    "  seed           write the synthetic data set through the API (idempotent)",
    "  status         what is running and how much data it holds",
    "  down           stop the server, remove the container and the state directory",
    "  creds <login>  print the path of the file that holds that user's password",
    "  creds --dir    print the credentials directory",
    "",
    "options:",
    `  --name <suffix>     a second stand with its own state, container and port`,
    `  --port <port>       server port for up (default ${DEFAULT_PORT})`,
    "  --placeholder-ok    up: start without a console build (placeholder page)",
    "  --login-rate-limit <n>  up: sign-ins per minute per address and per account (default: off)",
    "  --dev-port <port>   up: the browser opens the console through `vite dev` on this port (sets the public address)",
    `  --access-token-ttl <s>  up: access-token lifetime in seconds, ${MIN_ACCESS_TOKEN_TTL} to ${MAX_ACCESS_TOKEN_TTL} (default: the server's 15 minutes)`,
    "  --require-reason    up: turn access.require_reason on (without it, up turns it off)",
    "  --json              status: one JSON object {up, url, version, ...}",
    `  --graph-nodes <n>   seed: graph size, ${DEFAULT_GRAPH_NODES} by default, up to ${MAX_GRAPH_NODES}`,
    "  --keep-data         down: stop the container and keep the state directory",
  ].join("\n");
}

/**
 * Names of one stand.
 * @param {string} name
 * @param {{tmpdir?: string}} [env]
 */
export function standNames(name, env = {}) {
  if (name !== "" && !NAME_PATTERN.test(name)) throw new UsageError(`invalid stand name "${name}"`);
  const suffix = name ? `-${name}` : "";
  const tmp = env.tmpdir ?? os.tmpdir();
  return {
    container: `${CONTAINER_BASE}${suffix}`,
    stateDir: path.join(tmp, `${STATE_BASE}${suffix}`),
  };
}

/**
 * Refuses a state directory inside the repository: it holds secrets and a
 * binary, and must never be committed or picked up by a build.
 * @param {string} stateDir
 * @param {string} [repoRoot]
 */
export function assertStateDirOutsideRepo(stateDir, repoRoot = REPO_ROOT) {
  const relative = path.relative(path.resolve(repoRoot), path.resolve(stateDir));
  const inside = relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative));
  if (inside) {
    throw new RefusalError(
      `refusing a state directory inside the repository (${stateDir}); set TMPDIR/TEMP to a directory outside it`,
    );
  }
}

/**
 * The stand always uses its own container: a database URL in the
 * environment is refused, never used.
 * @param {Record<string, string | undefined>} env
 */
export function assertNoForeignDatabase(env) {
  for (const key of ["BRAIN_DATABASE_URL", "DATABASE_URL"]) {
    if ((env[key] ?? "").trim() !== "") {
      throw new RefusalError(
        `refusing to run with ${key} set in the environment: the stand always uses its own Postgres container; unset it`,
      );
    }
  }
}

/**
 * The child environment of the server: the caller's environment without any
 * BRAIN_* or DATABASE_URL value, plus the stand's own settings.
 * @param {Record<string, string | undefined>} parent
 * @param {Record<string, string>} own
 */
export function serverEnvironment(parent, own) {
  /** @type {Record<string, string>} */
  const env = {};
  for (const [key, value] of Object.entries(parent)) {
    if (value === undefined || key.startsWith("BRAIN_") || key === "DATABASE_URL") continue;
    env[key] = value;
  }
  return { ...env, ...own };
}
