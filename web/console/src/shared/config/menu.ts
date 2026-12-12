import type { AccessPrincipal } from "./capabilities";
import { ROUTES, type RouteDef, type RouteId, type RouteSection } from "./routes";
import type { MessageKey } from "../i18n";

export type MenuSection = Extract<RouteSection, "mine" | "admin" | "superadmin">;

export interface MenuItem {
  id: RouteId;
  path: string;
  labelKey: MessageKey;
  section: MenuSection;
  /** `data-testid` of the link: `nav-<route id>-link`. */
  testId: string;
}

export const MENU_SECTION_LABELS: Record<MenuSection, MessageKey> = {
  mine: "nav.section.mine",
  admin: "nav.section.admin",
  superadmin: "nav.section.superadmin",
};

const MENU_SECTIONS = new Set<RouteSection>(["mine", "admin", "superadmin"]);

/**
 * Whether the principal may open the route. The decision uses only the
 * capabilities the server returned; the server still refuses on its own.
 */
export function canOpen(route: Pick<RouteDef, "section" | "capability">, principal: AccessPrincipal | null): boolean {
  if (route.section === "public" || route.section === "system") return true;
  if (!principal) return false;
  return route.capability === null || principal.capabilities.includes(route.capability);
}

/** The menu for a principal: items it cannot open are not rendered. */
export function menuFor(principal: AccessPrincipal | null): MenuItem[] {
  if (!principal) return [];
  return ROUTES.filter((def) => def.menu && MENU_SECTIONS.has(def.section) && canOpen(def, principal)).map((def) => ({
    id: def.id,
    path: def.path,
    labelKey: def.titleKey,
    section: def.section as MenuSection,
    testId: `nav-${def.id}-link`,
  }));
}

/** Menu items grouped by section, sections in fixed order, empty sections dropped. */
export function groupMenu(items: readonly MenuItem[]): Array<{ section: MenuSection; items: MenuItem[] }> {
  const order: MenuSection[] = ["mine", "admin", "superadmin"];
  return order
    .map((section) => ({ section, items: items.filter((item) => item.section === section) }))
    .filter((group) => group.items.length > 0);
}
