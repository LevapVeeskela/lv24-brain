/**
 * The only web-storage keys the console may use: interface preferences.
 * Tokens, principals and API data never go to localStorage or sessionStorage.
 */
export const STORAGE_KEYS = {
  locale: "lv24-brain-console.locale",
  theme: "lv24-brain-console.theme",
} as const;

export type PreferenceStorage = Pick<Storage, "getItem" | "setItem">;

export function browserStorage(): PreferenceStorage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}
