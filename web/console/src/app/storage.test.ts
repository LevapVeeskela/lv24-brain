import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { stripComments } from "./architecture.test";

/**
 * S5 acceptance 6: no token in web storage or a readable cookie. Only
 * shared/storage may touch web storage (language and theme). Nothing may
 * use a cookie, IndexedDB, Cache Storage, `window.name` or history state as
 * a store; routing goes through react-router, never `history` directly.
 */
const SRC = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const FORBIDDEN = new RegExp([
  String.raw`\b(?:localStorage|sessionStorage)\b`,
  // Computed access: window["local" + "Storage"], globalThis[name + "Storage"].
  String.raw`\b(?:window|globalThis|self)\s*\[[^\]]*Storage`,
  String.raw`\bdocument\s*\.\s*cookie\b`,
  String.raw`\bdocument\s*\[[^\]]*cookie`,
  String.raw`\bcookieStore\b`,
  String.raw`\bindexedDB\b`,
  String.raw`\bopenDatabase\b`,
  String.raw`\bcaches\b`,
  String.raw`\bwindow\s*\.\s*name\b`,
  String.raw`\bhistory\s*\.\s*(?:state|pushState|replaceState)\b`,
].join("|"));

function productionFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return name === "testing" || name === "generated" ? [] : productionFiles(path);
    return /\.(ts|tsx)$/.test(name) && !/\.test\.tsx?$/.test(name) && !name.endsWith(".d.ts") ? [path] : [];
  });
}

export function storageUses(files: readonly string[], read: (file: string) => string): string[] {
  return files.filter((file) => {
    const path = relative(SRC, file).replaceAll("\\", "/");
    return !path.startsWith("shared/storage/") && FORBIDDEN.test(stripComments(read(file)));
  }).map((file) => relative(SRC, file).replaceAll("\\", "/"));
}

describe("web storage and cookies", () => {
  it("only shared/storage touches web storage; no other browser store is used", () => {
    expect(storageUses(productionFiles(SRC), (file) => readFileSync(file, "utf8"))).toEqual([]);
  });

  it("the check catches each form (self-check)", () => {
    const sources: Record<string, string> = {
      [join(SRC, "entities/x/a.ts")]: "localStorage.setItem('t', token);",
      [join(SRC, "pages/y/b.ts")]: "window.sessionStorage.getItem('t');",
      [join(SRC, "app/c.ts")]: "const all = document.cookie;",
      [join(SRC, "app/d.ts")]: "// localStorage in a comment only",
      [join(SRC, "shared/storage/e.ts")]: "localStorage.getItem('lv24-brain-console.locale');",
      [join(SRC, "app/f.ts")]: "window['local' + 'Storage'].setItem('t', token);",
      [join(SRC, "app/g.ts")]: "globalThis[kind + \"Storage\"].getItem('t');",
      [join(SRC, "app/h.ts")]: "document['cookie'] = 't=' + token;",
      [join(SRC, "app/i.ts")]: "const db = indexedDB.open('tokens');",
      [join(SRC, "app/j.ts")]: "await caches.open('t');",
      [join(SRC, "app/k.ts")]: "window.name = token;",
      [join(SRC, "app/l.ts")]: "history.pushState({ token }, '');",
      [join(SRC, "app/m.ts")]: "const saved = history.state;",
      [join(SRC, "app/n.ts")]: "const name = user.name; const story = history; navigate('/');",
    };
    expect(storageUses(Object.keys(sources), (file) => sources[file] ?? "")).toEqual([
      "entities/x/a.ts", "pages/y/b.ts", "app/c.ts", "app/f.ts", "app/g.ts", "app/h.ts",
      "app/i.ts", "app/j.ts", "app/k.ts", "app/l.ts", "app/m.ts",
    ]);
  });
});
