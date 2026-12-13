// `npm run test:build`: scans the BUILT console (index.html and assets/) for
// anything the server's Content-Security-Policy would block or that should
// never ship. Run after `npm run build`; `npm run check` does.
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { resolveOutDir } from "./out-dir.mjs";

/**
 * Hosts that appear in bundled library strings (error-decoder and
 * documentation links, XML namespaces); never fetched by the console.
 */
export const ALLOWED_URL_PREFIXES = [
  "http://www.w3.org/",
  "https://www.w3.org/",
  "https://react.dev/",
  "https://reactjs.org/",
  "https://reactrouter.com/",
  "https://remix.run/",
  "https://github.com/mobxjs/",
  "https://mobx.js.org/",
  "https://fb.me/",
];

/**
 * Exact URL strings that are never fetched: react-router's base for parsing
 * relative paths, the console's own no-window origin (.invalid never
 * resolves), and a polyfill link inside react-router's useSearchParams error
 * text.
 */
export const ALLOWED_URLS = new Set(["http://localhost", "http://console.invalid", "https://github.com/ungap/url-search-params"]);

/**
 * CSP problems in an HTML document.
 * @param {string} html
 * @returns {string[]}
 */
export function cspProblems(html) {
  const problems = [];
  for (const match of html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)) {
    const attrs = match[1] ?? "";
    if (!/\bsrc\s*=/.test(attrs)) problems.push("inline <script>");
    if ((match[2] ?? "").trim() !== "") problems.push("script with a body");
    const src = /\bsrc\s*=\s*"([^"]*)"/.exec(attrs)?.[1] ?? "";
    if (/^(?:https?:)?\/\//.test(src) || src.startsWith("data:")) problems.push(`script from another origin: ${src}`);
  }
  if (/<style\b/i.test(html)) problems.push("inline <style>");
  if (/\sstyle\s*=/i.test(html)) problems.push("style attribute");
  if (/\son[a-z]+\s*=/i.test(html)) problems.push("inline event handler");
  for (const match of html.matchAll(/<link\b([^>]*)>/gi)) {
    const href = /\bhref\s*=\s*"([^"]*)"/.exec(match[1] ?? "")?.[1] ?? "";
    if (/^(?:https?:)?\/\//.test(href)) problems.push(`link to another origin: ${href}`);
  }
  if (/<base\b/i.test(html)) problems.push("<base> element");
  return problems;
}

/**
 * Removes block and line comments (licence banners) from JS/CSS before scanning.
 * @param {string} text
 * @returns {string}
 */
