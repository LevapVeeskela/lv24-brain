import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { STORAGE_KEYS } from "@/shared/storage";
import { translate, type Locale } from "@/shared/i18n";
import { loadAllLocales } from "@/shared/i18n/testing";
import { PreferencesStore } from "./PreferencesStore";

beforeAll(loadAllLocales);

function setup(initial: Record<string, string> = {}, language = "en-US", dictionaries?: ConstructorParameters<typeof PreferencesStore>[3]) {
  const map = new Map(Object.entries(initial));
  const storage = { getItem: (key: string) => map.get(key) ?? null, setItem: (key: string, value: string) => void map.set(key, value) };
  const attributes = new Map<string, string>();
  const root = { lang: "", setAttribute: (name: string, value: string) => void attributes.set(name, value) };
  return { map, attributes, root, store: new PreferencesStore(storage, root, language, dictionaries) };
}

/** Downloads the test settles by hand: `finish(locale, ok)`. */
function manualDictionaries() {
  const loaded = new Set<Locale>(["en"]);
  const waiting = new Map<Locale, Array<{ resolve: () => void; reject: (error: Error) => void }>>();
  return {
    loaded,
    dictionaries: {
      isLoaded: (locale: Locale) => loaded.has(locale),
      load: (locale: Locale) => new Promise<void>((resolve, reject) => {
        waiting.set(locale, [...(waiting.get(locale) ?? []), { resolve, reject }]);
      }),
    },
    async finish(locale: Locale, ok: boolean) {
      for (const request of waiting.get(locale) ?? []) {
        if (ok) { loaded.add(locale); request.resolve(); } else request.reject(new Error("offline"));
      }
      waiting.delete(locale);
      await Promise.resolve();
      await Promise.resolve();
    },
  };
}

describe("PreferencesStore", () => {
  it("starts from storage, then the browser language, and applies both on start", () => {
    const fromBrowser = setup({}, "zh-CN");
    expect(fromBrowser.store.locale).toBe("zh");
    expect(fromBrowser.root.lang).toBe("zh");
    expect(fromBrowser.attributes.get("data-theme")).toBe("system");
    const stored = setup({ [STORAGE_KEYS.locale]: "ru", [STORAGE_KEYS.theme]: "light" }, "zh-CN");
    expect(stored.store.locale).toBe("ru");
    expect(stored.attributes.get("data-theme")).toBe("light");
  });

  it("switching the language changes lang, texts and storage", async () => {
    const { store, root, map } = setup();
    expect(translate(store.locale, "app.signOut")).toBe("Sign out");
    await store.setLocale("ru");
    expect(root.lang).toBe("ru");
    expect(translate(store.locale, "app.signOut")).toBe("Выйти");
    expect(map.get(STORAGE_KEYS.locale)).toBe("ru");
  });

  it("switching the theme sets the data-theme attribute and storage", () => {
    const { store, attributes, map } = setup();
    store.setTheme("dark");
    expect(attributes.get("data-theme")).toBe("dark");
    store.setTheme("light");
    expect(attributes.get("data-theme")).toBe("light");
    expect(map.get(STORAGE_KEYS.theme)).toBe("light");
  });

  it("writes only the two preference keys to web storage", async () => {
    const { store, map } = setup();
    await store.setLocale("zh");
    store.setTheme("dark");
    expect([...map.keys()].sort()).toEqual([STORAGE_KEYS.locale, STORAGE_KEYS.theme].sort());
  });
});

