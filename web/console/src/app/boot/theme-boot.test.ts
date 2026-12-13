import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { detectTheme } from "@/shared/lib";
import { STORAGE_KEYS, type PreferenceStorage } from "@/shared/storage";

const source = readFileSync(new URL("./theme-boot.js", import.meta.url), "utf8");

/** Runs the boot script against a fake window and document; returns the data-theme it set. */
function boot(storage: PreferenceStorage | "blocked"): string | undefined {
  const attributes = new Map<string, string>();
  const window = {
    get localStorage() {
      if (storage === "blocked") throw new DOMException("denied", "SecurityError");
      return storage;
    },
  };
  const document = { documentElement: { setAttribute: (name: string, value: string) => void attributes.set(name, value) } };
  new Function("window", "document", source)(window, document);
  return attributes.get("data-theme");
}

const stored = (value: string | null): PreferenceStorage => ({ getItem: (key) => (key === STORAGE_KEYS.theme ? value : null), setItem: () => undefined });
const throwing: PreferenceStorage = { getItem: () => { throw new Error("denied"); }, setItem: () => undefined };

describe("theme boot script", () => {
  it.each(["light", "dark", "system", null, "", "Light", "blue", " dark"])("reads %j as the store does", (value) => {
    expect(boot(stored(value))).toBe(detectTheme(stored(value)));
  });

  it("falls back to the system theme when storage is blocked or throws, as the store does", () => {
    expect(boot("blocked")).toBe("system");
    expect(boot(throwing)).toBe("system");
    expect(detectTheme(throwing)).toBe("system");
    expect(detectTheme(null)).toBe("system");
  });

  it("uses the store's key and stays a tiny classic script", () => {
    expect(source).toContain(JSON.stringify(STORAGE_KEYS.theme));
    expect(Buffer.byteLength(source)).toBeLessThanOrEqual(1024);
    expect(source.replace(/\/\/[^\n]*/g, "")).not.toMatch(/\b(?:import|export)\b/);
  });
});
