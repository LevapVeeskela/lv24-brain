import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const css = readFileSync(new URL("./global.css", import.meta.url), "utf8");
const MARKER = "/* END-OF-TOKENS */";
const markerAt = css.indexOf(MARKER);
const tokenPart = css.slice(0, markerAt);
const body = css.slice(markerAt + MARKER.length);

/** Custom properties declared in the block that starts at `selector`. */
function block(selector: string): Map<string, string> {
  const start = tokenPart.indexOf(selector);
  if (start < 0) throw new Error(`no block ${selector}`);
  const open = tokenPart.indexOf("{", start);
  const close = tokenPart.indexOf("}", open);
  const text = tokenPart.slice(open + 1, close);
  return new Map([...text.matchAll(/(--[\w-]+):\s*([^;]+);/g)].map((match) => [match[1] ?? "", (match[2] ?? "").trim()]));
}

type Rgb = [number, number, number];

function rgbOf(tokens: Map<string, string>, name: string): Rgb {
  const hex = tokens.get(name);
  if (!hex || !/^#[a-f\d]{6}$/i.test(hex)) throw new Error(`${name} is not a #rrggbb token`);
  return [1, 3, 5].map((offset) => parseInt(hex.slice(offset, offset + 2), 16) / 255) as Rgb;
}

function luminance(rgb: Rgb): number {
  const [r, g, b] = rgb.map((value) => (value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4)) as Rgb;
  return r * 0.2126 + g * 0.7152 + b * 0.0722;
}

function ratio(first: Rgb, second: Rgb): number {
  const a = luminance(first);
  const b = luminance(second);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

function contrast(tokens: Map<string, string>, first: string, second: string): number {
  return ratio(rgbOf(tokens, first), rgbOf(tokens, second));
}

/** A color drawn at `alpha` opacity over `under`. */
const over = (color: Rgb, under: Rgb, alpha: number): Rgb => color.map((value, index) => value * alpha + (under[index] ?? 0) * (1 - alpha)) as Rgb;

/** Opacity of `selector` in the stylesheet. */
function opacityOf(selector: string): number {
  const at = body.indexOf(`${selector} {`);
  const rule = at < 0 ? null : /opacity:\s*([\d.]+)/.exec(body.slice(at, body.indexOf("}", at)));
  if (!rule) throw new Error(`no opacity for ${selector}`);
  return Number(rule[1]);
}

const dark = block(":root {");
const light = block(':root[data-theme="light"]');
const systemLight = block(':root:not([data-theme="dark"]):not([data-theme="light"])');

const TEXT_PAIRS: Array<[string, string]> = [
  ["--text", "--canvas"], ["--text", "--surface"], ["--text-muted", "--surface"], ["--text-muted", "--surface-hover"],
  ["--text-muted", "--inset"], ["--text-code", "--inset"], ["--accent", "--accent-subtle"], ["--danger", "--danger-subtle"],
  ["--warning", "--warning-subtle"], ["--info", "--info-subtle"], ["--text-on-accent", "--accent"],
  ["--text-on-danger", "--danger"], ["--accent", "--surface"], ["--danger", "--surface"],
  ["--text-muted", "--canvas"], ["--text", "--inset"],
  // Badge tones are covered above: neutral --text-muted on --surface-hover, and each tone on its -subtle.
];

/** Every background the 2px --accent focus ring (offset 2px) can sit on. */
const RING_BACKGROUNDS = [
  "--canvas", "--surface", "--surface-hover", "--inset", "--accent-subtle", "--danger-subtle", "--warning-subtle", "--info-subtle",
];

describe("design tokens", () => {
  it.each([["dark", dark], ["light", light]] as const)("%s theme meets WCAG AA for text and controls", (_name, tokens) => {
    for (const [text, surface] of TEXT_PAIRS) {
      expect(contrast(tokens, text, surface), `${text} on ${surface}`).toBeGreaterThanOrEqual(4.5);
    }
    expect(contrast(tokens, "--border-strong", "--inset")).toBeGreaterThanOrEqual(3);
  });

  it.each([["dark", dark], ["light", light]] as const)("%s theme: the focus ring has 3:1 on every background", (_name, tokens) => {
    for (const background of RING_BACKGROUNDS) {
      expect(contrast(tokens, "--accent", background), `focus ring on ${background}`).toBeGreaterThanOrEqual(3);
    }
  });

  it.each([["dark", dark], ["light", light]] as const)(
    "%s theme: a disabled input's value stays readable (4.5:1 after its opacity)", (_name, tokens) => {
      const alpha = opacityOf(".input:disabled");
      for (const page of ["--canvas", "--surface"]) {
        const under = rgbOf(tokens, page);
        const text = over(rgbOf(tokens, "--text"), under, alpha);
        const field = over(rgbOf(tokens, "--inset"), under, alpha);
        expect(ratio(text, field), `disabled input on ${page}`).toBeGreaterThanOrEqual(4.5);
      }
    });

  it("defines the light theme as the same color properties as the dark one", () => {
    const colorKeys = [...dark.keys()].filter((key) => /^#|rgba/.test(dark.get(key) ?? "") || key === "--shadow-dialog");
    expect([...light.keys()].sort()).toEqual(colorKeys.sort());
  });

  it("uses identical light values for the manual switch and prefers-color-scheme", () => {
    expect([...systemLight.entries()]).toEqual([...light.entries()]);
    expect(tokenPart).toContain("@media (prefers-color-scheme: light)");
  });

  it("keeps raw colors, font sizes and radii inside the token blocks", () => {
    const code = body.replace(/\/\*[\s\S]*?\*\//g, "");
    expect(code).not.toMatch(/#[a-f\d]{3,8}\b|rgba?\(/i);
    expect(code).not.toMatch(/font-size:\s*\d/);
    expect(code).not.toMatch(/border-radius:\s*\d+px/);
    expect(code).toContain("prefers-reduced-motion");
    expect(code).toContain("forced-colors");
  });

  it("styles a visible focus ring and the skip link", () => {
    expect(body).toContain(":focus-visible { outline: 2px solid var(--accent)");
    expect(body).toContain(".skip-link:focus");
  });
});
