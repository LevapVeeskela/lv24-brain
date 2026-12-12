import type { Breakpoint } from "@/shared/config";
import type { MessageKey } from "@/shared/i18n";

/** desktop: fixed sidebar; tablet: collapsible sidebar; phone: top bar with a drawer. */
export type NavMode = "sidebar" | "collapsible" | "drawer";

export function navModeFor(breakpoint: Breakpoint): NavMode {
  if (breakpoint === "desktop") return "sidebar";
  if (breakpoint === "tablet") return "collapsible";
  return "drawer";
}

export interface NavView {
  mode: NavMode;
  /** Whether the navigation list is shown. */
  visible: boolean;
  /** The toggle button, absent on desktop. */
  toggle: { labelKey: MessageKey; expanded: boolean } | null;
  /** A backdrop that closes the drawer. */
  backdrop: boolean;
}

/** What the shell renders for a breakpoint and the open flag of its toggle. */
export function navView(breakpoint: Breakpoint, open: boolean): NavView {
  const mode = navModeFor(breakpoint);
  if (mode === "sidebar") return { mode, visible: true, toggle: null, backdrop: false };
  if (mode === "collapsible") {
    return { mode, visible: open, toggle: { labelKey: open ? "app.navCollapse" : "app.navExpand", expanded: open }, backdrop: false };
  }
  return { mode, visible: open, toggle: { labelKey: open ? "app.menuClose" : "app.menuOpen", expanded: open }, backdrop: open };
}
