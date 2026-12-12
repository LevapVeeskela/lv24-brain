import { cleanup } from "@testing-library/react";
import { afterEach, beforeEach } from "vitest";
import { evaluateMediaQuery } from "./viewport";

/**
 * Test-only DOM setup for files that opt in with `// @vitest-environment jsdom`:
 * a `matchMedia` answering for a settable viewport width, a minimal
 * `<dialog>.showModal()` (jsdom has none), and cleanup after each test.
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

/** Registers the DOM setup for the current test file. */
export function useDom(width = 1280): void {
  beforeEach(() => {
    lists.clear();
    viewportWidth = width;
    installMatchMedia();
    installDialog();
    window.localStorage.clear();
    document.documentElement.removeAttribute("data-theme");
    document.documentElement.lang = "en";
  });
  afterEach(() => cleanup());
}