describe("PreferencesStore language download", () => {
  it("starts in en and switches to the stored language once it has arrived (ready)", async () => {
    const manual = manualDictionaries();
    const { store, root, map } = setup({ [STORAGE_KEYS.locale]: "ru" }, "en-US", manual.dictionaries);
    expect(store.locale).toBe("en");
    const ready = store.ready();
    expect(store.pendingLocale).toBe("ru");
    await manual.finish("ru", true);
    await ready;
    expect(store.locale).toBe("ru");
    expect(root.lang).toBe("ru");
    expect(store.pendingLocale).toBeNull();
    expect(map.get(STORAGE_KEYS.locale)).toBe("ru");
  });

  it("keeps the current language while the new one downloads, then switches", async () => {
    const manual = manualDictionaries();
    const { store, root, map } = setup({}, "en-US", manual.dictionaries);
    const switching = store.setLocale("zh");
    expect(store.locale).toBe("en");
    expect(store.pendingLocale).toBe("zh");
    expect(map.has(STORAGE_KEYS.locale)).toBe(false);
    await manual.finish("zh", true);
    await switching;
    expect(store.locale).toBe("zh");
    expect(root.lang).toBe("zh");
    expect(map.get(STORAGE_KEYS.locale)).toBe("zh");
  });

  it("stays on the current language and reports the failure when a download fails; a retry clears it", async () => {
    const manual = manualDictionaries();
    const { store, root, map } = setup({}, "en-US", manual.dictionaries);
    const switching = store.setLocale("ru");
    await manual.finish("ru", false);
    await switching;
    expect(store.locale).toBe("en");
    expect(root.lang).toBe("en");
    expect(store.pendingLocale).toBeNull();
    expect(store.localeFailed).toBe("ru");
    expect(map.has(STORAGE_KEYS.locale)).toBe(false);
    const retry = store.setLocale("ru");
    expect(store.localeFailed).toBeNull();
    await manual.finish("ru", true);
    await retry;
    expect(store.locale).toBe("ru");
  });

  it("lets the last of two overlapping switches win, whichever download ends first", async () => {
    const manual = manualDictionaries();
    const { store, map } = setup({}, "en-US", manual.dictionaries);
    const first = store.setLocale("ru");
    const second = store.setLocale("zh");
    await manual.finish("zh", true);
    await second;
    expect(store.locale).toBe("zh");
    await manual.finish("ru", true);
    await first;
    expect(store.locale).toBe("zh");
    expect(store.pendingLocale).toBeNull();
    expect(map.get(STORAGE_KEYS.locale)).toBe("zh");
  });

  it("ignores a late failure of an abandoned switch, and a switch back to a loaded language cancels a download", async () => {
    const manual = manualDictionaries();
    const { store } = setup({}, "en-US", manual.dictionaries);
    const abandoned = store.setLocale("ru");
    await store.setLocale("en");
    expect(store.pendingLocale).toBeNull();
    await manual.finish("ru", false);
    await abandoned;
    expect(store.locale).toBe("en");
    expect(store.localeFailed).toBeNull();
  });

  it("a failed start download leaves the console in en with the failure reported", async () => {
    const manual = manualDictionaries();
    const { store } = setup({}, "zh-CN", manual.dictionaries);
    const ready = store.ready();
    await manual.finish("zh", false);
    await ready;
    expect(store.locale).toBe("en");
    expect(store.localeFailed).toBe("zh");
  });
});

describe("PreferencesStore start (first render)", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("renders en at the timeout when the download never answers, then switches when it arrives late", async () => {
    vi.useFakeTimers();
    const manual = manualDictionaries();
    const { store, root, map } = setup({ [STORAGE_KEYS.locale]: "ru" }, "en-US", manual.dictionaries);
    let started = false;
    void store.start(3000).then(() => { started = true; });
    await vi.advanceTimersByTimeAsync(2999);
    expect(started).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(started).toBe(true);
    expect(store.locale).toBe("en");
    expect(store.pendingLocale).toBe("ru");
    await manual.finish("ru", true);
    expect(store.locale).toBe("ru");
    expect(root.lang).toBe("ru");
    expect(map.get(STORAGE_KEYS.locale)).toBe("ru");
  });

  it("does not wait for the timeout when the language arrives first", async () => {
    vi.useFakeTimers();
    const manual = manualDictionaries();
    const { store } = setup({ [STORAGE_KEYS.locale]: "zh" }, "en-US", manual.dictionaries);
    let started = false;
    void store.start(3000).then(() => { started = true; });
    await manual.finish("zh", true);
    await vi.advanceTimersByTimeAsync(0);
    expect(started).toBe(true);
    expect(store.locale).toBe("zh");
  });

  it("a late failure leaves en on screen and reports the failure once", async () => {
    vi.useFakeTimers();
    const manual = manualDictionaries();
    const { store } = setup({ [STORAGE_KEYS.locale]: "ru" }, "en-US", manual.dictionaries);
    const reports: Array<string | null> = [];
    const started = store.start(3000);
    await vi.advanceTimersByTimeAsync(3000);
    await started;
    reports.push(store.localeFailed);
    await manual.finish("ru", false);
    reports.push(store.localeFailed);
    expect(reports).toEqual([null, "ru"]);
    expect(store.locale).toBe("en");
  });

  it("a switch made before a late arrival wins, and the stored choice is the user's", async () => {
    vi.useFakeTimers();
    const manual = manualDictionaries();
    const { store, map } = setup({ [STORAGE_KEYS.locale]: "ru" }, "en-US", manual.dictionaries);
    const started = store.start(3000);
    await vi.advanceTimersByTimeAsync(3000);
    await started;
    await store.setLocale("en");
    await manual.finish("ru", true);
    expect(store.locale).toBe("en");
    expect(map.get(STORAGE_KEYS.locale)).toBe("en");
  });
});
