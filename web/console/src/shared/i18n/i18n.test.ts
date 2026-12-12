import { describe, expect, it } from "vitest";
import { LOCALE_STORAGE_KEY, applyDocumentLocale, detectLocale, normalizeLocale, persistLocale, translate } from "./index";
import { en } from "./messages/en";
import { ru } from "./messages/ru";
import { zh } from "./messages/zh";

describe("i18n dictionaries", () => {
  it("have the same keys in en, ru and zh (no missing, no extra)", () => {
    const expected = Object.keys(en).sort();
    expect(Object.keys(ru).sort()).toEqual(expected);
    expect(Object.keys(zh).sort()).toEqual(expected);
  });

  it("keep placeholders in sync", () => {
    const placeholders = (template: string) => [...template.matchAll(/\{(\w+)\}/g)].map((match) => match[1]).sort();
    for (const key of Object.keys(en) as Array<keyof typeof en>) {
      expect(placeholders(ru[key]), `ru ${key}`).toEqual(placeholders(en[key]));
      expect(placeholders(zh[key]), `zh ${key}`).toEqual(placeholders(en[key]));
    }
  });

  it("translate every prose value except brand and language names", () => {
    const intentional = new Set(["LV24 Brain", "English", "Русский", "中文"]);
    const untranslated: string[] = [];
    for (const key of Object.keys(en) as Array<keyof typeof en>) {
      const source = en[key];
      if (!/\p{Script=Latin}{3,}/u.test(source.replace(/\{\w+\}/g, "")) || intentional.has(source)) continue;
      if (ru[key] === source) untranslated.push(`ru ${key}`);
      if (zh[key] === source) untranslated.push(`zh ${key}`);
    }
    expect(untranslated).toEqual([]);
  });

  it("have no empty values", () => {
    for (const dictionary of [en, ru, zh]) {
      for (const value of Object.values(dictionary)) expect(value.trim()).not.toBe("");
    }
  });
});

describe("i18n runtime", () => {
  it("interpolates parameters and leaves unknown ones visible", () => {
    expect(translate("en", "app.signedInAs", { name: "alice" })).toBe("Signed in as alice");
    expect(translate("ru", "reason.tooShort", { min: 10 })).toBe("Введите не меньше 10 символов.");
    expect(translate("zh", "common.shown", { count: 3 })).toBe("已显示 3 条");
    expect(translate("en", "app.signedInAs")).toBe("Signed in as {name}");
  });

  it("normalizes tags, prefers the stored locale and persists the choice", () => {
    expect(normalizeLocale("ru-RU")).toBe("ru");
    expect(normalizeLocale("zh-Hans-CN")).toBe("zh");
    expect(normalizeLocale("de-DE")).toBeNull();
    const storage = new Map<string, string>();
    const adapter = { getItem: (key: string) => storage.get(key) ?? null, setItem: (key: string, value: string) => void storage.set(key, value) };
    persistLocale("zh", adapter);
    expect(storage.get(LOCALE_STORAGE_KEY)).toBe("zh");
    expect(detectLocale(adapter, "ru-RU")).toBe("zh");
    expect(detectLocale(null, "ru-RU")).toBe("ru");
    expect(detectLocale(null, "fr-FR")).toBe("en");
  });

  it("survives a storage that throws", () => {
    const broken = { getItem: () => { throw new Error("denied"); }, setItem: () => { throw new Error("denied"); } };
    expect(detectLocale(broken, "zh-CN")).toBe("zh");
    expect(() => persistLocale("ru", broken)).not.toThrow();
  });

  it("sets the lang attribute", () => {
    const root = { lang: "en" };
    applyDocumentLocale("ru", root);
    expect(root.lang).toBe("ru");
  });
});
