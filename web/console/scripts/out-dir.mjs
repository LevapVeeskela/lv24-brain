// Build output contract with the Go side (internal/adapters/webconsole).
import { existsSync, lstatSync, mkdirSync, readdirSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, extname, join, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

const CONSOLE_ROOT = resolve(fileURLToPath(new URL("..", import.meta.url)));
const REPOSITORY_ROOT = resolve(CONSOLE_ROOT, "../..");
const DEFAULT_OUT_DIR = resolve(CONSOLE_ROOT, "../../internal/adapters/webconsole/dist");

/** The file the Go side commits; never deleted by the console scripts. */
export const KEEP_FILE = ".keep";
/**
 * Written by a successful build into the output directory; proves a directory
 * holds a console build, so `clean` may empty it. A dotfile: never served.
 */
export const BUILD_MARKER = ".brain-console-build";
/** Directories Vite writes into the output directory. */
const BUILD_DIRS = new Set(["assets", ".vite"]);
/** Top-level files Vite may emit (index.html, public/ copies). */
const BUILD_FILE_EXTENSIONS = new Set([".html", ".js", ".mjs", ".css", ".map", ".svg", ".png", ".ico", ".webp", ".txt"]);
/** A directory holding any of these is a project, never a build output. */
const PROJECT_MARKERS = ["package.json", ".git", "go.mod"];

/**
 * @typedef {{ consoleRoot?: string, repositoryRoot?: string, defaultOutDir?: string }} Roots
 */

/**
 * The output directory: env BRAIN_CONSOLE_OUT_DIR when set, else
 * ../../internal/adapters/webconsole/dist relative to web/console.
 * @param {Record<string, string | undefined>} [env]
 * @returns {string}
 */
export function resolveOutDir(env = process.env) {
  const override = env.BRAIN_CONSOLE_OUT_DIR?.trim();
  return override ? resolve(CONSOLE_ROOT, override) : DEFAULT_OUT_DIR;
}

/**
 * The real path, following junctions and symlinks. For a path that does not
 * exist yet: the real path of its nearest existing ancestor plus the rest.
 * Case-folded on Windows.
 * @param {string} path
 * @returns {string}
 */
export function realKey(path) {
  let current = resolve(path);
  const rest = [];
  while (!existsSync(current) && dirname(current) !== current) {
    rest.unshift(basename(current));
    current = dirname(current);
  }
  let real = current;
  try {
    real = realpathSync.native(current);
  } catch {
    real = current;
  }
  const full = rest.length > 0 ? join(real, ...rest) : real;
  return process.platform === "win32" ? full.toLowerCase() : full;
}

/** @param {string} dir */
const entriesOf = (dir) => (existsSync(dir) ? readdirSync(dir) : []);

/**
 * Why `dir` must not be cleaned or built into, or `null` when it may be.
 * Allow rule first: the default output directory, a directory holding the
 * build marker, or one that is missing, empty or holds only `.keep`. Then, as
 * a second layer, deny a filesystem root, the repository root, web/console or
 * any of its ancestors (all compared by real path), and a project directory.
 * @param {string} dir
 * @param {Roots} [roots]
 * @returns {string | null}
 */
export function unsafeOutDirReason(dir, roots = {}) {
  const target = realKey(dir);
  const consoleDir = realKey(roots.consoleRoot ?? CONSOLE_ROOT);
  const repoDir = realKey(roots.repositoryRoot ?? REPOSITORY_ROOT);
  const defaultDir = realKey(roots.defaultOutDir ?? DEFAULT_OUT_DIR);
  if (dirname(target) === target) return "it is a filesystem root";
  if (target === repoDir) return "it is the repository root";
  if (target === consoleDir || consoleDir.startsWith(target.endsWith(sep) ? target : target + sep)) {
    return "it is web/console or one of its ancestors";
  }
  const marker = PROJECT_MARKERS.find((name) => existsSync(join(dir, name)));
  if (marker) return `it contains ${marker}`;
  const entries = entriesOf(dir);
  const allowed = target === defaultDir || entries.includes(BUILD_MARKER) || entries.every((name) => name === KEEP_FILE);
  if (!allowed) {
    return `it is not the default output directory, holds no ${BUILD_MARKER} from an earlier build and is not empty`;
  }
  return null;
}

/**
 * @param {string} dir
 * @param {Roots} [roots]
 */
export function assertSafeOutDir(dir, roots) {
  const reason = unsafeOutDirReason(dir, roots);
  if (reason) throw new Error(`refusing to use ${dir} as the console output directory: ${reason}`);
}

/**
 * Deletes what a build writes into `dir` (index.html and other top-level
 * build files, assets/, .vite/), the build marker last; `.keep` and anything
 * else stay. Creates `dir` when missing, never `.keep`. Refuses unsafe
 * directories and then deletes nothing.
 * @param {string} dir
 * @param {Roots} [roots]
 * @returns {string[]} removed entry names
 */
export function cleanDist(dir, roots) {
  assertSafeOutDir(dir, roots);
  mkdirSync(dir, { recursive: true });
  const removed = [];
  for (const entry of readdirSync(dir)) {
    if (entry === KEEP_FILE || entry === BUILD_MARKER) continue;
    const path = join(dir, entry);
    const isDir = lstatSync(path).isDirectory();
    const ours = isDir ? BUILD_DIRS.has(entry) : BUILD_FILE_EXTENSIONS.has(extname(entry).toLowerCase());
    if (!ours) continue;
    rmSync(path, { recursive: true, force: true });
    removed.push(entry);
  }
  if (existsSync(join(dir, BUILD_MARKER))) {
    rmSync(join(dir, BUILD_MARKER), { force: true });
    removed.push(BUILD_MARKER);
  }
  return removed;
}

/**
 * Marks `dir` as holding a console build (called after a successful build).
 * @param {string} dir
 */
export function writeBuildMarker(dir) {
  writeFileSync(join(dir, BUILD_MARKER), "lv24-brain web console build output; npm run clean may empty this directory\n");
}
