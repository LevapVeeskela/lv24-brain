#!/usr/bin/env node
// `npm run e2e`: build the console, start and seed two stands on free ports
// ("e2e" for the main suite, "e2e-strict" with 10-second access tokens and a
// reason required for admin reads), run the Playwright suite against the
// embedded production build, and always take both stands down. Location-independent: every path comes from this
// file's own location, so it works in any checkout or exported copy.
//
//   npm run e2e                         # the whole suite
//   npm run e2e -- --skip-build         # reuse the current console build
//   npm run e2e -- -- --grep graph      # everything after a second -- goes to Playwright
//
// See e2e/README.md "End-to-end suite".

import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import net from "node:net";
import path from "node:path";
import { fileURLToPath } from "node:url";

/**
 * The two stands. "e2e" runs every spec outside tests/strict. "e2e-strict"
 * runs tests/strict: its access tokens live 10 seconds (the stand's minimum;
 * only set at start) and `access.require_reason` is on. Keeping these on a
 * stand of their own means the main stand never runs with either, so a crash
 * cannot leave it in reason mode, and no other test's console errors depend on
 * a token expiring mid-test. The main stand's plain `up` turns the setting off.
 */
const STANDS = [
  { key: "main", name: "e2e", up: [], seed: ["--graph-nodes", "2000"], urlEnv: "E2E_BASE_URL", credsEnv: "E2E_CREDS_DIR" },
  { key: "strict", name: "e2e-strict", up: ["--access-token-ttl", "10", "--require-reason"], seed: ["--graph-nodes", "50"],
    urlEnv: "E2E_STRICT_URL", credsEnv: "E2E_STRICT_CREDS_DIR" },
];
const here = path.dirname(fileURLToPath(import.meta.url));
const consoleDir = path.resolve(here, "..", "..");
const repoRoot = path.resolve(consoleDir, "..", "..");
const standScript = path.join(consoleDir, "e2e", "stand", "stand.mjs");
const playwrightCli = path.join(consoleDir, "node_modules", "@playwright", "test", "cli.js");

/** @type {import("node:child_process").ChildProcess | null} */
let running = null;
/** Set by the first Ctrl+C or SIGTERM: the remaining steps are skipped, teardown still runs. */
let interrupted = false;
/** While the stand goes down, further signals are ignored (a second Ctrl+C must not kill `down`). */
let tearingDown = false;

/**
 * Playwright options that would put typed passwords or tokens on disk: traces
 * and videos record them, and any `--reporter` replaces the configured ones,
 * the redacting reporter included (playwright.config.ts).
 */
const UNSAFE_PLAYWRIGHT_ARGS = [/^--reporter(=|$)/, /^--trace(=|$)/, /^--video(=|$)/];

/**
 * Runs a process to completion with inherited output.
 * @param {string} command
 * @param {string[]} args
 * @param {{cwd?: string, env?: NodeJS.ProcessEnv, capture?: boolean}} [options]
 * @returns {Promise<{code: number, stdout: string, stderr: string}>}
 */
function run(command, args, options = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(command, args, {
      cwd: options.cwd ?? repoRoot,
      env: options.env ?? process.env,
      stdio: ["ignore", options.capture ? "pipe" : "inherit", "pipe"],
      windowsHide: true,
    });
    running = child;
    let stdout = "";
    let stderr = "";
    child.stdout?.on("data", (chunk) => {
      stdout += chunk;
      process.stdout.write(chunk);
    });
    child.stderr?.on("data", (chunk) => {
      stderr += chunk;
      process.stderr.write(chunk);
    });
    child.on("error", reject);
    child.on("close", (code, signal) => {
      running = null;
      resolve({ code: code ?? (signal ? 1 : 0), stdout, stderr });
    });
  });
}

/**
 * @param {string} name
 * @param {string[]} args
 */
const stand = (name, args, capture = false) => run(process.execPath, [standScript, ...args, "--name", name], { capture });

/**
 * `status --json` of a stand: the one JSON line the stand prints for scripts.
 * @param {string} name
 * @returns {Promise<{up: boolean, pid: number | null, url: string | null, containerState: string, stateDir: string, accessTokenTtl: number, requireReason: boolean | null}>}
 */
async function standStatus(name) {
  const status = await stand(name, ["status", "--json"], true);
  const line = status.stdout.trim().split(/\r?\n/).pop() ?? "";
  if (status.code !== 0) throw new Error(`status of the stand "${name}" failed`);
  return JSON.parse(line);
}

/**
 * `creds --dir`: the stand's credentials directory.
 * @param {string} name
 */
async function standCredsDir(name) {
  const creds = await stand(name, ["creds", "--dir"], true);
  const dir = creds.stdout.trim().split(/\r?\n/).pop() ?? "";
  if (creds.code !== 0 || !existsSync(dir)) throw new Error(`the stand "${name}" did not report its credentials directory`);
  return dir;
}

/**
 * `up` on a free port; once more on a new port if another process took it in the meantime.
 * @param {(typeof STANDS)[number]} spec
 */
