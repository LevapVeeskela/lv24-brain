import { describe, expect, it } from "vitest";
import { STORAGE_KEYS } from "@/shared/storage";
import { translate } from "@/shared/i18n";
import { PreferencesStore } from "./PreferencesStore";

function setup(initial: Record<string, string> = {}, language = "en-US") {
  const map = new Map(Object.entries(initial));
  const storage = { getItem: (key: string) => map.get(key) ?? null, setItem: (key: string, value: string) => void map.set(key, value) };
  const attributes = new Map<string, string>();
  const root = { lang: "", setAttribute: (name: string, value: string) => void attributes.set(name, value) };
  return { map, attributes, root, store: new PreferencesStore(storage, root, language) };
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

  it("switching the language changes lang, texts and storage", () => {
    const { store, root, map } = setup();
    expect(translate(store.locale, "app.signOut")).toBe("Sign out");
    store.setLocale("ru");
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

  it("writes only the two preference keys to web storage", () => {
    const { store, map } = setup();
    store.setLocale("zh");
    store.setTheme("dark");
    expect([...map.keys()].sort()).toEqual([STORAGE_KEYS.locale, STORAGE_KEYS.theme].sort());
  });
});
