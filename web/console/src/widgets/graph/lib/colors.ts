import type { GraphModel } from "../model/graphModel";
import { COMMUNITY_COLORS, kindMeta } from "./kinds";

/** Resolves a CSS custom property to a colour the renderer understands. */
export type ColorResolver = (token: `--${string}`) => string;

const FALLBACK = "#8899aa";

/**
 * Reads colours from the theme: a hidden probe inside `container` gets
 * `color: var(--token)` through the CSSOM (allowed by the CSP, unlike a style
 * attribute) and the computed colour is read back.
 */
export function cssColorResolver(container: HTMLElement): ColorResolver {
  const cache = new Map<string, string>();
  return (token) => {
    const hit = cache.get(token);
    if (hit) return hit;
    const probe = document.createElement("span");
    probe.hidden = true;
    probe.style.color = `var(${token}, ${FALLBACK})`;
    container.appendChild(probe);
    const value = getComputedStyle(probe).color || FALLBACK;
    probe.remove();
    cache.set(token, value);
    return value;
  };
}

/** Colour per node: by kind, or by community when community colouring is on. */
export function nodeColors(model: GraphModel, resolve: ColorResolver, communities: Int32Array | null): string[] {
  return model.nodes.map((node) => {
    if (communities) {
      const community = communities[node.index] ?? 0;
      return resolve(`--graph-community-${community % COMMUNITY_COLORS}`);
    }
    return resolve(kindMeta(node.kind).colorToken);
  });
}
