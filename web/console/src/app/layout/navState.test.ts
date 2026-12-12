import { describe, expect, it } from "vitest";
import { navModeFor, navView } from "./navState";

describe("navigation states", () => {
  it("maps breakpoints to sidebar, collapsible and drawer", () => {
    expect(navModeFor("desktop")).toBe("sidebar");
    expect(navModeFor("tablet")).toBe("collapsible");
    expect(navModeFor("phone")).toBe("drawer");
  });

  it("always shows the desktop sidebar without a toggle", () => {
    expect(navView("desktop", false)).toEqual({ mode: "sidebar", visible: true, toggle: null, backdrop: false });
    expect(navView("desktop", true).visible).toBe(true);
  });

  it("collapses and expands the tablet sidebar", () => {
    expect(navView("tablet", false)).toMatchObject({ visible: false, toggle: { labelKey: "app.navExpand", expanded: false }, backdrop: false });
    expect(navView("tablet", true)).toMatchObject({ visible: true, toggle: { labelKey: "app.navCollapse", expanded: true } });
  });

  it("opens the phone drawer with a backdrop", () => {
    expect(navView("phone", false)).toMatchObject({ visible: false, toggle: { labelKey: "app.menuOpen" }, backdrop: false });
    expect(navView("phone", true)).toMatchObject({ visible: true, toggle: { labelKey: "app.menuClose" }, backdrop: true });
  });
});
