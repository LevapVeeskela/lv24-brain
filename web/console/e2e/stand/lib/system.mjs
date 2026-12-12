// The stand's side effects behind one small object, so the pure parts can be
// tested with fakes: commands (go, docker), the port probe, processes.

import { spawn, execFile } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import path from "node:path";

/**
 * @typedef {object} RunResult
 * @property {number} code
 * @property {string} stdout
 * @property {string} stderr
 */

/**
 * @typedef {object} System
 * @property {(file: string, args: string[], options?: {cwd?: string, env?: Record<string, string>, input?: string}) => Promise<RunResult>} run
 * @property {(port: number) => Promise<boolean>} portFree
 * @property {(file: string, options: {cwd: string, env: Record<string, string>, logFile: string}) => number} spawnDetached
 * @property {(pid: number) => boolean} alive
 * @property {(pid: number) => Promise<string>} processPath
 * @property {(pid: number) => void} kill
 * @property {(ms: number) => Promise<void>} sleep
 * @property {typeof fetch} fetch
 * @property {NodeJS.Platform} platform
 */

/** @returns {System} */
export function createSystem() {
  return {
    run,
    portFree,
    spawnDetached,
    alive,
    processPath,
    kill: (pid) => process.kill(pid, process.platform === "win32" ? undefined : "SIGTERM"),
    sleep: (ms) => new Promise((resolve) => setTimeout(resolve, ms)),
    fetch: globalThis.fetch.bind(globalThis),
    platform: process.platform,
  };
}

/** @type {System["run"]} */
function run(file, args, options = {}) {
  return new Promise((resolve) => {
    const child = execFile(
      file,
      args,
      { cwd: options.cwd, env: options.env, maxBuffer: 64 * 1024 * 1024, windowsHide: true },
      (error, stdout, stderr) => {
        const code = error ? (typeof error.code === "number" ? error.code : 1) : 0;
        resolve({ code, stdout: String(stdout), stderr: String(stderr || (error && !stderr ? error.message : "")) });
      },
    );
    if (options.input !== undefined) child.stdin?.end(options.input);
  });
}

/** @type {System["portFree"]} */
function portFree(port) {
  return new Promise((resolve) => {
    const server = net.createServer();
    server.once("error", () => resolve(false));
    server.listen({ port, host: "127.0.0.1", exclusive: true }, () => server.close(() => resolve(true)));
  });
}

/** @type {System["spawnDetached"]} */
function spawnDetached(file, options) {
  const log = fs.openSync(options.logFile, "a", 0o600);
  try {
    const child = spawn(file, [], {
      cwd: options.cwd,
      env: options.env,
      detached: true,
      stdio: ["ignore", log, log],
      windowsHide: true,
    });
    if (child.pid === undefined) throw new Error(`could not start ${path.basename(file)}`);
    child.unref();
    return child.pid;
  } finally {
    fs.closeSync(log);
  }
}

/** @type {System["alive"]} */
function alive(pid) {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return /** @type {NodeJS.ErrnoException} */ (error).code === "EPERM";
  }
}

/**
 * The executable path of a process, "" when it is gone or unreadable.
 * @type {System["processPath"]}
 */
async function processPath(pid) {
  if (process.platform === "linux") {
    try {
      return fs.readlinkSync(`/proc/${pid}/exe`);
    } catch {
      return "";
    }
  }
  if (process.platform === "win32") {
    const result = await run("powershell.exe", [
      "-NoProfile",
      "-NonInteractive",
      "-Command",
      `$p = Get-Process -Id ${Number(pid)} -ErrorAction SilentlyContinue; if ($p) { $p.Path }`,
    ]);
    return result.stdout.trim();
  }
  const result = await run("ps", ["-o", "comm=", "-p", String(Number(pid))]);
  return result.stdout.trim();
}