function stripComments(text) {
  return text.replace(/\/\*[\s\S]*?\*\//g, "").replace(/(^|[^:"'`\\])\/\/[^\n]*/g, "$1");
}

/**
 * Exact forms allowed in the graph chunks only (vite.config.ts groups "graph"
 * and "vendor-graph"; reasons in src/widgets/graph/README.md). Each match is
 * removed before the rules run, so anything else in those chunks, and the
 * same constructs in every other chunk, are still reported.
 * @type {Array<{ chunk: RegExp, form: RegExp, why: string }>}
 */
export const GRAPH_CHUNK_ALLOWANCES = [
  {
    chunk: /^assets\/graph-[\w-]+\.js$/,
    form: /new Worker\(new URL\(`\/assets\/graph-layout\.worker-[\w-]+\.js`,``\+import\.meta\.url\),\{type:`module`/g,
    why: "Vite's module worker for the layout: a same-origin file (worker-src falls back to script-src 'self')",
  },
  {
    chunk: /^assets\/vendor-graph-[\w-]+\.js$/,
    form: /new Blob\(\[[\w$]+\],\{type:`image\/svg\+xml`\}\),[\w$]+=URL\.createObjectURL\([\w$]+\)/g,
    why: "sigma's SVG image attachments for edge labels, a feature the console does not use (img-src would block it anyway)",
  },
];

/**
 * The one allowance for a blob: URL in our own code: `src/shared/lib/download.ts`
 * (`saveBlob`), which vite.config.ts puts in a chunk of its own named
 * `download-*.js`. A Blob saved through `<a download>` (CSV, LvEF export,
 * graph PNG and JSON); nothing is loaded from the URL. Any other chunk with
 * `URL.createObjectURL` still fails the scan.
 * @type {{ chunk: RegExp, form: RegExp, why: string }}
 */
export const DOWNLOAD_CHUNK_ALLOWANCE = {
  chunk: /^assets\/download-[\w-]+\.js$/,
  form: /URL\.createObjectURL\([\w$]+\)/g,
  why: "saveBlob: a Blob saved through <a download> and revoked on the next tick; never a script, worker, image or navigation",
};

/** Every chunk-scoped allowance. */
const CHUNK_ALLOWANCES = [...GRAPH_CHUNK_ALLOWANCES, DOWNLOAD_CHUNK_ALLOWANCE];

/**
 * The code of one chunk with its allowed forms removed.
 * @param {string} name
 * @param {string} code
 * @returns {string}
 */
function withoutAllowedForms(name, code) {
  return CHUNK_ALLOWANCES.reduce((text, { chunk, form }) => (chunk.test(name) ? text.replace(form, "") : text), code);
}

/** The third-party chunk (vite.config.ts codeSplitting group "vendor"). */
/** @param {string} name */
export const isVendorChunk = (name) => /(^|\/)vendor-[^/]*\.js$/.test(name);

/**
 * Rules for our own chunks only. React DOM itself creates `<style>` elements
 * (its stylesheet-resource support), so these would always match the vendor
 * chunk; our code never needs them.
 * @type {Array<[RegExp, string]>}
 */
const OWN_CODE_RULES = [
  [/\bcreateElement\s*\(\s*["'`]style["'`]/, "createElement(\"style\")"],
  [/\.cssText\s*=(?!=)/, ".cssText assignment"],
  [/\bsetAttribute\s*\(\s*["'`]style["'`]/, "setAttribute(\"style\")"],
];

/**
 * Problems in one built JS or CSS asset. Every chunk is checked for eval,
 * new Function, blob: URLs, insertRule, workers, source maps and remote,
 * protocol-relative or WebSocket URLs; our own chunks (not vendor-*.js) also
 * for inline-style injection.
 * @param {string} name
 * @param {string} text
 * @returns {string[]}
 */
export function assetProblems(name, text) {
  const problems = [];
  if (/sourceMappingURL\s*=/.test(text)) problems.push(`${name}: source-map reference`);
  const code = withoutAllowedForms(name, stripComments(text));
  /** @type {Array<[RegExp, string]>} */
  const rules = [
    [/\bnew\s+Function\s*\(/, "new Function"],
    [/(?<![\w$.])eval\s*\(/, "eval("],
    // A blob: URL literal or one made at run time; the bare "blob:" scheme in
    // react-router's list of absolute-URL schemes is not a URL.
    [/URL\.createObjectURL\s*\(|["'`]blob:[^"'`\s]/, "blob: URL"],
    [/\.insertRule\s*\(/, "insertRule-based style injection"],
    [/\bnew\s+(?:Shared)?Worker\s*\(/, "new Worker("],
    [/\bimportScripts\s*\(/, "importScripts("],
    [/["'`]\/\/[a-z0-9][a-z0-9.-]*[a-z0-9](?::\d+)?(?:[/"'`?#]|$)/i, "protocol-relative URL"],
    [/\bwss?:\/\//i, "WebSocket URL"],
  ];
  if (name.endsWith(".js") && !isVendorChunk(name)) rules.push(...OWN_CODE_RULES);
  for (const [pattern, label] of rules) if (pattern.test(code)) problems.push(`${name}: ${label}`);
  for (const match of code.matchAll(/https?:\/\/[^\s"'`)\\<>]+/g)) {
    // Sentence punctuation after a URL in a message is not part of it.
    const url = match[0].replace(/[.,;:!?]+$/, "");
    if (!ALLOWED_URLS.has(url) && !ALLOWED_URL_PREFIXES.some((prefix) => url.startsWith(prefix))) problems.push(`${name}: remote URL ${url}`);
  }
  if (name.endsWith(".css") && /@import\b/.test(code)) problems.push(`${name}: CSS @import`);
  return problems;
}

/** The one classic (non-module) script: the theme boot (vite.config.ts, src/app/boot/theme-boot.js). */
export const THEME_BOOT_SRC = /^\/assets\/theme-boot-[\w-]+\.js$/;
/** Largest theme boot script in bytes: it blocks the first paint, so it stays tiny. */
export const THEME_BOOT_MAX_BYTES = 1024;

/**
 * Classic-script problems of an HTML document: only the theme boot may be a
 * classic script, exactly once, before the module entry, and small.
 * @param {string} html
 * @param {(src: string) => string | null} readAsset the file's text, or null when it is missing
 * @returns {string[]}
 */
export function classicScriptProblems(html, readAsset) {
  const problems = [];
  const scripts = [...html.matchAll(/<script\b([^>]*)>/gi)].map((match) => match[1] ?? "");
  const classic = scripts.filter((attrs) => !/\btype\s*=\s*"module"/.test(attrs));
  const boot = classic.map((attrs) => /\bsrc\s*=\s*"([^"]*)"/.exec(attrs)?.[1] ?? "");
  for (const src of boot) if (!THEME_BOOT_SRC.test(src)) problems.push(`classic script other than the theme boot: ${src || "(no src)"}`);
  if (boot.filter((src) => THEME_BOOT_SRC.test(src)).length !== 1) problems.push(`theme boot script ${boot.length === 0 ? "missing" : "repeated"}`);
  const first = scripts.findIndex((attrs) => !/\btype\s*=\s*"module"/.test(attrs));
  if (first > 0) problems.push("theme boot script after a module script");
  for (const src of boot.filter((value) => THEME_BOOT_SRC.test(value))) {
    const text = readAsset(src);
    if (text === null) problems.push(`theme boot script ${src} is missing`);
    else if (Buffer.byteLength(text, "utf8") > THEME_BOOT_MAX_BYTES) problems.push(`theme boot script is ${Buffer.byteLength(text, "utf8")} bytes (at most ${THEME_BOOT_MAX_BYTES})`);
    else if (/\b(?:import|export)\b|\beval\(|new Function|fetch\(|XMLHttpRequest/.test(text.replace(/\/\/[^\n]*/g, ""))) problems.push("theme boot script does more than set the theme");
  }
  return problems;
}

/**
 * Every problem in a built output directory.
 * @param {string} dir
 * @returns {string[]}
 */
export function scanBuild(dir) {
  const index = join(dir, "index.html");
  if (!existsSync(index)) return [`${index} does not exist: run npm run build first`];
  const html = readFileSync(index, "utf8");
  const problems = cspProblems(html).map((problem) => `index.html: ${problem}`);
  const readAsset = (/** @type {string} */ src) => {
    const path = join(dir, src.replace(/^\//, ""));
    return existsSync(path) ? readFileSync(path, "utf8") : null;
  };
  problems.push(...classicScriptProblems(html, readAsset).map((problem) => `index.html: ${problem}`));
  /** @type {(path: string) => string[]} */
  const walk = (path) =>
    statSync(path).isDirectory() ? readdirSync(path).flatMap((entry) => walk(join(path, entry))) : [path];
  const assets = join(dir, "assets");
  const files = existsSync(assets) ? walk(assets) : [];
  if (!files.some((file) => file.endsWith(".js"))) problems.push("assets/ holds no JavaScript");
  for (const file of files) {
    const name = relative(dir, file).replace(/\\/g, "/");
    if (file.endsWith(".map")) problems.push(`${name}: source map shipped`);
    else if (/\.(?:js|mjs|css)$/.test(file)) problems.push(...assetProblems(name, readFileSync(file, "utf8")));
  }
  return problems;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  const dir = resolveOutDir();
  const problems = scanBuild(dir);
  if (problems.length > 0) {
    console.error(`test:build: ${problems.length} problem(s) in ${dir}`);
    for (const problem of problems) console.error(`  - ${problem}`);
    process.exit(1);
  }
  console.log(`test:build: ${dir} is clean`);
}
