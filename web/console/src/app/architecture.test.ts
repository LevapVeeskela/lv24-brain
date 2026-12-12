import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

/**
 * Feature-sliced dependency rule: app → pages → widgets → features →
 * entities → shared, only downward; no imports between slices of one layer;
 * outside a slice only its public index.ts. Test files may import test-only
 * helpers deep inside shared, never upward.
 */
const SRC = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const LAYERS = ["shared", "entities", "features", "widgets", "pages", "app"] as const;
type Layer = (typeof LAYERS)[number];
const SLICED: ReadonlySet<Layer> = new Set(["entities", "features", "widgets", "pages"]);

interface Location { layer: Layer; slice: string | null; rest: string[] }

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return name === "generated" ? [] : walk(path);
    return /\.(ts|tsx)$/.test(name) && !name.endsWith(".d.ts") ? [path] : [];
  });
}

function locate(path: string): Location | null {
  const parts = relative(SRC, path).split(/[\\/]/).filter(Boolean);
  const layer = parts[0] as Layer;
  if (!LAYERS.includes(layer)) return null;
  if (layer === "shared") return { layer, slice: parts[1] ?? null, rest: parts.slice(2) };
  if (!SLICED.has(layer)) return { layer, slice: null, rest: parts.slice(1) };
  const width = layer === "pages" && parts[1] === "admin" ? 2 : 1;
  return { layer, slice: parts.slice(1, 1 + width).join("/") || null, rest: parts.slice(1 + width) };
}

/** Blanks comments, keeping strings intact (so a "//" or "/*" inside a string is not a comment). */
export function stripComments(source: string): string {
  let out = "";
  let index = 0;
  while (index < source.length) {
    const char = source[index] ?? "";
    const next = source[index + 1] ?? "";
    if (char === "/" && next === "/") {
      while (index < source.length && source[index] !== "\n") index += 1;
      continue;
    }
    if (char === "/" && next === "*") {
      const end = source.indexOf("*/", index + 2);
      index = end < 0 ? source.length : end + 2;
      out += " ";
      continue;
    }
    if (char === '"' || char === "'" || char === "`") {
      let end = index + 1;
      while (end < source.length && source[end] !== char) end += source[end] === "\\" ? 2 : 1;
      out += source.slice(index, end + 1);
      index = end + 1;
      continue;
    }
    out += char;
    index += 1;
  }
  return out;
}

export interface ImportEdge { specifier: string; typeOnly: boolean }

/**
 * Local imports of a module: static `import`/`export … from` statements at
 * the start of a line and dynamic `import("…")`, ignoring comments; text in
 * string literals cannot start a statement, so it is not matched either.
 */
export function importEdges(source: string): ImportEdge[] {
  return allImportEdges(source).filter((edge) => edge.specifier.startsWith("@/") || edge.specifier.startsWith("."));
}

