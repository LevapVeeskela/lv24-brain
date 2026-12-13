export {
  DEFAULT_LOCALE, LOCALES, LOCALE_STORAGE_KEY, applyDocumentLocale, createLocaleRegistry, detectLocale, isLocale, isLocaleLoaded, loadLocale,
  normalizeLocale, persistLocale, selectPlural, pluralBlocks, messageParams, translate,
} from "./core";
export type { Locale, LocaleLoaders, LocaleRegistry, MessageKey, MessageParams } from "./core";
export { I18nProvider, useI18n } from "./I18nProvider";
export type { I18nValue } from "./I18nProvider";
