import { cleanup } from "@testing-library/react";
import { afterEach, beforeEach, expect } from "vitest";
import { accessibilityProblems } from "./a11y";
import { axeProblems } from "./axe";
import { evaluateMediaQuery } from "./viewport";

/**
 * Test-only DOM setup for files that opt in with `// @vitest-environment jsdom`:
 * a `matchMedia` answering for a settable viewport width, a minimal
 * `<dialog>.showModal()` (jsdom has none), and cleanup after each test.
 * Accessibility: the state a test ends in (loaded, empty, error …) and every
 * state in which a dialog has just opened are checked with the rules of
 * `./a11y` and with axe-core (`./axe`); problems fail the test.
 */

interface MediaList { query: string; listeners: Set<() => void> }
const lists = new Set<MediaList>();
let viewportWidth = 1280;

/** Changes the viewport width and notifies every `matchMedia` listener. */
export function setViewport(width: number): void {
  viewportWidth = width;
  for (const list of lists) for (const listener of list.listeners) listener();
}

function installMatchMedia(): void {
  window.matchMedia = (query: string) => {
    const list: MediaList = { query, listeners: new Set() };
    lists.add(list);
    return {
      get matches() {
        return evaluateMediaQuery(query, viewportWidth);
      },
      media: query,
      onchange: null,
      addEventListener: (_type: string, listener: () => void) => list.listeners.add(listener),
      removeEventListener: (_type: string, listener: () => void) => list.listeners.delete(listener),
      addListener: (listener: () => void) => list.listeners.add(listener),
      removeListener: (listener: () => void) => list.listeners.delete(listener),
      dispatchEvent: () => true,
    } as unknown as MediaQueryList;
  };
}

function installDialog(): void {
  const proto = HTMLDialogElement.prototype;
  if (typeof proto.showModal !== "function") {
    proto.showModal = function showModal(this: HTMLDialogElement) {
      this.setAttribute("open", "");
    };
  }
  if (typeof proto.close !== "function") {
    proto.close = function close(this: HTMLDialogElement) {
      this.removeAttribute("open");
      this.dispatchEvent(new Event("close"));
    };
  }
}

/** Pressing Escape in a modal dialog: the browser fires a cancelable `cancel` event on it. */
export function pressEscapeIn(dialog: HTMLElement): void {
  dialog.dispatchEvent(new Event("cancel", { cancelable: true }));
}

/** Accessibility checks of one test: dialog-open states queue theirs while the test runs. */
let checks: Array<Promise<string[]>> = [];
let observer: MutationObserver | null = null;

/**
 * Our rules run at once; axe-core is asynchronous and starts at once, so for a
 * dialog that closes within the same tick it may see the closed state.
 */
function checkNow(label: string): void {
  const own = accessibilityProblems().map((problem) => `${label}: ${problem}`);
  checks.push(axeProblems().then((found) => [...own, ...found.map((problem) => `${label}: ${problem}`)]));
}

function watchDialogs(): void {
  observer = new MutationObserver((records) => {
    for (const record of records) {
      const target = record.target;
      if (target instanceof HTMLDialogElement && target.open && record.oldValue === null) checkNow(`dialog open (${target.getAttribute("data-testid") ?? "dialog"})`);
    }
  });
  observer.observe(document.body, { subtree: true, attributes: true, attributeFilter: ["open"], attributeOldValue: true });
}

/** Registers the DOM setup for the current test file. */
export function useDom(width = 1280): void {
  beforeEach(() => {
    checks = [];
    watchDialogs();
    lists.clear();
    viewportWidth = width;
    installMatchMedia();
    installDialog();
    window.localStorage.clear();
    document.documentElement.removeAttribute("data-theme");
    document.documentElement.lang = "en";
  });
  afterEach(async () => {
    try {
      observer?.disconnect();
      checkNow("final state");
      const problems = (await Promise.all(checks)).flat();
      expect(problems, "accessibility").toEqual([]);
    } finally {
      observer = null;
      cleanup();
    }
  });
}
