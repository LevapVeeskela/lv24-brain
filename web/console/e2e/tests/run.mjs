#!/usr/bin/env node
// `npm run e2e`: build the console, start and seed a stand named "e2e" on a free
// port, run the Playwright suite against the embedded production build, and
// always take the stand down. Location-independent: every path comes from this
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
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const STAND_NAME = "e2e";
const GRAPH_NODES = "2000";
const here = path.dirname(fileURLToPath(import.meta.url));
const consoleDir = path.resolve(here, "..", "..");
const repoRoot = path.resolve(consoleDir, "..", "..");
const standScript = path.join(consoleDir, "e2e", "stand", "stand.mjs");
const playwrightCli = path.join(consoleDir, "node_modules", "@playwright", "test", "cli.js");
// Same formula as the stand (e2e/stand/lib/config.mjs standNames).
const standStateDir = path.join(os.tmpdir(), `lv24-brain-console-stand-${STAND_NAME}`);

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

/** @param {string[]} args */
const stand = (args, capture = false) => run(process.execPath, [standScript, ...args, "--name", STAND_NAME], { capture });

/** `up` on a free port; once more on a new port if another process took it in the meantime. */
async function standUp() {
  for (let attempt = 1; ; attempt += 1) {
    const port = await freePort();
    const up = await stand(["up", "--port", String(port)]);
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
  if (existsSync(path.join(standStateDir, "state.json"))) {
    throw new Error(`a stand named "${STAND_NAME}" is already up (${standStateDir}); take it down first: ` +
      `node web/console/e2e/stand/stand.mjs down --name ${STAND_NAME}`);
  }
  forwardInterrupts();

  if (!own.includes("--skip-build")) {
    const built = await build();
    if (built.code !== 0 || interrupted) return built.code || 130;
  }
  const started = Date.now();
  let code = 1;
  try {
    const up = await standUp();
    if (up.code !== 0 || interrupted) return up.code || 130;
    const seed = await stand(["seed", "--graph-nodes", GRAPH_NODES]);
    if (seed.code !== 0 || interrupted) return seed.code || 130;
    const creds = await stand(["creds", "alice"], true);
    if (interrupted) return 130;
    const credsFile = creds.stdout.trim().split(/\r?\n/).pop() ?? "";
    if (creds.code !== 0 || !existsSync(credsFile)) throw new Error("the stand did not report the credentials directory");
    const env = { ...process.env, E2E_BASE_URL: `http://127.0.0.1:${up.port}`, E2E_CREDS_DIR: path.dirname(credsFile) };
    const suite = await run(process.execPath, [playwrightCli, "test", ...playwrightArgs], { cwd: consoleDir, env });
    code = interrupted ? 130 : suite.code;
  } finally {
    // Always, also after an interrupt or a failed `up` (it may have left a container behind).
    tearingDown = true;
    const down = await stand(["down"]);
    if (down.code !== 0) {
      console.error(`e2e: the stand did not go down; take it down by hand: node web/console/e2e/stand/stand.mjs down --name ${STAND_NAME}`);
      code = code || down.code;
    }
    console.log(`e2e: stand and suite took ${((Date.now() - started) / 1000).toFixed(1)} s`);
  }
  return code;
}

main().then((code) => {
  process.exitCode = code;
}, (error) => {
  console.error(`e2e: ${error instanceof Error ? error.message : String(error)}`);
  process.exitCode = 1;
});
