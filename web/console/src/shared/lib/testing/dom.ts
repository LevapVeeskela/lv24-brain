import { cleanup } from "@testing-library/react";
import { afterAll, afterEach, beforeEach, expect } from "vitest";
import { accessibilityProblems } from "./a11y";
import { axeCheck } from "./axe";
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
/** Per file: dialog-open checks asked for, run by axe, and skipped (the state was gone or changed). */
const dialogChecks = { requested: 0, ran: 0, skipped: 0 };
/** axe runs of one state that changes while axe works; a final state still changing after them fails the test. */
const ATTEMPTS = 3;

/**
 * A dialog that just opened: our rules run at once, on exactly that state.
 * axe runs later (it is asynchronous and serialised); it checks the state only
 * if the dialog is still open when it starts and nothing changes while it runs
 * (a dialog whose content is still loading is run again, up to ATTEMPTS times).
 * Otherwise the test fails with "axe could not check this state": a requested
 * check is never dropped silently.
 */
function checkDialog(dialog: HTMLDialogElement): void {
  const label = `dialog open (${dialog.getAttribute("data-testid") ?? "dialog"})`;
  const own = accessibilityProblems().map((problem) => `${label}: ${problem}`);
  dialogChecks.requested += 1;
  checks.push((async () => {
    // A dialog that is still filling (its content loads after it opens) is run again.
    let reason = "";
    for (let attempt = 1; attempt <= ATTEMPTS; attempt += 1) {
      const result = await axeCheck(() => dialog.isConnected && dialog.open);
      if (result.status === "ran") {
        dialogChecks.ran += 1;
        return [...own, ...result.problems.map((problem) => `${label}: ${problem}`)];
      }
      reason = result.reason;
      if (reason === "state gone") break;
    }
    // Never silent: a dialog state axe could not see fails the test (await the dialog before closing it).
    dialogChecks.skipped += 1;
    return [...own, `${label}: axe could not check this state (${reason})`];
  })());
}

/** The state the test ends in: axe must see it unchanged; a state that keeps changing fails. */
async function checkFinal(): Promise<string[]> {
  const own = accessibilityProblems().map((problem) => `final state: ${problem}`);
  for (let attempt = 1; attempt <= ATTEMPTS; attempt += 1) {
    const result = await axeCheck();
    if (result.status === "ran") return [...own, ...result.problems.map((problem) => `final state: ${problem}`)];
  }
  return [...own, `final state: the DOM kept changing during ${ATTEMPTS} axe runs (a timer or request still running after the test)`];
}

function watchDialogs(): void {
  observer = new MutationObserver((records) => {
    for (const record of records) {
      const target = record.target;
      if (target instanceof HTMLDialogElement && target.open && record.oldValue === null) checkDialog(target);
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
      // Opens already observed are delivered first; later ones belong to no test.
      const pending = observer?.takeRecords() ?? [];
      observer?.disconnect();
      observer = null;
      for (const record of pending) {
        const target = record.target;
        if (target instanceof HTMLDialogElement && target.open && record.oldValue === null) checkDialog(target);
      }
      const asked = checks.length;
      const settled = await Promise.all([...checks, checkFinal()]);
      expect(settled.length - 1, "every requested accessibility check settled").toBe(asked);
      expect(settled.flat(), "accessibility").toEqual([]);
    } finally {
      // Teardown only after every axe run of this test has finished.
      cleanup();
    }
  });
  afterAll(() => {
    expect(dialogChecks.ran + dialogChecks.skipped, "every dialog check either ran or was counted as skipped").toBe(dialogChecks.requested);
  });
}
