import { STORAGE_KEYS, browserStorage, type PreferenceStorage } from "../storage";

export const THEMES = ["system", "dark", "light"] as const;
export type ThemePreference = (typeof THEMES)[number];

export function isTheme(value: unknown): value is ThemePreference {
  return value === "system" || value === "dark" || value === "light";
}

export function detectTheme(storage: PreferenceStorage | null = browserStorage()): ThemePreference {
  try {
    const stored = storage?.getItem(STORAGE_KEYS.theme);
    return isTheme(stored) ? stored : "system";
  } catch {
    return "system";
  }
}

export function persistTheme(theme: ThemePreference, storage: PreferenceStorage | null = browserStorage()): void {
  try {
    storage?.setItem(STORAGE_KEYS.theme, theme);
  } catch {
    // The theme still switches for this session.
  }
}

/**
 * Sets `data-theme` on the root element. "system" leaves the choice to
 * `prefers-color-scheme` in the stylesheet.
 */
export function applyTheme(
  theme: ThemePreference,
  root: Pick<HTMLElement, "setAttribute"> | null = typeof document === "undefined" ? null : document.documentElement,
): void {
  root?.setAttribute("data-theme", theme);
}
