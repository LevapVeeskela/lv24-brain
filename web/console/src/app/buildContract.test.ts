import { existsSync, mkdirSync, mkdtempSync, readdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, parse, resolve } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import {
  BUILD_MARKER, KEEP_FILE, cleanDist, realKey, resolveOutDir, unsafeOutDirReason, writeBuildMarker,
} from "../../scripts/out-dir.mjs";

const scratch: string[] = [];
afterEach(() => {
  for (const dir of scratch.splice(0)) rmSync(dir, { recursive: true, force: true });
});
const temp = () => {
  const dir = mkdtempSync(join(tmpdir(), "console-dist-"));
  scratch.push(dir);
  return dir;
};

/**
 * A fake repository in a temp directory: web/console (package.json, scripts/),
 * internal/adapters/webconsole (placeholder.html, dist/.keep) and docs/.
 */
function fakeRepository() {
  const repositoryRoot = temp();
  const consoleRoot = join(repositoryRoot, "web", "console");
  const webconsole = join(repositoryRoot, "internal", "adapters", "webconsole");
  const defaultOutDir = join(webconsole, "dist");
  mkdirSync(join(consoleRoot, "scripts"), { recursive: true });
  mkdirSync(defaultOutDir, { recursive: true });
  mkdirSync(join(repositoryRoot, "docs"));
  writeFileSync(join(consoleRoot, "package.json"), "{}");
  writeFileSync(join(consoleRoot, "scripts", "clean-dist.mjs"), "x");
  writeFileSync(join(webconsole, "placeholder.html"), "<p>placeholder</p>");
  writeFileSync(join(webconsole, "webconsole.go"), "package webconsole");
  writeFileSync(join(defaultOutDir, KEEP_FILE), "");
  writeFileSync(join(repositoryRoot, "docs", "index.html"), "doc");
  writeFileSync(join(repositoryRoot, "docs", "diagram.svg"), "svg");
  return { repositoryRoot, consoleRoot, defaultOutDir, webconsole };
}

/** Files a build writes. */
function fakeBuild(dir: string): void {
  writeFileSync(join(dir, "index.html"), "x");
  mkdirSync(join(dir, "assets"), { recursive: true });
  writeFileSync(join(dir, "assets", "a.js"), "x");
}

