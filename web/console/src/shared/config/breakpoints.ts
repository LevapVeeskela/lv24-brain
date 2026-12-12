/**
 * Layout breakpoints. The same numbers are the `--bp-*` tokens in
 * app/styles/global.css (a test keeps them equal); CSS media queries cannot
 * read custom properties, so the stylesheet repeats the literal values.
 */
export const BREAKPOINTS = {
  /** Tablet starts here; below it the phone layout applies. */
  tablet: 768,
  /** Desktop starts here. */
  desktop: 1024,
} as const;

export type Breakpoint = "phone" | "tablet" | "desktop";

export const MEDIA = {
  tabletUp: `(min-width: ${BREAKPOINTS.tablet}px)`,
  desktopUp: `(min-width: ${BREAKPOINTS.desktop}px)`,
} as const;

/** Resolves the breakpoint from a `matchMedia`-like function. */
export function breakpointFrom(matches: (query: string) => boolean): Breakpoint {
  if (matches(MEDIA.desktopUp)) return "desktop";
  if (matches(MEDIA.tabletUp)) return "tablet";
  return "phone";
}
