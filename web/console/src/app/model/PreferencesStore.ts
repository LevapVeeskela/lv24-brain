import { makeAutoObservable } from "mobx";
import { applyDocumentLocale, detectLocale, persistLocale, type Locale } from "@/shared/i18n";
import { applyTheme, detectTheme, persistTheme, type ThemePreference } from "@/shared/lib";
import { browserStorage, type PreferenceStorage } from "@/shared/storage";

type Root = Pick<HTMLElement, "lang" | "setAttribute">;

/**
 * Language and theme: the only state the console keeps in web storage.
 * Applies `<html lang>` and `<html data-theme>` on every change.
 */
export class PreferencesStore {
  locale: Locale;
  theme: ThemePreference;

  constructor(
    private readonly storage: PreferenceStorage | null = browserStorage(),
    private readonly root: Root | null = typeof document === "undefined" ? null : document.documentElement,
    language?: string,
  ) {
    this.locale = language === undefined ? detectLocale(storage) : detectLocale(storage, language);
    this.theme = detectTheme(storage);
    makeAutoObservable<PreferencesStore, "storage" | "root">(this, { storage: false, root: false }, { autoBind: true });
    applyDocumentLocale(this.locale, root);
    applyTheme(this.theme, root);
  }

  setLocale(locale: Locale): void {
    this.locale = locale;
    persistLocale(locale, this.storage);
    applyDocumentLocale(locale, this.root);
  }

  setTheme(theme: ThemePreference): void {
    this.theme = theme;
    persistTheme(theme, this.storage);
    applyTheme(theme, this.root);
  }
}
