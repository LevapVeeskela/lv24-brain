import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { BREAKPOINTS, MEDIA, breakpointFrom } from "./breakpoints";
import { VIEWPORTS, evaluateMediaQuery } from "../lib/testing";

const css = readFileSync(new URL("../../app/styles/global.css", import.meta.url), "utf8");

describe("breakpoints", () => {
  it("resolves phone, tablet and desktop at 375, 768 and 1280 px", () => {
    const at = (width: number) => breakpointFrom((query) => evaluateMediaQuery(query, width));
    expect(at(VIEWPORTS.phone)).toBe("phone");
    expect(at(767)).toBe("phone");
    expect(at(VIEWPORTS.tablet)).toBe("tablet");
    expect(at(1023)).toBe("tablet");
    expect(at(1024)).toBe("desktop");
    expect(at(VIEWPORTS.desktop)).toBe("desktop");
    expect(MEDIA.tabletUp).toBe("(min-width: 768px)");
  });

  it("keeps the CSS tokens and media queries equal to the code values", () => {
    expect(css).toContain(`--bp-tablet: ${BREAKPOINTS.tablet}px;`);
    expect(css).toContain(`--bp-desktop: ${BREAKPOINTS.desktop}px;`);
    const widths = new Set([...css.matchAll(/@media[^{]*?(?:min|max)-width:\s*(\d+)px/g)].map((match) => Number(match[1])));
    const allowed = new Set([BREAKPOINTS.tablet - 1, BREAKPOINTS.tablet, BREAKPOINTS.desktop - 1, BREAKPOINTS.desktop]);
    for (const width of widths) expect(allowed.has(width), `${width}px`).toBe(true);
  });
});
