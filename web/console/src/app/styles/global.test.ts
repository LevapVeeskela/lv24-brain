import { readFileSync, readdirSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const css = readFileSync(new URL("./global.css", import.meta.url), "utf8");
const MARKER = "/* END-OF-TOKENS */";
const markerAt = css.indexOf(MARKER);
const tokenPart = css.slice(0, markerAt);
const body = css.slice(markerAt + MARKER.length);

/** Custom properties declared in the block that starts at `selector`. */
function block(selector: string, source = tokenPart): Map<string, string> {
  const start = source.indexOf(selector);
  if (start < 0) throw new Error(`no block ${selector}`);
  const open = source.indexOf("{", start);
  const close = source.indexOf("}", open);
  const text = source.slice(open + 1, close);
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

  it("grows controls to 44 px on touch screens", () => {
    expect(tokenPart).toMatch(/@media \(pointer: coarse\) \{\s*:root \{ --control-min: 44px; \}/);
  });

  it("styles a visible focus ring and the skip link", () => {
    expect(body).toContain(":focus-visible { outline: 2px solid var(--accent)");
    expect(body).toContain(".skip-link:focus");
  });
});

const SRC = fileURLToPath(new URL("../../", import.meta.url));

function cssFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return cssFiles(path);
    return entry.name.endsWith(".css") ? [path] : [];
  });
}

const sheets = cssFiles(SRC).map((path) => ({ name: relative(SRC, path).replaceAll("\\", "/"), css: readFileSync(path, "utf8").replace(/\/\*[\s\S]*?\*\//g, "") }));
const SURFACES = ["--canvas", "--surface", "--surface-hover", "--inset"];
/** Text tokens made for one fill only. */
const ON_FILL: Record<string, string[]> = { "--text-on-accent": ["--accent", "--accent-hover"], "--text-on-danger": ["--danger"] };

/** `var(--token)` or `var(--token, fallback)`: the token is what the theme sets. */
const VAR = String.raw`var\((--[\w-]+)(?:\s*,[^)]*)?\)`;
const TEXT_COLOR = new RegExp(String.raw`(?:^|[;\s])color:\s*${VAR}`);
const FILL_COLOR = new RegExp(String.raw`background(?:-color)?:\s*${VAR}`);

/** `color` and `background` tokens of every rule in every stylesheet. */
function usedColors(): { pairs: Map<string, string[]>; texts: Set<string> } {
  const pairs = new Map<string, string[]>();
  const texts = new Set<string>();
  for (const { name, css } of sheets) {
    for (const rule of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
      const declarations = rule[2] ?? "";
      const text = TEXT_COLOR.exec(declarations)?.[1];
      const fill = FILL_COLOR.exec(declarations)?.[1];
      if (text) texts.add(text);
      if (text && fill) pairs.set(`${text} on ${fill}`, [...(pairs.get(`${text} on ${fill}`) ?? []), `${name} ${(rule[1] ?? "").trim()}`]);
    }
  }
  return { pairs, texts };
}

describe("contrast of the colours the stylesheets use", () => {
  const { pairs, texts } = usedColors();
  const graph = sheets.find((sheet) => sheet.name === "widgets/graph/ui/graph.css")?.css ?? "";
  const themes = [
    ["dark", new Map([...dark, ...block(".graph-widget {", graph)])],
    ["light", new Map([...dark, ...light, ...block(':root[data-theme="light"] .graph-widget', graph)])],
  ] as const;

  it("finds the rules (guards the parser)", () => {
    expect(sheets.length).toBeGreaterThan(20);
    expect(pairs.size).toBeGreaterThanOrEqual(10);
    expect(texts.size).toBeGreaterThanOrEqual(8);
  });

  it.each(themes)("%s theme: every color/background pair set in one rule has 4.5:1", (_name, tokens) => {
    for (const [pair, where] of pairs) {
      const [text = "", , fill = ""] = pair.split(" ");
      expect(contrast(tokens, text, fill), `${pair} (${where[0]})`).toBeGreaterThanOrEqual(4.5);
    }
  });

  it.each(themes)("%s theme: every text colour has 4.5:1 on every page surface it can inherit", (_name, tokens) => {
    for (const text of texts) {
      const fills = ON_FILL[text];
      if (fills) {
        const misuse = [...pairs.keys()].filter((pair) => pair.startsWith(`${text} on `) && !fills.includes(pair.split(" ")[2] ?? ""));
        expect(misuse, `${text} only on its fill`).toEqual([]);
        continue;
      }
      for (const surface of SURFACES) expect(contrast(tokens, text, surface), `${text} on ${surface}`).toBeGreaterThanOrEqual(4.5);
    }
  });

  it.each(themes)("%s theme: graph node colours and edges have 3:1 on the canvas (graphical objects)", (_name, tokens) => {
    const graphTokens = [...tokens.keys()].filter((key) => /^--graph-(kind|community)-/.test(key));
    expect(graphTokens.length).toBeGreaterThanOrEqual(20);
    for (const token of [...graphTokens, "--border-strong", "--accent"]) {
      expect(contrast(tokens, token, "--canvas"), `${token} on --canvas`).toBeGreaterThanOrEqual(3);
    }
  });

  it("gives the graph the same light colours for the manual switch and the system theme", () => {
    expect([...block(':root:not([data-theme="dark"]):not([data-theme="light"]) .graph-widget', graph)])
      .toEqual([...block(':root[data-theme="light"] .graph-widget', graph)]);
  });

  it("keeps raw colours out of every page stylesheet (graph.css: only its --graph-* definitions)", () => {
    const offenders = sheets.flatMap(({ name, css }) => {
      if (name === "app/styles/global.css") return [];
      const code = name === "widgets/graph/ui/graph.css" ? css.replace(/--graph-[\w-]+:\s*[^;{}]+;/g, "") : css;
      return [...code.matchAll(/#[a-f\d]{3,8}\b|rgba?\(|hsla?\(/gi)].map((match) => `${name}: ${match[0]}`);
    });
    expect(offenders).toEqual([]);
  });
});
