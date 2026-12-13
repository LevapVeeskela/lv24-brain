import axe from "axe-core";

/**
 * axe-core over the jsdom DOM. Rules that need layout or rendered colour
 * (jsdom computes neither) are off, each with its reason; every other rule of
 * the WCAG 2.x A/AA and best-practice tags runs. Contrast is tested from the
 * tokens (app/styles/global.test.ts), size and overflow in the browser pass.
 */
const NEEDS_LAYOUT: Record<string, string> = {
  "color-contrast": "needs rendered colours and backgrounds",
  "color-contrast-enhanced": "needs rendered colours (AAA)",
  "link-in-text-block": "compares rendered colours of a link and its text",
  "target-size": "needs element sizes",
  "scrollable-region-focusable": "needs scroll sizes",
  "frame-tested": "no frames; axe would wait for them",
};

/**
 * Page-level rules: meaningful only when a whole page with its shell is
 * rendered (component tests render a page without landmarks or a title).
 */
const PAGE_LEVEL = ["region", "landmark-one-main", "page-has-heading-one", "document-title", "bypass"];
const SHELL = "[data-testid=app-shell], [data-testid=app-public-shell]";

const TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22a", "wcag22aa", "best-practice"];

let queue: Promise<unknown> = Promise.resolve();

/** Violations under the document body, one line per rule and node; runs are serialised (axe allows one at a time). */
export function axeProblems(document: Document = window.document): Promise<string[]> {
  const shell = document.querySelector(SHELL) !== null;
  const rules = Object.fromEntries([
    ...Object.keys(NEEDS_LAYOUT).map((id) => [id, { enabled: false }]),
    ...PAGE_LEVEL.map((id) => [id, { enabled: shell }]),
  ]);
  const run = queue.then(() => axe.run(document.body, { runOnly: { type: "tag", values: TAGS }, rules, resultTypes: ["violations"], preload: false }));
  queue = run.catch(() => undefined);
  return run.then((results) => results.violations.flatMap((violation) =>
    violation.nodes.map((node) => `axe ${violation.id}: ${node.target.join(" ")} — ${violation.help}`)));
}
