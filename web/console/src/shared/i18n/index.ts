export {
  DEFAULT_LOCALE, LOCALES, LOCALE_STORAGE_KEY, applyDocumentLocale, detectLocale, dictionaries, isLocale,
  normalizeLocale, persistLocale, translate,
} from "./core";
export type { Locale, MessageKey, MessageParams } from "./core";
export { I18nProvider, useI18n } from "./I18nProvider";
export type { I18nValue } from "./I18nProvider";