async function standUp(spec) {
  for (let attempt = 1; ; attempt += 1) {
    const port = await freePort();
    const up = await stand(spec.name, ["up", "--port", String(port), ...spec.up]);
    if (up.code === 0 || attempt === 2 || interrupted || !/port \d+ .* is in use/.test(up.stderr)) return { ...up, port };
    console.error(`e2e: port ${port} was taken before the stand started; trying another`);
  }
}

/** A free loopback port, chosen by the OS. */
function freePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer();
    server.once("error", reject);
    server.listen(0, "127.0.0.1", () => {
      const address = server.address();
      const port = typeof address === "object" && address ? address.port : 0;
      server.close(() => resolve(port));
    });
  });
}

/** `npm run build` with the npm that started this script (no shell). */
function build() {
  const npm = process.env.npm_execpath;
  if (!npm) throw new Error("start the suite with `npm run e2e` (npm_execpath is not set), or pass --skip-build");
  return run(process.execPath, [npm, "run", "build"], { cwd: consoleDir });
}

/**
 * The first signal stops the current child by its exact PID and skips the
 * remaining steps; signals during teardown are ignored.
 */
function forwardInterrupts() {
  const stop = () => {
    if (tearingDown) {
      console.error("e2e: taking the stand down; wait for it to finish");
      return;
    }
    interrupted = true;
    if (running?.pid) {
      try {
        process.kill(running.pid);
      } catch {
        // Already gone.
      }
    }
  };
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
}

async function main() {
  const argv = process.argv.slice(2);
  const split = argv.indexOf("--");
  const own = split === -1 ? argv : argv.slice(0, split);
  const playwrightArgs = split === -1 ? [] : argv.slice(split + 1);
  const unknown = own.filter((arg) => arg !== "--skip-build");
  if (unknown.length > 0) throw new Error(`unknown option ${unknown.join(" ")} (Playwright options go after a second --)`);
  const unsafe = playwrightArgs.filter((arg) => UNSAFE_PLAYWRIGHT_ARGS.some((pattern) => pattern.test(arg)));
  if (unsafe.length > 0) {
    throw new Error(`refused: ${unsafe.join(" ")} would write typed passwords and tokens to disk (a trace, a video, or a reporter without the redaction); ` +
      "the suite keeps only failure screenshots and a redacted error context");
  }
  if (!existsSync(playwrightCli)) throw new Error("@playwright/test is not installed: run `npm ci --ignore-scripts` in web/console");
  for (const spec of STANDS) {
    // Anything left of an earlier run (a server, a container, a state file) is refused, not reused.
    const status = await standStatus(spec.name);
    if (status.up || status.pid !== null || status.url !== null || status.containerState !== "missing") {
      throw new Error(`a stand named "${spec.name}" is already up or left behind (${status.stateDir}); take it down first: ` +
        `node web/console/e2e/stand/stand.mjs down --name ${spec.name}`);
    }
  }
  forwardInterrupts();

  if (!own.includes("--skip-build")) {
    const built = await build();
    if (built.code !== 0 || interrupted) return built.code || 130;
  }
  const started = Date.now();
  let code = 1;
  /** Stands `up` was started for: each is taken down, also after a failure. */
  const standsUp = [];
  try {
    /** @type {NodeJS.ProcessEnv} */
    const env = { ...process.env };
    for (const spec of STANDS) {
      standsUp.push(spec);
      const up = await standUp(spec);
      if (up.code !== 0 || interrupted) return up.code || 130;
      const seed = await stand(spec.name, ["seed", ...spec.seed]);
      if (seed.code !== 0 || interrupted) return seed.code || 130;
      const status = await standStatus(spec.name);
      if (interrupted) return 130;
      if (!status.up || !status.url) throw new Error(`the stand "${spec.name}" is not up after seeding`);
      if (spec.key === "strict" && (status.accessTokenTtl !== 10 || status.requireReason !== true)) {
        throw new Error(`the stand "${spec.name}" runs without its options (accessTokenTtl ${status.accessTokenTtl}, requireReason ${status.requireReason})`);
      }
      if (spec.key === "main" && status.requireReason !== false) {
        throw new Error(`the stand "${spec.name}" must run with access.require_reason off (reads ${status.requireReason})`);
      }
      env[spec.urlEnv] = status.url;
      env[spec.credsEnv] = await standCredsDir(spec.name);
      if (interrupted) return 130;
    }
    const suite = await run(process.execPath, [playwrightCli, "test", ...playwrightArgs], { cwd: consoleDir, env });
    code = interrupted ? 130 : suite.code;
  } finally {
    // Always, also after an interrupt or a failed `up` (it may have left a container behind).
    tearingDown = true;
    for (const spec of standsUp.reverse()) {
      const down = await stand(spec.name, ["down"]);
      if (down.code !== 0) {
        console.error(`e2e: the stand "${spec.name}" did not go down; take it down by hand: node web/console/e2e/stand/stand.mjs down --name ${spec.name}`);
        code = code || down.code;
      }
    }
    console.log(`e2e: stands and suite took ${((Date.now() - started) / 1000).toFixed(1)} s`);
  }
  return code;
}

main().then((code) => {
  process.exitCode = code;
}, (error) => {
  console.error(`e2e: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
});
