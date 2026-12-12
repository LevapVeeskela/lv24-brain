import { describe, expect, it } from "vitest";
import { LOCALE_STORAGE_KEY, applyDocumentLocale, detectLocale, messageParams, normalizeLocale, persistLocale, pluralBlocks, selectPlural, translate } from "./index";
import { en } from "./messages/en";
import { ru } from "./messages/ru";
import { zh } from "./messages/zh";

describe("i18n dictionaries", () => {
  it("have the same keys in en, ru and zh (no missing, no extra)", () => {
    const expected = Object.keys(en).sort();
    expect(Object.keys(ru).sort()).toEqual(expected);
    expect(Object.keys(zh).sort()).toEqual(expected);
  });

  it("use the same parameter names per key in en, ru and zh (plural parameters and placeholders in branches included)", () => {
    for (const key of Object.keys(en) as Array<keyof typeof en>) {
      expect(messageParams(ru[key]), `ru ${key}`).toEqual(messageParams(en[key]));
      expect(messageParams(zh[key]), `zh ${key}`).toEqual(messageParams(en[key]));
    }
  });

  it("write every plural message so it parses, has other (ru: one/few/many/other), and renders without syntax left", () => {
    const languages = { en, ru, zh } as const;
    let plurals = 0;
    for (const [language, dictionary] of Object.entries(languages) as Array<[keyof typeof languages, Record<string, string>]>) {
      for (const [key, template] of Object.entries(dictionary)) {
        if (!template.includes("plural,")) continue;
        plurals += 1;
        const blocks = pluralBlocks(template);
        expect(blocks.length, `${language} ${key} parses`).toBe((template.match(/plural,/g) ?? []).length);
        for (const block of blocks) {
          expect(block.branches.has("other"), `${language} ${key} has other`).toBe(true);
          // `{n, plural, other {#}}` only formats a number (no word to inflect), so it needs no Russian forms.
          const numberOnly = block.branches.size === 1 && block.branches.get("other")?.trim() === "#";
          if (language === "ru" && !numberOnly) for (const form of ["one", "few", "many", "other"]) expect(block.branches.has(form), `ru ${key} ${form}`).toBe(true);
        }
        const pluralParams = new Set(blocks.map((block) => block.param));
        for (const count of [0, 1, 2, 5, 21]) {
          const params = Object.fromEntries(messageParams(template).map((name) => [name, pluralParams.has(name) ? count : "x"]));
          const text = translate(language, key as keyof typeof en, params);
          expect(text, `${language} ${key} ${count}`).not.toMatch(/[{}]|plural/);
        }
      }
    }
    expect(plurals).toBeGreaterThan(0);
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

describe("plural forms", () => {
  const RU = "{count, plural, one {# запись} few {# записи} many {# записей} other {# записи}}";
  it("picks the Russian form by Intl.PluralRules", () => {
    expect([1, 2, 5, 11, 21, 22, 25, 1.5].map((count) => selectPlural("ru", RU, { count }))).toEqual([
      "1 запись", "2 записи", "5 записей", "11 записей", "21 запись", "22 записи", "25 записей", "1,5 записи",
    ]);
  });

  it("prefers an exact branch, falls back to other, formats the number, and leaves bad params alone", () => {
    const EN = "{count, plural, =0 {nothing} one {# hit} other {# hits}}";
    expect(selectPlural("en", EN, { count: 0 })).toBe("nothing");
    expect(selectPlural("en", EN, { count: 1200 })).toBe("1,200 hits");
    expect(selectPlural("zh", "{count, plural, other {# 条}}", { count: 3 })).toBe("3 条");
    expect(selectPlural("en", EN, { count: "x" })).toBe(EN);
    expect(selectPlural("en", "plain {count}", { count: 2 })).toBe("plain 2");
  });

  it("fills placeholders inside a branch once, keeps a quoted # literal, and never re-parses parameter values", () => {
    const T = "{count, plural, one {# record by {owner}} other {# records by {owner}, '#'{tag}}}";
    expect(selectPlural("en", T, { count: 1, owner: "alice" })).toBe("1 record by alice");
    expect(selectPlural("en", T, { count: 3, owner: "bob", tag: "7" })).toBe("3 records by bob, #7");
    expect(selectPlural("en", T, { count: 2, owner: "{tag} # {count, plural, other {x}}", tag: "no" }))
      .toBe("2 records by {tag} # {count, plural, other {x}}, #no");
    expect(selectPlural("en", "{who} has {count, plural, one {# note} other {# notes}}", { who: "{count}", count: 4 })).toBe("{count} has 4 notes");
    expect(messageParams(T)).toEqual(["count", "owner", "tag"]);
  });
});
