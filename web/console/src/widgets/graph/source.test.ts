import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { assetProblems, GRAPH_CHUNK_ALLOWANCES } from "../../../scripts/scan-build.mjs";

const ROOT = fileURLToPath(new URL(".", import.meta.url));
const walk = (dir: string): string[] => readdirSync(dir).flatMap((entry) => {
  const path = join(dir, entry);
  return statSync(path).isDirectory() ? walk(path) : [path];
});
const sources = walk(ROOT).filter((file) => /\.(?:ts|tsx)$/.test(file) && !/\.test\.tsx?$/.test(file));
const code = (file: string) => readFileSync(file, "utf8").replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");

/** Every quoted module specifier of graphology-layout-forceatlas2: static, dynamic, re-export, side-effect or declaration. */
function forceAtlasSpecifiers(text: string): string[] {
  return [...text.matchAll(/["'`](graphology-layout-forceatlas2(?:\/[^"'`]*)?)["'`]/g)].map((match) => match[1] ?? "");
}

describe("graph widget sources (CSP)", () => {
  it("start workers only as same-origin module files", () => {
    const workers = sources.flatMap((file) => [...code(file).matchAll(/new\s+(?:Shared)?Worker\s*\(([^)]*\))[^)]*\)/g)].map((match) => match[0]));
    expect(workers).toEqual([`new Worker(new URL("./graph-layout.worker.ts", import.meta.url), { type: "module", name: "graph-layout" })`]);
    for (const file of sources) {
      expect(code(file), file).not.toMatch(/["'`](?:blob|data):[^"'`]*["'`]\s*[,)]/);
      expect(code(file), file).not.toMatch(/\bnew\s+Blob\s*\([^)]*javascript/);
      expect(code(file), file).not.toMatch(/\beval\s*\(|new\s+Function\s*\(|importScripts\s*\(/);
    }
  });

  it("never write a style attribute or a style element", () => {
    for (const file of sources) {
      const text = code(file);
      expect(text, file).not.toMatch(/\bstyle=\{/);
      expect(text, file).not.toMatch(/setAttribute\s*\(\s*["'`]style/);
      expect(text, file).not.toMatch(/createElement\s*\(\s*["'`]style/);
      expect(text, file).not.toMatch(/\.cssText\s*=/);
    }
  });

  it("imports forceatlas2 only as /iterate.js (its entry, helpers and worker carry a Blob worker)", () => {
    const specifiers = sources.flatMap((file) => forceAtlasSpecifiers(code(file)));
    expect(specifiers.length).toBeGreaterThan(0);
    expect([...new Set(specifiers)]).toEqual(["graphology-layout-forceatlas2/iterate.js"]);
  });

  it("finds every form of a forceatlas2 import specifier", () => {
    const forms = [
      `import x from "graphology-layout-forceatlas2";`,
      `import { a } from 'graphology-layout-forceatlas2/index.js';`,
      `const w = await import("graphology-layout-forceatlas2/worker");`,
      "export * from `graphology-layout-forceatlas2/helpers`;",
      `import "graphology-layout-forceatlas2/iterate";`,
      `declare module "graphology-layout-forceatlas2/iterate.js" {}`,
    ];
    expect(forms.flatMap(forceAtlasSpecifiers)).toEqual([
      "graphology-layout-forceatlas2", "graphology-layout-forceatlas2/index.js", "graphology-layout-forceatlas2/worker",
      "graphology-layout-forceatlas2/helpers", "graphology-layout-forceatlas2/iterate", "graphology-layout-forceatlas2/iterate.js",
    ]);
  });
});

describe("build scan allowances for the graph chunks", () => {
  const viteWorker = "function ce(){return new Worker(new URL(`/assets/graph-layout.worker-BPKodcT6.js`,``+import.meta.url),{type:`module`,name:`graph-layout`})}";
  const download = "let r=URL.createObjectURL(e),i=n.createElement(`a`);";
  const sigmaSvg = "p=new Blob([r],{type:`image/svg+xml`}),m=URL.createObjectURL(p)";

  it("allows the exact forms in their chunks", () => {
    expect(assetProblems("assets/graph-BydbmDW4.js", viteWorker)).toEqual([]);
    expect(assetProblems("assets/vendor-graph-BfQHquoC.js", sigmaSvg)).toEqual([]);
    expect(GRAPH_CHUNK_ALLOWANCES.every((allowance) => allowance.why.length > 0)).toBe(true);
  });

  it("no longer allows a blob: URL in the graph chunks: their downloads go through shared/lib/download", () => {
    expect(assetProblems("assets/graph-BydbmDW4.js", download)).toEqual(["assets/graph-BydbmDW4.js: blob: URL"]);
  });

  it("still reports the same forms elsewhere and other workers in the graph chunks", () => {
    expect(assetProblems("assets/index-abc.js", viteWorker)).toEqual(["assets/index-abc.js: new Worker("]);
    expect(assetProblems("assets/vendor-abc.js", sigmaSvg)).toEqual(["assets/vendor-abc.js: blob: URL"]);
    expect(assetProblems("assets/graph-abc.js", "new Worker(u)")).toEqual(["assets/graph-abc.js: new Worker("]);
    expect(assetProblems("assets/graph-abc.js", "new Worker(URL.createObjectURL(b))")).toEqual(["assets/graph-abc.js: blob: URL", "assets/graph-abc.js: new Worker("]);
    expect(assetProblems("assets/graph-layout.worker-abc.js", "new Worker(r)")).toEqual(["assets/graph-layout.worker-abc.js: new Worker("]);
  });
});
