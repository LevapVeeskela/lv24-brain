import { en, type MessageKey, type MessageParams, type Messages } from "./messages/en";
import { STORAGE_KEYS, browserStorage, type PreferenceStorage } from "../storage";

export const LOCALES = ["en", "ru", "zh"] as const;
export type Locale = (typeof LOCALES)[number];

export const DEFAULT_LOCALE: Locale = "en";
export const LOCALE_STORAGE_KEY = STORAGE_KEYS.locale;

/** Downloads of the languages other than en. */
export type LocaleLoaders = Record<Exclude<Locale, "en">, () => Promise<Messages>>;

export interface LocaleRegistry {
  /** The dictionary of a language, if it is in memory. */
  get(locale: Locale): Messages | undefined;
  /** Whether the language can be shown at once (no download). */
  isLoaded(locale: Locale): boolean;
  /**
   * Fetches a language once; concurrent calls share the request. A failure
   * rejects and is forgotten, so a later call tries again.
   */
  load(locale: Locale): Promise<void>;
  /**
   * The message in `locale`, or the en text while that language is not in
   * memory or lacks the key. Plurals follow the language the text is in, so an
   * en fallback never gets Russian forms ("21 file").
   */
  translate(locale: Locale, key: MessageKey, params?: MessageParams): string;
}

export function createLocaleRegistry(loaders: LocaleLoaders): LocaleRegistry {
  const loaded = new Map<Locale, Messages>([["en", en]]);
  const loading = new Map<Locale, Promise<void>>();
  return {
    get: (locale) => loaded.get(locale),
    translate(locale, key, params) {
      const own = loaded.get(locale)?.[key];
      const text = own ?? en[key];
      return params ? selectPlural(own === undefined ? "en" : locale, text, params) : text;
    },
    isLoaded: (locale) => loaded.has(locale),
    load(locale) {
      if (locale === "en" || loaded.has(locale)) return Promise.resolve();
      const pending = loading.get(locale);
      if (pending) return pending;
      const request = loaders[locale]()
        .then((messages) => { loaded.set(locale, messages); })
        .finally(() => { loading.delete(locale); });
      loading.set(locale, request);
      return request;
    },
  };
}

/**
 * Dictionaries. en is in the start bundle: it is the source of the keys and
 * the fallback for a missing one, so a failed download of another language
 * never leaves a key on screen. ru and zh are separate chunks (hashed files
 * of the same origin, so the CSP stays `script-src 'self'`), fetched on
 * first use and kept for the page's life.
 */
const registry = createLocaleRegistry({
  ru: () => import("./messages/ru").then((module) => module.ru),
  zh: () => import("./messages/zh").then((module) => module.zh),
});

export const isLocaleLoaded = (locale: Locale): boolean => registry.isLoaded(locale);
export const loadLocale = (locale: Locale): Promise<void> => registry.load(locale);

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
  return registry.translate(locale, key, params);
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

