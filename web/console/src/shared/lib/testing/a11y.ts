/**
 * Test-only accessibility rules for the jsdom DOM tests (WCAG 2.2 AA subset
 * that a DOM without layout can decide): names of controls, links and
 * dialogs, references between elements, ids, focus order and hidden focus.
 * axe-core is not a dependency of the console (no download in this setup),
 * so these rules stand in for its structural checks; contrast is tested
 * from the tokens (app/styles/global.test.ts), layout in the browser pass.
 */

const CONTROL = "input:not([type=hidden]), select, textarea";
const ACTIONABLE = "button, a[href], [role=button], [role=link], [role=tab], [role=menuitem], summary";
const FOCUSABLE = `${CONTROL}, button, a[href], [tabindex]:not([tabindex="-1"]), summary, [contenteditable=""], [contenteditable=true]`;
const REFERENCE_ATTRIBUTES = ["aria-labelledby", "aria-describedby", "aria-controls", "aria-errormessage", "aria-owns"] as const;

function describe(element: Element): string {
  const id = element.id ? `#${element.id}` : "";
  const testId = element.getAttribute("data-testid");
  return `<${element.tagName.toLowerCase()}${id}${testId ? ` data-testid="${testId}"` : ""}>`;
}

function textOf(node: Node): string {
  if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
  if (!(node instanceof Element)) return "";
  if (node.getAttribute("aria-hidden") === "true" || node.hasAttribute("hidden")) return "";
  if (node instanceof HTMLImageElement) return node.alt;
  const label = node.getAttribute("aria-label");
  if (label?.trim()) return label;
  return [...node.childNodes].map(textOf).join(" ");
}

function byIds(document: Document, ids: string): Element[] {
  return ids.split(/\s+/).filter(Boolean).map((id) => document.getElementById(id)).filter((element): element is HTMLElement => element !== null);
}

/** The accessible name, as far as the rules here need it (not the full accname algorithm). */
export function accessibleName(element: Element): string {
  const document = element.ownerDocument;
  const labelledBy = element.getAttribute("aria-labelledby");
  if (labelledBy) {
    const text = byIds(document, labelledBy).map(textOf).join(" ").trim();
    if (text) return text;
  }
  const label = element.getAttribute("aria-label")?.trim();
  if (label) return label;
  if (element.matches(CONTROL)) {
    const labels = (element as HTMLInputElement).labels;
    const text = labels ? [...labels].map(textOf).join(" ").trim() : "";
    if (text) return text;
    if (element instanceof HTMLInputElement && ["submit", "button", "reset"].includes(element.type)) return element.value.trim();
  } else {
    const text = textOf(element).replace(/\s+/g, " ").trim();
    if (text) return text;
  }
  return element.getAttribute("title")?.trim() ?? "";
}

function isHidden(element: Element): boolean {
  for (let node: Element | null = element; node; node = node.parentElement) {
    if (node.hasAttribute("hidden") || node.getAttribute("aria-hidden") === "true") return true;
    if (node instanceof HTMLDialogElement && !node.open) return true;
  }
  return false;
}

/** Problems found under `root` (the document body by default); an empty list means none. */
export function accessibilityProblems(root: ParentNode = document.body): string[] {
  const problems: string[] = [];
  const document = root instanceof Document ? root : (root as Node).ownerDocument ?? window.document;
  const visible = (selector: string) => [...root.querySelectorAll(selector)].filter((element) => !isHidden(element));

  for (const control of visible(CONTROL)) {
    if (!accessibleName(control)) problems.push(`${describe(control)}: form control without a label`);
  }
  for (const action of visible(ACTIONABLE)) {
    if (!accessibleName(action)) problems.push(`${describe(action)}: button or link without a name`);
    if (action.parentElement?.closest("button, a[href]")) problems.push(`${describe(action)}: interactive element inside another`);
  }
  for (const dialog of visible("dialog[open], [role=dialog], [role=alertdialog]")) {
    if (!accessibleName(dialog)) problems.push(`${describe(dialog)}: dialog without a title (aria-labelledby or aria-label)`);
    if (dialog.getAttribute("aria-modal") !== "true" && !(dialog instanceof HTMLDialogElement)) problems.push(`${describe(dialog)}: dialog without aria-modal`);
  }
  for (const image of visible("img")) {
    if (!image.hasAttribute("alt")) problems.push(`${describe(image)}: image without alt`);
  }
  for (const element of root.querySelectorAll("[tabindex]")) {
    if (Number(element.getAttribute("tabindex")) > 0) problems.push(`${describe(element)}: positive tabindex breaks the focus order`);
  }
  for (const hidden of root.querySelectorAll('[aria-hidden="true"]')) {
    const focusable = [hidden, ...hidden.querySelectorAll(FOCUSABLE)].filter((element) => element.matches(FOCUSABLE) && !(element as HTMLButtonElement).disabled);
    for (const element of focusable) problems.push(`${describe(element)}: focusable inside aria-hidden`);
  }
  for (const element of root.querySelectorAll(REFERENCE_ATTRIBUTES.map((name) => `[${name}]`).join(", "))) {
    for (const name of REFERENCE_ATTRIBUTES) {
      const value = element.getAttribute(name);
      if (!value) continue;
      for (const id of value.split(/\s+/).filter(Boolean)) {
        if (!document.getElementById(id)) problems.push(`${describe(element)}: ${name} points to missing #${id}`);
      }
    }
  }
  for (const label of root.querySelectorAll("label[for]")) {
    const target = document.getElementById(label.getAttribute("for") ?? "");
    if (!target) problems.push(`${describe(label)}: label for missing #${label.getAttribute("for")}`);
    else if (!target.matches(CONTROL + ", meter, progress, output")) problems.push(`${describe(label)}: label for a non-control ${describe(target)}`);
  }
  const seen = new Map<string, number>();
  for (const element of root.querySelectorAll("[id]")) seen.set(element.id, (seen.get(element.id) ?? 0) + 1);
  for (const [id, count] of seen) if (count > 1) problems.push(`#${id}: id used ${count} times`);
  for (const element of root.querySelectorAll("[role=status], [role=alert], [aria-live]")) {
    if (element.parentElement?.closest('[aria-live="off"]')) problems.push(`${describe(element)}: live region inside aria-live=off`);
  }
  return [...new Set(problems)];
}
