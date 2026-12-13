import { LOCALES, loadLocale } from "./core";

/** Test-only: downloads every dictionary, for tests that render ru or zh synchronously. */
export function loadAllLocales(): Promise<void> {
  return Promise.all(LOCALES.map((locale) => loadLocale(locale))).then(() => undefined);
}
