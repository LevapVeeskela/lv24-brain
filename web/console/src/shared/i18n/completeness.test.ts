import { describe, expect, it } from "vitest";
import { messageParams, pluralBlocks } from "./core";

/**
 * Per-part completeness of ru and zh against en. Each message part exports
 * `<name>En`, `<name>Ru` and `<name>Zh`; ru and zh live next to en or in
 * `parts/ru/` and `parts/zh/` (the per-locale chunks). The merged
 * dictionaries are checked in i18n.test.ts; this file names the part a
 * problem is in and catches a key that two parts define.
 *
 * Not caught by the verbatim rule: a translation that keeps a short English
 * word or abbreviation (under three Latin letters, or in the allowlist), and
 * English mixed into an otherwise translated string ("Открыть record"); only a
 * value identical to en is reported. Reviewers read ru and zh for that.
 */
type Dictionary = Record<string, string>;
type Language = "en" | "ru" | "zh";

const modules = import.meta.glob<Record<string, unknown>>("./messages/parts/**/*.ts", { eager: true });

/** Values that are the same in every language: brand, abbreviations, formats and language names. */
const VERBATIM_ALLOWED = new Set(["LV24 Brain", "English", "Русский", "中文"]);

function collectParts(): Map<string, Partial<Record<Language, Dictionary>>> {
  const parts = new Map<string, Partial<Record<Language, Dictionary>>>();
  for (const exports of Object.values(modules)) {
    for (const [name, value] of Object.entries(exports)) {
      const match = /^(\w+?)(En|Ru|Zh)$/.exec(name);
      if (!match || typeof value !== "object" || value === null) continue;
      const [, part = "", suffix = ""] = match;
      const language = suffix.toLowerCase() as Language;
      parts.set(part, { ...parts.get(part), [language]: value as Dictionary });
    }
  }
  return parts;
}

const parts = collectParts();
const pluralCategories = (language: Language) => new Set(new Intl.PluralRules(language).resolvedOptions().pluralCategories);
const hasProse = (text: string) => /\p{Script=Latin}{3,}/u.test(text.replace(/\{\w+\}/g, "").replace(/\{\w+, plural,.*\}/su, ""));

/** Whether exact branches (`=1`) cover every integer 0…1000 the locale puts in `form` (en "one" is only 1). */
function coveredByExact(language: Language, form: string, forms: string[]): boolean {
  const exact = new Set(forms.filter((f) => f.startsWith("=")).map((f) => Number(f.slice(1))));
  if (exact.size === 0) return false;
  const rules = new Intl.PluralRules(language);
  for (let n = 0; n <= 1000; n += 1) if (rules.select(n) === form && !exact.has(n)) return false;
  return true;
}

function pluralProblems(language: Language, template: string): string[] {
  const required = pluralCategories(language);
  const problems: string[] = [];
  for (const block of pluralBlocks(template)) {
    const forms = [...block.branches.keys()];
    const numberOnly = forms.length === 1 && block.branches.get("other")?.trim() === "#";
    if (!block.branches.has("other")) problems.push(`plural ${block.param} has no other`);
    if (!numberOnly) for (const form of required) if (!block.branches.has(form) && !coveredByExact(language, form, forms)) problems.push(`plural ${block.param} lacks ${form}`);
    for (const form of forms) if (!form.startsWith("=") && !required.has(form as Intl.LDMLPluralRule)) problems.push(`plural ${block.param} has ${form}, which ${language} does not use`);
  }
  if ((template.match(/plural,/g) ?? []).length !== pluralBlocks(template).length) problems.push("plural does not parse");
  return problems;
}

