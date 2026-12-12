import { en, type MessageKey, type MessageParams } from "./messages/en";
import { ru } from "./messages/ru";
import { zh } from "./messages/zh";
import { STORAGE_KEYS, browserStorage, type PreferenceStorage } from "../storage";

export const LOCALES = ["en", "ru", "zh"] as const;
export type Locale = (typeof LOCALES)[number];

export const DEFAULT_LOCALE: Locale = "en";
export const LOCALE_STORAGE_KEY = STORAGE_KEYS.locale;

export const dictionaries = { en, ru, zh } satisfies Record<Locale, object>;

export function isLocale(value: unknown): value is Locale {
  return value === "en" || value === "ru" || value === "zh";
}

/** Map a BCP-47 tag such as ru-RU or zh-Hans-CN to one of our locales. */
export function normalizeLocale(tag: string | null | undefined): Locale | null {
  if (!tag) return null;
  const base = tag.trim().toLowerCase().split(/[-_]/)[0];
  return isLocale(base) ? base : null;
}

/** A branch body: text, `{param}` placeholders and `'#'` (a literal #); no other braces. */
const BODY = String.raw`(?:[^{}]|\{\w+\})*`;
const PLURAL_SOURCE = String.raw`\{(\w+), plural,((?:\s*[=\w]+ \{${BODY}\})+)\s*\}`;
/** One pass over a message: a plural block, or a plain `{param}` placeholder. */
const TOKEN = new RegExp(`${PLURAL_SOURCE}|\\{(\\w+)\\}`, "g");
const PLURAL = new RegExp(PLURAL_SOURCE, "g");
const BRANCH = new RegExp(String.raw`([=\w]+) \{(${BODY})\}`, "g");
/** Inside a chosen branch: `'#'` (literal), `#` (the number) or `{param}`. */
const BRANCH_TOKEN = /'#'|#|\{(\w+)\}/g;

export interface PluralBlock {
  param: string;
  /** Branch selector (`one`, `few`, `=0`, …) to its body. */
  branches: ReadonlyMap<string, string>;
}

/** The plural blocks of a message, for checks over the dictionaries. */
export function pluralBlocks(template: string): PluralBlock[] {
  return [...template.matchAll(PLURAL)].map((match) => ({
    param: match[1] ?? "",
    branches: new Map([...(match[2] ?? "").matchAll(BRANCH)].map((branch) => [branch[1] ?? "", branch[2] ?? ""])),
  }));
}

/** Every parameter a message reads: plural parameters and all `{param}` placeholders, also inside branches. */
export function messageParams(template: string): string[] {
  const names = new Set<string>();
  for (const block of pluralBlocks(template)) {
    names.add(block.param);
    for (const body of block.branches.values()) for (const match of body.matchAll(/\{(\w+)\}/g)) names.add(match[1] ?? "");
  }
  for (const match of template.replace(PLURAL, "").matchAll(/\{(\w+)\}/g)) names.add(match[1] ?? "");
  return [...names].sort();
}

const pluralRules = new Map<Locale, Intl.PluralRules>();
const numberFormats = new Map<Locale, Intl.NumberFormat>();

function cached<T>(cache: Map<Locale, T>, locale: Locale, create: () => T): T {
  let value = cache.get(locale);
  if (value === undefined) {
    value = create();
    cache.set(locale, value);
  }
  return value;
}

const paramText = (params: MessageParams, name: string, match: string): string => {
  const value = params[name];
  return value === undefined ? match : String(value);
};

function renderPlural(locale: Locale, match: string, name: string, body: string, params: MessageParams): string {
  const value = params[name];
  if (typeof value !== "number" || !Number.isFinite(value)) return match;
  const branches = new Map([...body.matchAll(BRANCH)].map((branch) => [branch[1] ?? "", branch[2] ?? ""]));
  const rules = cached(pluralRules, locale, () => new Intl.PluralRules(locale));
  // Every plural message has an `other` branch (a dictionary test enforces it).
  const chosen = branches.get(`=${value}`) ?? branches.get(rules.select(value)) ?? branches.get("other") ?? "";
  const number = cached(numberFormats, locale, () => new Intl.NumberFormat(locale)).format(value);
  return chosen.replace(BRANCH_TOKEN, (token, param: string | undefined) => {
    if (token === "'#'") return "#";
    if (token === "#") return number;
    return paramText(params, param ?? "", token);
  });
}

/**
 * Renders a message in one pass. Plain `{param}` placeholders are replaced by
 * the parameter. A plural block `{count, plural, =0 {none} one {# record}
 * other {# records of {owner}}}` picks its branch by an exact `=N` selector,
 * then the locale's `Intl.PluralRules` category, then `other` (required);
 * in the branch `#` is the number in the locale's format, `'#'` a literal
 * #, and `{param}` placeholders are replaced. Parameter values are inserted
 * as text and never parsed again. A non-numeric plural parameter leaves the
 * block as written.
 */
export function selectPlural(locale: Locale, template: string, params: MessageParams): string {
  return template.replace(TOKEN, (match, name: string | undefined, body: string | undefined, plain: string | undefined) =>
    name !== undefined && body !== undefined ? renderPlural(locale, match, name, body, params) : paramText(params, plain ?? "", match));
}

export function translate(locale: Locale, key: MessageKey, params?: MessageParams): string {
  const raw = dictionaries[locale][key] ?? en[key];
  return params ? selectPlural(locale, raw, params) : raw;
}

function browserLanguage(): string | undefined {
  if (typeof navigator === "undefined") return undefined;
  return navigator.languages?.[0] ?? navigator.language;
}

export function detectLocale(
  storage: PreferenceStorage | null = browserStorage(),
  language: string | undefined = browserLanguage(),
): Locale {
  try {
    const stored = normalizeLocale(storage?.getItem(LOCALE_STORAGE_KEY));
    if (stored) return stored;
  } catch {
    // A locked-down storage backend must not break the UI.
  }
  return normalizeLocale(language) ?? DEFAULT_LOCALE;
}

export function persistLocale(locale: Locale, storage: PreferenceStorage | null = browserStorage()): void {
  try {
    storage?.setItem(LOCALE_STORAGE_KEY, locale);
  } catch {
    // The UI still switches for this session.
  }
}

/** Sets `<html lang>`; `root` is injectable for tests. */
export function applyDocumentLocale(
  locale: Locale,
  root: Pick<HTMLElement, "lang"> | null = typeof document === "undefined" ? null : document.documentElement,
): void {
  if (root) root.lang = locale;
}

export type { MessageKey, MessageParams };