describe("build output contract with the Go side", () => {
  it("defaults to internal/adapters/webconsole/dist and honours BRAIN_CONSOLE_OUT_DIR", () => {
    expect(resolveOutDir({}).replace(/\\/g, "/")).toMatch(/\/internal\/adapters\/webconsole\/dist$/);
    const custom = temp();
    expect(resolveOutDir({ BRAIN_CONSOLE_OUT_DIR: custom })).toBe(resolve(custom));
    expect(resolveOutDir({ BRAIN_CONSOLE_OUT_DIR: "  " })).toBe(resolveOutDir({}));
  });

  it("the real default output directory is accepted", () => {
    expect(unsafeOutDirReason(resolveOutDir({}))).toBeNull();
  });

  it("cleans the default output directory: build output and the marker go, .keep and other files stay", () => {
    const roots = fakeRepository();
    const dir = roots.defaultOutDir;
    fakeBuild(dir);
    mkdirSync(join(dir, ".vite"));
    writeFileSync(join(dir, "notes.md"), "x");
    writeBuildMarker(dir);
    const removed = cleanDist(dir, roots);
    expect(removed.slice(0, -1).sort()).toEqual([".vite", "assets", "index.html"]);
    expect(removed.at(-1)).toBe(BUILD_MARKER);
    expect(readdirSync(dir).sort()).toEqual([KEEP_FILE, "notes.md"]);
  });

  it("allows a missing or empty directory (first Docker build) and one marked by an earlier build", () => {
    const roots = fakeRepository();
    const missing = join(roots.repositoryRoot, "out", "console");
    expect(cleanDist(missing, roots)).toEqual([]);
    expect(existsSync(missing)).toBe(true);
    expect(existsSync(join(missing, KEEP_FILE))).toBe(false);
    fakeBuild(missing);
    writeBuildMarker(missing);
    writeFileSync(join(missing, "keep-me.md"), "x");
    expect(cleanDist(missing, roots)).toContain("index.html");
    expect(readdirSync(missing)).toEqual(["keep-me.md"]);
    const onlyKeep = join(roots.repositoryRoot, "only-keep");
    mkdirSync(onlyKeep);
    writeFileSync(join(onlyKeep, KEEP_FILE), "");
    expect(unsafeOutDirReason(onlyKeep, roots)).toBeNull();
  });

  const refused: Array<[string, (r: ReturnType<typeof fakeRepository>) => string, RegExp]> = [
    ["internal/adapters/webconsole (placeholder.html)", (r) => r.webconsole, /holds no \.brain-console-build/],
    ["web/console/scripts", (r) => join(r.consoleRoot, "scripts"), /holds no \.brain-console-build/],
    ["docs", (r) => join(r.repositoryRoot, "docs"), /holds no \.brain-console-build/],
    ["the console root", (r) => r.consoleRoot, /web\/console or one of its ancestors/],
    ["the web directory", (r) => join(r.consoleRoot, ".."), /web\/console or one of its ancestors/],
    ["the repository root", (r) => r.repositoryRoot, /repository root/],
    ["a filesystem root", (r) => parse(r.repositoryRoot).root, /filesystem root/],
  ];

  it.each(refused)("refuses %s and deletes nothing", (_name, pick, reason) => {
    const roots = fakeRepository();
    const dir = pick(roots);
    expect(unsafeOutDirReason(dir, roots)?.replace(/\\/g, "/")).toMatch(reason);
    if (dir === parse(dir).root) return;
    const before = readdirSync(dir).sort();
    expect(() => cleanDist(dir, roots)).toThrow(/refusing/);
    expect(readdirSync(dir).sort()).toEqual(before);
  });

  it("refuses a directory of unrelated files without a marker", () => {
    const roots = fakeRepository();
    const dir = join(roots.repositoryRoot, "home-folder");
    mkdirSync(dir);
    writeFileSync(join(dir, "photo.png"), "x");
    writeFileSync(join(dir, "notes.txt"), "x");
    expect(() => cleanDist(dir, roots)).toThrow(/holds no \.brain-console-build/);
    expect(readdirSync(dir).sort()).toEqual(["notes.txt", "photo.png"]);
  });

  it.each(["package.json", ".git", "go.mod"])("refuses a directory that contains %s, even when marked", (marker) => {
    const roots = fakeRepository();
    const dir = join(roots.repositoryRoot, "elsewhere");
    mkdirSync(dir);
    if (marker === ".git") mkdirSync(join(dir, marker));
    else writeFileSync(join(dir, marker), "");
    writeBuildMarker(dir);
    writeFileSync(join(dir, "index.html"), "keep me");
    expect(() => cleanDist(dir, roots)).toThrow(`it contains ${marker}`);
    expect(existsSync(join(dir, "index.html"))).toBe(true);
  });

  it("compares real paths: a junction or symlink cannot disguise the repository or web/console", (context) => {
    const roots = fakeRepository();
    const links = temp();
    const toRepository = join(links, "repo-link");
    const toConsole = join(links, "console-link");
    try {
      symlinkSync(roots.repositoryRoot, toRepository, "junction");
      symlinkSync(roots.consoleRoot, toConsole, "junction");
    } catch (error) {
      context.skip(`this platform refused to create a junction or symlink: ${String(error)}`);
      return;
    }
    expect(realKey(toRepository)).toBe(realKey(roots.repositoryRoot));
    expect(unsafeOutDirReason(toRepository, roots)).toMatch(/repository root/);
    expect(unsafeOutDirReason(toConsole, roots)?.replace(/\\/g, "/")).toMatch(/web\/console/);
    expect(realKey(join(toRepository, "not-yet", "dist"))).toBe(realKey(join(roots.repositoryRoot, "not-yet", "dist")));
  });
});
