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

export function translate(locale: Locale, key: MessageKey, params?: MessageParams): string {
  const template = dictionaries[locale][key] ?? en[key];
  if (!params) return template;
  return template.replace(/\{(\w+)\}/g, (match, name: string) => {
    const value = params[name];
    return value === undefined ? match : String(value);
  });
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

