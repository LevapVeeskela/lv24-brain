// The state directory of a stand: outside the repository, mode 0700 where the
// platform supports it. state.json holds what is running (no secret);
// secrets.json and creds/<login>.txt hold the generated secrets (0600).

import fs from "node:fs";
import path from "node:path";
import os from "node:os";
import { randomBytes } from "node:crypto";
import { STATE_BASE } from "./config.mjs";

/**
 * @typedef {object} StandState
 * @property {string} name
 * @property {number} port
 * @property {string} url
 * @property {string} container
 * @property {number} pgPort
 * @property {string} binary
 * @property {number} [pid]
 * @property {string} [anchor] ISO time every seeded timestamp is relative to
 * @property {string} [startedAt]
 * @property {number} [loginRateLimit] 0 or absent: off
 * @property {number} [accessTokenTtl] seconds; 0 or absent: the server default
 */

/**
 * @typedef {object} StandSecrets
 * @property {string} pgPassword
 * @property {string} jwtSecret
 * @property {Record<string, string>} passwords login -> password
 * @property {Record<string, string>} [machineTokens] machine id -> token
 */

export class StateDir {
  /**
   * @param {string} dir
   * @param {string} [tmpRoot] the OS temp directory the state directory must sit directly under
   */
  constructor(dir, tmpRoot = os.tmpdir()) {
    this.dir = dir;
    this.tmpRoot = tmpRoot;
  }

  get statePath() {
    return path.join(this.dir, "state.json");
  }

  get secretsPath() {
    return path.join(this.dir, "secrets.json");
  }

  get credsDir() {
    return path.join(this.dir, "creds");
  }

  get logPath() {
    return path.join(this.dir, "server.log");
  }

  get dataDir() {
    return path.join(this.dir, "data");
  }

  get pgEnvPath() {
    return path.join(this.dir, "postgres.env");
  }

  /** @param {string} login */
  credsPath(login) {
    return path.join(this.credsDir, `${login}.txt`);
  }

  exists() {
    return fs.existsSync(this.dir);
  }

  ensure() {
    for (const dir of [this.dir, this.credsDir, this.dataDir]) {
      fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
      chmod(dir, 0o700);
    }
  }

  /** @returns {StandState | undefined} */
  readState() {
    return readJSON(this.statePath);
  }

  /** @param {StandState} state */
  writeState(state) {
    writePrivate(this.statePath, `${JSON.stringify(state, null, 2)}\n`);
  }

  /** @returns {StandSecrets | undefined} */
  readSecrets() {
    return readJSON(this.secretsPath);
  }

  /** @param {StandSecrets} secrets */
  writeSecrets(secrets) {
    writePrivate(this.secretsPath, `${JSON.stringify(secrets, null, 2)}\n`);
    for (const [login, password] of Object.entries(secrets.passwords)) {
      writePrivate(this.credsPath(login), password);
    }
  }

  /**
   * Removes the whole directory. Safe when it is already gone. Refuses any
   * directory whose real path is not directly under the temp directory or
   * whose name does not start with the stand's prefix.
   */
  remove() {
    if (!fs.existsSync(this.dir)) return;
    assertRemovable(this.dir, this.tmpRoot);
    fs.rmSync(this.dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
  }
}

/**
 * @param {string} dir
 * @param {string} tmpRoot
 */
export function assertRemovable(dir, tmpRoot) {
  const real = fs.realpathSync.native(dir);
  const parent = fs.realpathSync.native(tmpRoot);
  const same = (/** @type {string} */ a, /** @type {string} */ b) =>
    process.platform === "win32" ? a.toLowerCase() === b.toLowerCase() : a === b;
  if (!same(path.dirname(real), parent) || !path.basename(real).startsWith(STATE_BASE)) {
    throw new Error(`refusing to delete ${dir}: not a stand state directory directly under ${tmpRoot}`);
  }
}

/** A random secret: URL-safe, no characters a DSN or a shell would mangle. */
export function randomSecret(bytes = 24) {
  return randomBytes(bytes).toString("base64url");
}

/**
 * @template T
 * @param {string} file
 * @returns {T | undefined}
 */
function readJSON(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch (error) {
    if (/** @type {NodeJS.ErrnoException} */ (error).code === "ENOENT") return undefined;
    throw new Error(`cannot read ${path.basename(file)} in the state directory`);
  }
}

/**
 * @param {string} file
 * @param {string} content
 */
export function writePrivate(file, content) {
  fs.writeFileSync(file, content, { mode: 0o600 });
  chmod(file, 0o600);
}

/**
 * @param {string} target
 * @param {number} mode
 */
function chmod(target, mode) {
  if (process.platform === "win32") return; // Windows has no POSIX modes; the user profile's ACL applies.
  fs.chmodSync(target, mode);
}
