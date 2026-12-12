import { describe, expect, it, vi } from "vitest";
import { STORAGE_KEYS } from "../storage";
import { copyText } from "./clipboard";
import { applyTheme, detectTheme, persistTheme } from "./theme";

function memoryStorage() {
  const map = new Map<string, string>();
  return { map, getItem: (key: string) => map.get(key) ?? null, setItem: (key: string, value: string) => void map.set(key, value) };
}

describe("theme preference", () => {
  it("defaults to system and ignores unknown stored values", () => {
    const storage = memoryStorage();
    expect(detectTheme(storage)).toBe("system");
    storage.map.set(STORAGE_KEYS.theme, "sepia");
    expect(detectTheme(storage)).toBe("system");
    persistTheme("light", storage);
    expect(detectTheme(storage)).toBe("light");
  });

  it("sets data-theme on the root", () => {
    const root = { setAttribute: vi.fn() };
    applyTheme("dark", root);
    expect(root.setAttribute).toHaveBeenCalledWith("data-theme", "dark");
  });
});

describe("copyText", () => {
  it("reports success, refusal and a missing clipboard", async () => {
    const writeText = vi.fn(async () => undefined);
    expect(await copyText("abc", { writeText })).toBe(true);
    expect(writeText).toHaveBeenCalledWith("abc");
    expect(await copyText("abc", { writeText: async () => { throw new Error("denied"); } })).toBe(false);
    expect(await copyText("abc", null)).toBe(false);
  });
});
