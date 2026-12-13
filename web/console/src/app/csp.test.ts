import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { assetProblems, classicScriptProblems, cspProblems, DOWNLOAD_CHUNK_ALLOWANCE } from "../../scripts/scan-build.mjs";

/**
 * The server sends: default-src 'self'; script-src 'self'; style-src 'self';
 * img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'.
 * The built output is scanned separately by `npm run test:build` (part of `npm run check`).
 */
const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "../..");

function sourceFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return name === "generated" || name === "testing" ? [] : sourceFiles(path);
    return /\.(tsx?|css)$/.test(name) && !/\.test\.tsx?$/.test(name) ? [path] : [];
  });
}

describe("Content-Security-Policy compatibility", () => {
  it("the source index.html has no inline script or style", () => {
    expect(cspProblems(readFileSync(join(ROOT, "index.html"), "utf8"))).toEqual([]);
  });

  it("the HTML checker catches violations", () => {
    expect(cspProblems("<script>alert(1)</script>")).toContain("inline <script>");
    expect(cspProblems('<div style="color:red"></div>')).toContain("style attribute");
    expect(cspProblems("<style>a{}</style>")).toContain("inline <style>");
    expect(cspProblems('<script type="module" src="https://cdn.example.test/x.js"></script>')).toContain(
      "script from another origin: https://cdn.example.test/x.js",
    );
    expect(cspProblems('<script type="module" crossorigin src="/assets/index-abc.js"></script>')).toEqual([]);
  });

  it("the asset checker catches violations and ignores comments and allowed library links", () => {
    expect(assetProblems("a.js", "x=new Function('y')")).toEqual(["a.js: new Function"]);
    expect(assetProblems("a.js", "eval('1')")).toEqual(["a.js: eval("]);
    // A URL that ends a sentence in a message is compared without the full stop; others still count.
    expect(assetProblems("vendor-x.js", "'see https://github.com/ungap/url-search-params.'")).toEqual([]);
    expect(assetProblems("vendor-x.js", "'see https://evil.example.test/x.'")).toEqual(["vendor-x.js: remote URL https://evil.example.test/x"]);
    expect(assetProblems("a.js", "u='blob:abc-123'")).toEqual(["a.js: blob: URL"]);
    expect(assetProblems("a.js", "u=URL.createObjectURL(b)")).toEqual(["a.js: blob: URL"]);
    expect(assetProblems("a.js", "schemes=[`about:`,`blob:`,`data:`]")).toEqual([]);
    expect(assetProblems("a.js", "base=`http://localhost`")).toEqual([]);
    expect(assetProblems("a.js", "base=`http://localhost:8080/x`")).toEqual(["a.js: remote URL http://localhost:8080/x"]);
    expect(assetProblems("a.js", "s.sheet.insertRule('a{}')")).toEqual(["a.js: insertRule-based style injection"]);
    expect(assetProblems("a.js", "fetch('https://evil.example.test/x')")).toEqual(["a.js: remote URL https://evil.example.test/x"]);
    expect(assetProblems("a.js", "x\n//# sourceMappingURL=a.js.map")).toEqual(["a.js: source-map reference"]);
    expect(assetProblems("a.js", "/*! licence https://example.test/LICENSE */ x.evaluate(1); y='https://react.dev/errors/1'")).toEqual([]);
    expect(assetProblems("a.css", "@import 'x.css';")).toEqual(["a.css: CSS @import"]);
    expect(assetProblems("a.js", "u='//evil.example.test/x'")).toEqual(["a.js: protocol-relative URL"]);
    expect(assetProblems("a.js", "s.startsWith('//')||s.startsWith(`//`)")).toEqual([]);
    expect(assetProblems("a.js", "new WebSocket('wss://example.test/s')")).toEqual(["a.js: WebSocket URL"]);
    expect(assetProblems("a.js", "new Worker(u)")).toEqual(["a.js: new Worker("]);
    expect(assetProblems("a.js", "importScripts(u)")).toEqual(["a.js: importScripts("]);
  });

  it("holds our chunks, not the vendor chunk, to the inline-style rules", () => {
    const styleCode = "d.createElement('style');e.style.cssText='color:red';e.setAttribute(\"style\",x)";
    expect(assetProblems("assets/index-abc.js", styleCode)).toEqual([
      'assets/index-abc.js: createElement("style")',
      "assets/index-abc.js: .cssText assignment",
      'assets/index-abc.js: setAttribute("style")',
    ]);
    expect(assetProblems("assets/vendor-abc.js", styleCode)).toEqual([]);
    expect(assetProblems("assets/index-abc.js", "if(e.style.cssText==='')x()")).toEqual([]);
    expect(assetProblems("assets/vendor-abc.js", "eval('1')")).toEqual(["assets/vendor-abc.js: eval("]);
  });

  it("source code uses no inline styles, raw HTML, eval or remote assets", () => {
    const offenders: string[] = [];
    for (const file of sourceFiles(join(ROOT, "src"))) {
      const text = readFileSync(file, "utf8");
      for (const [pattern, label] of [
        [/style=\{\{/, "inline style attribute"],
        [/dangerouslySetInnerHTML/, "raw HTML"],
        [/\beval\s*\(|new Function\s*\(/, "eval"],
        [/\.insertRule\s*\(/, "style injection"],
        [/@import\s+url\(\s*["']?https?:|url\(\s*["']?https?:/, "remote CSS asset"],
        [/(?:localStorage|sessionStorage)\.setItem\(\s*["'`](?!lv24-brain-console\.)/, "web storage outside preferences"],
      ] as const) {
        if (pattern.test(text)) offenders.push(`${file}: ${label}`);
      }
    }
    expect(offenders).toEqual([]);
  });

  it("allows a blob: URL only in the download chunk; a stray createObjectURL in any other chunk fails the scan", () => {
    const saved = "function s(e,t,n=c()){let r=n.createObjectURL(e);try{l(n.document,r,t)}finally{setTimeout(()=>n.revokeObjectURL(r),0)}}const c=()=>({createObjectURL:e=>URL.createObjectURL(e)});";
    expect(assetProblems("assets/download-Bx1y2Z3a.js", saved)).toEqual([]);
    expect(assetProblems("assets/download-Bx1y2Z3a.js", "u='blob:abc-123'")).toEqual(["assets/download-Bx1y2Z3a.js: blob: URL"]);
    expect(assetProblems("assets/index-abc.js", saved)).toEqual(["assets/index-abc.js: blob: URL"]);
    expect(assetProblems("assets/AdminAuditPage-abc.js", "let u=URL.createObjectURL(b)")).toEqual(["assets/AdminAuditPage-abc.js: blob: URL"]);
    expect(assetProblems("assets/vendor-download-abc.js", "URL.createObjectURL(b)")).toEqual(["assets/vendor-download-abc.js: blob: URL"]);
    expect(DOWNLOAD_CHUNK_ALLOWANCE.why.length).toBeGreaterThan(0);
  });

  // Any mention of the name counts: a call, URL["createObjectURL"], a destructuring, an alias.
  const OBJECT_URL = /createObjectURL/;

  it("the source scan catches every form of reaching createObjectURL", () => {
    for (const form of ["URL.createObjectURL(b)", 'URL["createObjectURL"](b)', "URL['createObjectURL'](b)", "const { createObjectURL } = URL;",
      "const make = URL.createObjectURL.bind(URL);", "window.URL?.createObjectURL?.(b)"]) {
      expect(OBJECT_URL.test(form), form).toBe(true);
    }
  });

  it("only shared/lib/download.ts reaches URL.createObjectURL in the sources", () => {
    const callers = sourceFiles(join(ROOT, "src"))
      .filter((file) => OBJECT_URL.test(readFileSync(file, "utf8")))
      .map((file) => file.slice(ROOT.length + 1).replace(/\\/g, "/"));
    expect(callers).toEqual(["src/shared/lib/download.ts"]);
  });
});

describe("theme boot script in the built index.html (scan-build)", () => {
  const boot = '<script src="/assets/theme-boot-AbC1.js"></script>';
  const entry = '<script type="module" crossorigin src="/assets/index-x.js"></script>';
  const tiny = () => "document.documentElement.setAttribute('data-theme','dark');";

  it("accepts one small theme boot before the module entry", () => {
    expect(classicScriptProblems(`<head>${boot}${entry}</head>`, tiny)).toEqual([]);
  });

  it("reports any other classic script, a missing or repeated boot, a late or large one", () => {
    expect(classicScriptProblems(`<head>${boot}<script src="/assets/x.js"></script>${entry}</head>`, tiny)).toContain("classic script other than the theme boot: /assets/x.js");
    expect(classicScriptProblems(`<head>${entry}</head>`, tiny)).toContain("theme boot script missing");
    expect(classicScriptProblems(`<head>${boot}${boot}${entry}</head>`, tiny)).toContain("theme boot script repeated");
    expect(classicScriptProblems(`<head>${entry}${boot}</head>`, tiny)).toContain("theme boot script after a module script");
    expect(classicScriptProblems(`<head>${boot}${entry}</head>`, () => "x".repeat(2000))[0]).toMatch(/2000 bytes/);
    expect(classicScriptProblems(`<head>${boot}${entry}</head>`, () => "fetch('/v1/x')")).toContain("theme boot script does more than set the theme");
    expect(classicScriptProblems(`<head>${boot}${entry}</head>`, () => null)[0]).toMatch(/is missing/);
  });
});