/** Every import of a module, bare package specifiers included. */
export function allImportEdges(source: string): ImportEdge[] {
  const code = stripComments(source);
  const edges: ImportEdge[] = [];
  for (const match of code.matchAll(/^[ \t]*(import|export)\b([^;"'`]*?)\bfrom\s*["']([^"']+)["']/gm)) {
    edges.push({ specifier: match[3] ?? "", typeOnly: /^\s*type\b/.test(match[2] ?? "") });
  }
  for (const match of code.matchAll(/^[ \t]*import\s*["']([^"']+)["']/gm)) edges.push({ specifier: match[1] ?? "", typeOnly: false });
  for (const match of code.matchAll(/\bimport\s*\(\s*["']([^"']+)["']\s*\)/g)) edges.push({ specifier: match[1] ?? "", typeOnly: false });
  return edges;
}

/** Test-only modules: test helpers (`testing/` directories) and test libraries. */
export function isTestOnlySpecifier(specifier: string): boolean {
  return /(^|\/)testing(\/|$)/.test(specifier) || specifier.startsWith("@testing-library/") ||
    specifier === "jsdom" || specifier === "vitest" || specifier.startsWith("vitest/");
}

/** Test files and the test helpers themselves may import test-only modules. */
const isTestOnlyFile = (file: string): boolean =>
  /\.test\.tsx?$/.test(file) || /[\\/]testing[\\/]/.test(relative(SRC, file));

/** Production source files (every layer) that import a test-only module. */
export function testOnlyImports(): string[] {
  const problems: string[] = [];
  for (const file of walk(SRC)) {
    if (isTestOnlyFile(file)) continue;
    for (const edge of allImportEdges(readFileSync(file, "utf8"))) {
      if (isTestOnlySpecifier(edge.specifier)) problems.push(`${relative(SRC, file)} → ${edge.specifier}`);
    }
  }
  return problems;
}

function imports(source: string): string[] {
  return importEdges(source).map((edge) => edge.specifier);
}

/** Resolves a specifier to a source file (adds .ts/.tsx or /index.ts[x]). */
function resolveFile(file: string, specifier: string): string | null {
  const base = resolveSpecifier(file, specifier);
  for (const candidate of [base, `${base}.ts`, `${base}.tsx`, join(base, "index.ts"), join(base, "index.tsx")]) {
    if (existsSync(candidate) && statSync(candidate).isFile()) return candidate;
  }
  return null;
}

/** Every cycle in a directed graph, each reported once as a path. */
export function findCycles(graph: ReadonlyMap<string, readonly string[]>): string[][] {
  const state = new Map<string, "active" | "done">();
  const stack: string[] = [];
  const cycles: string[][] = [];
  const visit = (node: string): void => {
    state.set(node, "active");
    stack.push(node);
    for (const next of graph.get(node) ?? []) {
      if (state.get(next) === "active") cycles.push([...stack.slice(stack.indexOf(next)), next]);
      else if (!state.has(next)) visit(next);
    }
    stack.pop();
    state.set(node, "done");
  };
  for (const node of [...graph.keys()].sort()) if (!state.has(node)) visit(node);
  return cycles;
}

/**
 * Module graph of src/. Runtime edges only for files (type-only imports are
 * erased and cannot cycle at run time); the shared-segment graph uses every
 * edge of non-test files, type-only included, so segments stay layered.
 */
function moduleGraphs(): { files: Map<string, string[]>; segments: Map<string, string[]> } {
  const files = new Map<string, string[]>();
  const segments = new Map<string, Set<string>>();
  for (const file of walk(SRC)) {
    const from = relative(SRC, file).replace(/\\/g, "/");
    const runtime: string[] = [];
    // Tests are leaves; they may use test helpers of any segment.
    const segment = /\.test\.tsx?$/.test(file) ? null : locate(file);
    for (const edge of importEdges(readFileSync(file, "utf8"))) {
      const target = resolveFile(file, edge.specifier);
      if (!target) continue;
      const to = relative(SRC, target).replace(/\\/g, "/");
      if (!edge.typeOnly) runtime.push(to);
      const toSegment = locate(target);
      if (segment?.layer === "shared" && toSegment?.layer === "shared" && segment.slice !== toSegment.slice) {
        const key = `shared/${segment.slice}`;
        segments.set(key, (segments.get(key) ?? new Set()).add(`shared/${toSegment.slice}`));
      }
    }
    files.set(from, runtime);
  }
  return { files, segments: new Map([...segments].map(([key, value]) => [key, [...value]])) };
}

function resolveSpecifier(file: string, specifier: string): string {
  return specifier.startsWith("@/") ? join(SRC, specifier.slice(2)) : resolve(dirname(file), specifier);
}

const isPublicEntry = (rest: string[]) => rest.length === 0 || (rest.length === 1 && /^index(\.tsx?)?$/.test(rest[0] ?? ""));

export function violations(): string[] {
  const problems: string[] = [];
  for (const file of walk(SRC)) {
    const from = locate(file);
    if (!from) continue;
    // Test files and test helpers (testing/ directories, never imported by production code: see testOnlyImports) may deep-import.
    const isTest = isTestOnlyFile(file);
    for (const specifier of imports(readFileSync(file, "utf8"))) {
      const to = locate(resolveSpecifier(file, specifier));
      const where = `${relative(SRC, file)} → ${specifier}`;
      if (!to) continue;
      const rankFrom = LAYERS.indexOf(from.layer);
      const rankTo = LAYERS.indexOf(to.layer);
      if (rankTo > rankFrom) {
        problems.push(`upward import: ${where}`);
        continue;
      }
      const sameSlice = from.layer === to.layer && from.slice === to.slice;
      if (sameSlice || from.layer === "app" && to.layer === "app") continue;
      if (from.layer === to.layer && SLICED.has(to.layer)) {
        problems.push(`cross-slice import: ${where}`);
        continue;
      }
      if (from.layer === "shared" && to.layer === "shared") continue;
      if (!isTest && !isPublicEntry(to.rest)) problems.push(`deep import (use the slice's index.ts): ${where}`);
    }
  }
  return problems;
}

describe("feature-sliced layout", () => {
  it("has no upward, cross-slice or deep imports", () => {
    expect(violations()).toEqual([]);
  });

  it("has no runtime import cycle between modules", () => {
    expect(findCycles(moduleGraphs().files).map((cycle) => cycle.join(" → "))).toEqual([]);
  });

  it("has no dependency cycle between shared segments (type-only edges included)", () => {
    expect(findCycles(moduleGraphs().segments).map((cycle) => cycle.join(" → "))).toEqual([]);
  });

  it("production code imports no test helper or test library (every layer)", () => {
    expect(testOnlyImports()).toEqual([]);
  });

  it("recognizes test-only modules (self-check)", () => {
    for (const specifier of ["@/shared/lib/testing", "../lib/testing/dom", "./testing", "../testing/renderApp",
      "@testing-library/react", "@testing-library/user-event", "jsdom", "vitest", "vitest/config"]) {
      expect(isTestOnlySpecifier(specifier), specifier).toBe(true);
    }
    for (const specifier of ["@/shared/lib", "react", "./testingTools", "mobx", "../lib/format"]) {
      expect(isTestOnlySpecifier(specifier), specifier).toBe(false);
    }
    expect(isTestOnlyFile(join(SRC, "shared/lib/testing/dom.ts"))).toBe(true);
    expect(isTestOnlyFile(join(SRC, "app/testing/renderApp.tsx"))).toBe(true);
    expect(isTestOnlyFile(join(SRC, "app/layout/AppLayout.tsx"))).toBe(false);
    expect(allImportEdges('import { it } from "vitest";').map((edge) => edge.specifier)).toEqual(["vitest"]);
  });

  it("the cycle finder and import parser work (self-check)", () => {
    const graph = new Map([["a", ["b"]], ["b", ["c"]], ["c", ["a"]], ["d", ["a"]]]);
    expect(findCycles(graph)).toEqual([["a", "b", "c", "a"]]);
    expect(findCycles(new Map([["a", ["b"]], ["b", []]]))).toEqual([]);
    const source = [
      'import { a } from "./a";',
      'import type { B } from "./b";',
      'export { c } from "./c";',
      'export type { D } from "./d";',
      '// import { x } from "./commented";',
      '/* import { y } from "./block"; */',
      'const text = "import { z } from \'./in-string\'";',
      'const url = "http://example.test/*not-a-comment*/";',
      'import "./side-effect";',
      'const lazy = () => import("./lazy");',
      'import { e,',
      '  type F } from "./mixed";',
    ].join("\n");
    expect(importEdges(source)).toEqual([
      { specifier: "./a", typeOnly: false },
      { specifier: "./b", typeOnly: true },
      { specifier: "./c", typeOnly: false },
      { specifier: "./d", typeOnly: true },
      { specifier: "./mixed", typeOnly: false },
      { specifier: "./side-effect", typeOnly: false },
      { specifier: "./lazy", typeOnly: false },
    ]);
  });

  it("gives every slice and shared segment a public index.ts", () => {
    const missing: string[] = [];
    for (const layer of ["entities", "features", "widgets", "pages", "shared"]) {
      const dir = join(SRC, layer);
      for (const name of readdirSync(dir)) {
        const slice = join(dir, name);
        if (!statSync(slice).isDirectory()) continue;
        const slices = layer === "pages" && name === "admin"
          ? readdirSync(slice).map((child) => join(slice, child)).filter((child) => statSync(child).isDirectory())
          : [slice];
        for (const each of slices) if (!existsSync(join(each, "index.ts"))) missing.push(relative(SRC, each));
      }
    }
    expect(missing).toEqual([]);
  });

  it("detects a violation (self-check of the rule)", () => {
    expect(locate(join(SRC, "pages/admin/users/ui/AdminUsersPage.tsx"))).toEqual({ layer: "pages", slice: "admin/users", rest: ["ui", "AdminUsersPage.tsx"] });
    expect(locate(join(SRC, "shared/ui/Button.tsx"))).toEqual({ layer: "shared", slice: "ui", rest: ["Button.tsx"] });
    expect(isPublicEntry([])).toBe(true);
    expect(isPublicEntry(["model", "SessionStore"])).toBe(false);
  });
});