function partProblems(part: string, dictionaries: Partial<Record<Language, Dictionary>>): string[] {
  const en = dictionaries.en;
  if (!en) return [`${part}: no en`];
  const problems: string[] = [];
  for (const problem of Object.entries(en).flatMap(([key, text]) => pluralProblems("en", text).map((p) => `${part} en ${key}: ${p}`))) problems.push(problem);
  for (const language of ["ru", "zh"] as const) {
    const translated = dictionaries[language];
    if (!translated) {
      problems.push(`${part}: no ${language}`);
      continue;
    }
    for (const key of Object.keys(en)) if (!(key in translated)) problems.push(`${part} ${language} ${key}: missing`);
    for (const key of Object.keys(translated)) if (!(key in en)) problems.push(`${part} ${language} ${key}: extra`);
    for (const [key, text] of Object.entries(translated)) {
      const source = en[key];
      if (source === undefined) continue;
      if (text.trim() === "") problems.push(`${part} ${language} ${key}: empty`);
      const plurals = (template: string) => [...new Set(pluralBlocks(template).map((block) => block.param))].sort().join(",");
      if (plurals(text) !== plurals(source)) problems.push(`${part} ${language} ${key}: plural parameters ${plurals(text) || "none"} instead of ${plurals(source) || "none"}`);
      if (messageParams(text).join(",") !== messageParams(source).join(",")) problems.push(`${part} ${language} ${key}: arguments ${messageParams(text).join(",")} instead of ${messageParams(source).join(",")}`);
      for (const p of pluralProblems(language, text)) problems.push(`${part} ${language} ${key}: ${p}`);
      if (text === source && hasProse(source) && !VERBATIM_ALLOWED.has(source)) problems.push(`${part} ${language} ${key}: en text verbatim`);
    }
  }
  return problems;
}

describe("message parts completeness", () => {
  it("finds every part with en, ru and zh", () => {
    expect(parts.size).toBeGreaterThanOrEqual(27);
    for (const [part, dictionaries] of parts) expect(Object.keys(dictionaries).sort(), part).toEqual(["en", "ru", "zh"]);
  });

  it("gives ru and zh the keys, arguments and plural forms of en and translates every prose value", () => {
    const problems = [...parts].flatMap(([part, dictionaries]) => partProblems(part, dictionaries));
    expect(problems).toEqual([]);
  });

  it("defines every key in one part only", () => {
    const owner = new Map<string, string>();
    const duplicates: string[] = [];
    for (const [part, { en = {} }] of parts) {
      for (const key of Object.keys(en)) {
        const first = owner.get(key);
        if (first) duplicates.push(`${key}: ${first} and ${part}`);
        else owner.set(key, part);
      }
    }
    expect(duplicates).toEqual([]);
  });

  it("detects each kind of problem (self-test)", () => {
    const problems = partProblems("sample", {
      en: { "s.a": "Open {name}", "s.b": "{count, plural, one {# file} other {# files}}", "s.c": "Close", "s.d": "Save", "s.e": "{n, plural, =1 {One node} other {# nodes}}", "s.f": "{count, plural, one {# file} other {# files}}" },
      ru: { "s.a": "Открыть {title}", "s.b": "{count, plural, one {# файл} other {# файлов}}", "s.c": "Close", "s.x": "Лишний", "s.e": "{n, plural, =1 {Один узел} other {# узлов}}", "s.f": "Файлов: {count}" },
      zh: { "s.a": "打开 {name}", "s.b": "{count, plural, one {# 个} other {# 个文件}}", "s.c": "关闭", "s.d": "保存", "s.e": "{n, plural, other {# 个节点}}", "s.f": "{count, plural, other {# 个文件}}" },
    });
    expect(problems).toEqual(expect.arrayContaining([
      "sample ru s.d: missing",
      "sample ru s.x: extra",
      "sample ru s.a: arguments title instead of name",
      "sample ru s.b: plural count lacks few",
      "sample ru s.b: plural count lacks many",
      "sample ru s.c: en text verbatim",
      "sample zh s.b: plural count has one, which zh does not use",
      // =1 covers en "one" (only the number 1), not ru "one" (1, 21, 31 …).
      "sample ru s.e: plural n lacks one",
      // A translation that drops the plural block keeps the parameter but not the plural.
      "sample ru s.f: plural parameters none instead of count",
    ]));
    expect(problems.filter((problem) => problem.startsWith("sample en ") || problem.startsWith("sample zh s.e") || problem.startsWith("sample zh s.f"))).toEqual([]);
  });
});
