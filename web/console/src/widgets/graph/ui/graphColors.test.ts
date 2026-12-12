import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { RECORD_KIND_META, RECORD_KINDS } from "@/entities/record";
import { COMMUNITY_COLORS } from "../lib/kinds";

/** Graph tokens against the canvas they are drawn on: 3:1 (WCAG non-text contrast), in both themes. */
const graphCss = readFileSync(new URL("./graph.css", import.meta.url), "utf8");
const appCss = readFileSync(new URL("../../../app/styles/global.css", import.meta.url), "utf8");

function block(css: string, selector: string): Map<string, string> {
  const start = css.indexOf(selector);
  if (start < 0) throw new Error(`no block ${selector}`);
  const open = css.indexOf("{", start + selector.length - 1);
  const close = css.indexOf("}", open);
  return new Map([...css.slice(open + 1, close).matchAll(/(--[\w-]+):\s*(#[0-9a-f]{6});/gi)].map((match) => [match[1] ?? "", match[2] ?? ""]));
}

const channel = (value: number) => (value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4);
function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((offset) => channel(parseInt(hex.slice(offset, offset + 2), 16) / 255));
  return 0.2126 * (r ?? 0) + 0.7152 * (g ?? 0) + 0.0722 * (b ?? 0);
}
function ratio(a: string, b: string): number {
  const [high, low] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return ((high ?? 0) + 0.05) / ((low ?? 0) + 0.05);
}

const appDark = block(appCss, ":root {");
const appLight = block(appCss, ':root[data-theme="light"]');
const themes = {
  dark: { graph: block(graphCss, ".graph-widget {"), app: appDark, canvas: appDark.get("--canvas") ?? "" },
  light: { graph: block(graphCss, ':root[data-theme="light"] .graph-widget {'), app: appLight, canvas: appLight.get("--canvas") ?? "" },
};

describe("graph colours", () => {
  it.each(Object.entries(themes))("%s theme: every community and kind colour has 3:1 on the canvas", (_name, theme) => {
    expect(theme.canvas).toMatch(/^#[0-9a-f]{6}$/i);
    for (let index = 0; index < COMMUNITY_COLORS; index += 1) {
      const color = theme.graph.get(`--graph-community-${index}`) ?? "";
      expect(ratio(color, theme.canvas), `community ${index} ${color}`).toBeGreaterThanOrEqual(3);
    }
    for (const [token, color] of theme.graph) {
      if (token.startsWith("--graph-kind-")) expect(ratio(color, theme.canvas), `${token} ${color}`).toBeGreaterThanOrEqual(3);
    }
  });

  it.each(Object.entries(themes))("%s theme: the record kinds' app colours have 3:1 on the canvas", (_name, theme) => {
    for (const kind of RECORD_KINDS) {
      const token = RECORD_KIND_META[kind].colorToken;
      const color = theme.app.get(token) ?? "";
      expect(color, `${kind} ${token}`).toMatch(/^#[0-9a-f]{6}$/i);
      expect(ratio(color, theme.canvas), `${kind} ${token} ${color}`).toBeGreaterThanOrEqual(3);
    }
  });

  it("uses the same light values for the manual switch and the system light theme", () => {
    const system = block(graphCss, ':root:not([data-theme="dark"]):not([data-theme="light"]) .graph-widget {');
    expect([...system.entries()]).toEqual([...themes.light.graph.entries()]);
    expect(themes.light.graph.size).toBe(COMMUNITY_COLORS + 8);
  });
});
