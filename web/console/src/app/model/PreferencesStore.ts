import { makeAutoObservable, runInAction } from "mobx";
import { DEFAULT_LOCALE, applyDocumentLocale, detectLocale, isLocaleLoaded, loadLocale, persistLocale, type Locale, type LocaleRegistry } from "@/shared/i18n";
import { applyTheme, detectTheme, persistTheme, type ThemePreference } from "@/shared/lib";
import { browserStorage, type PreferenceStorage } from "@/shared/storage";

type Root = Pick<HTMLElement, "lang" | "setAttribute">;
type Dictionaries = Pick<LocaleRegistry, "isLoaded" | "load">;

const DICTIONARIES: Dictionaries = { isLoaded: isLocaleLoaded, load: loadLocale };

/** The first render waits this long for the stored language, then starts in en. */
export const START_TIMEOUT_MS = 3000;

/**
 * Language and theme: the only state the console keeps in web storage.
 * Applies `<html lang>` and `<html data-theme>` on every change.
 *
 * A language other than en is downloaded before it is shown: `ready()`
 * loads the stored or detected one before the first render (no flash of
 * keys or of English), `setLocale` keeps the current language on screen
 * until the new one has arrived. The last choice wins when two switches
 * overlap; a failed download keeps the current language and sets
 * `localeFailed` for the switch to explain.
 */
export class PreferencesStore {
  /** The language on screen. */
  locale: Locale;
  /** The language being downloaded after a switch, or null. */
  pendingLocale: Locale | null = null;
  /** The language whose download failed last, or null. */
  localeFailed: Locale | null = null;
  theme: ThemePreference;
  #wanted: Locale;
  #request = 0;

  constructor(
    private readonly storage: PreferenceStorage | null = browserStorage(),
    private readonly root: Root | null = typeof document === "undefined" ? null : document.documentElement,
    language?: string,
    private readonly dictionaries: Dictionaries = DICTIONARIES,
  ) {
    this.#wanted = language === undefined ? detectLocale(storage) : detectLocale(storage, language);
    this.locale = dictionaries.isLoaded(this.#wanted) ? this.#wanted : DEFAULT_LOCALE;
    this.theme = detectTheme(storage);
    makeAutoObservable<PreferencesStore, "storage" | "root" | "dictionaries">(this, { storage: false, root: false, dictionaries: false }, { autoBind: true });
    applyDocumentLocale(this.locale, root);
    applyTheme(this.theme, root);
  }

  /** Downloads the stored or detected language; render after it settles. A failure leaves en. */
  async ready(): Promise<void> {
    if (this.locale === this.#wanted) return;
    await this.#switch(this.#wanted, false);
  }

  /**
   * Settles when the stored or detected language is on screen, or after
   * `timeoutMs` (a stalled connection must not keep the page blank). The
   * download goes on: a late arrival switches to it (the stored choice is
   * kept as it is), a late failure sets `localeFailed`; a switch made in the
   * meantime wins.
   */
  start(timeoutMs = START_TIMEOUT_MS): Promise<void> {
    return new Promise((resolve) => {
      const timer = setTimeout(resolve, timeoutMs);
      void this.ready().finally(() => {
        clearTimeout(timer);
        resolve();
      });
    });
  }

  setLocale(locale: Locale): Promise<void> {
    return this.#switch(locale, true);
  }

  setTheme(theme: ThemePreference): void {
    this.theme = theme;
    persistTheme(theme, this.storage);
    applyTheme(theme, this.root);
  }

  async #switch(locale: Locale, persist: boolean): Promise<void> {
    const request = ++this.#request;
    this.localeFailed = null;
    if (this.dictionaries.isLoaded(locale)) {
      this.pendingLocale = null;
      this.#apply(locale, persist);
      return;
    }
    this.pendingLocale = locale;
    try {
      await this.dictionaries.load(locale);
      runInAction(() => {
        if (request !== this.#request) return;
        this.pendingLocale = null;
        this.#apply(locale, persist);
      });
    } catch {
      runInAction(() => {
        if (request !== this.#request) return;
        this.pendingLocale = null;
        this.localeFailed = locale;
      });
    }
  }

  #apply(locale: Locale, persist: boolean): void {
    this.locale = locale;
    if (persist) persistLocale(locale, this.storage);
    applyDocumentLocale(locale, this.root);
  }
}
