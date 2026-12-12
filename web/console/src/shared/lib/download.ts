/**
 * The one place in the console's own code that makes a `blob:` URL. Vite
 * puts this module in a chunk of its own (`download-*.js`), the only chunk
 * the build scan allows `URL.createObjectURL` in (scripts/scan-build.mjs).
 * A file is saved through a temporary `<a download>`: never `window.open`,
 * never a navigation, never a script, worker or image source.
 */

/** What a download needs from the browser; tests pass a fake (jsdom has no object URLs). */
export interface DownloadHost {
  document: Document;
  createObjectURL: (blob: Blob) => string;
  revokeObjectURL: (url: string) => void;
  /** Runs `listener` once when the page is hidden for good (`pagehide`); returns the unsubscribe. */
  onPageHide: (listener: () => void) => () => void;
}

function browserHost(): DownloadHost {
  return {
    document,
    createObjectURL: (blob) => URL.createObjectURL(blob),
    revokeObjectURL: (url) => URL.revokeObjectURL(url),
    onPageHide: (listener) => {
      window.addEventListener("pagehide", listener, { once: true });
      return () => window.removeEventListener("pagehide", listener);
    },
  };
}

/** Longest file name kept (code points). */
export const MAX_FILE_NAME_LENGTH = 120;
/**
 * How long a blob URL lives after the click. Firefox and Safari read the
 * Blob after the click returns, so revoking at once can cancel the download;
 * leaving the page revokes it earlier.
 */
export const REVOKE_AFTER_MS = 60_000;

/** Path separators, Windows-reserved characters, C0/C1 controls. */
const UNSAFE = /[\u0000-\u001f\u007f-\u009f/\\:*?"<>|]+/gu;
/** Format characters (bidi overrides and isolates, zero-width marks, BOM) and line/paragraph separators. */
const INVISIBLE = /[\p{Cf}\u2028\u2029]/gu;
/** Device names Windows refuses as a file name, with or without an extension. */
const RESERVED = /^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\..*)?$/i;
const trimEdges = (name: string) => name.replace(/^[.\s-]+/u, "").replace(/[.\s]+$/u, "");

/**
 * A file name without path separators, control, format or reserved
 * characters, without a leading dot or a trailing dot or space, not a
 * Windows device name, at most MAX_FILE_NAME_LENGTH code points;
 * `fallback` when nothing is left.
 */
export function safeFileName(name: string, fallback = "download"): string {
  const cleaned = trimEdges(name.replace(INVISIBLE, "").replace(UNSAFE, "-"));
  const named = RESERVED.test(cleaned) ? `_${cleaned}` : cleaned;
  const cut = trimEdges(Array.from(named).slice(0, MAX_FILE_NAME_LENGTH).join(""));
  return cut || fallback;
}

/** Clicks a temporary, hidden `<a download>`; the element is removed at once. */
function clickLink(doc: Document, href: string, name: string): void {
  const link = doc.createElement("a");
  link.href = href;
  link.download = safeFileName(name);
  link.rel = "noopener";
  link.hidden = true;
  doc.body.append(link);
  try {
    link.click();
  } finally {
    link.remove();
  }
}

/**
 * Saves a Blob as a file: object URL, `<a download>` click, the link removed
 * at once, the URL revoked after REVOKE_AFTER_MS or when the page is left,
 * whichever comes first.
 */
export function saveBlob(blob: Blob, name: string, host: DownloadHost = browserHost()): void {
  const url = host.createObjectURL(blob);
  let revoked = false;
  let unsubscribe: () => void = () => undefined;
  const revoke = () => {
    if (revoked) return;
    revoked = true;
    clearTimeout(timer);
    unsubscribe();
    host.revokeObjectURL(url);
  };
  const timer = setTimeout(revoke, REVOKE_AFTER_MS);
  unsubscribe = host.onPageHide(revoke);
  clickLink(host.document, url, name);
}

/** The only paths a plain download may take: API routes of this origin. */
export const DOWNLOAD_PATH_PREFIX = "/v1/";

/**
 * Downloads a same-origin API path, such as the single-use dataset link the
 * server minted: a plain GET by the browser's download manager. The path is
 * a bearer secret: it is neither kept nor logged here.
 */
export function downloadPath(path: string, name: string, doc: Document = document): void {
  const origin = doc.location.origin;
  const target = new URL(path, origin);
  const plain = path.startsWith(DOWNLOAD_PATH_PREFIX) && !path.includes("\\");
  if (!plain || target.origin !== origin || !target.pathname.startsWith(DOWNLOAD_PATH_PREFIX)) {
    throw new Error("the download path must be an API path of this origin");
  }
  clickLink(doc, `${target.pathname}${target.search}`, name);
}
