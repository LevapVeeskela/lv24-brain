/** Delay before the object URL of a download is revoked. */
export const REVOKE_AFTER_MS = 10_000;

/**
 * Saves a Blob as a file: an object URL on an `<a download>`, revoked shortly
 * after the click. The URL is only a download link (never a script, worker or
 * image source), so the CSP does not come into play.
 */
export function downloadBlob(blob: Blob, fileName: string, doc: Document = document): void {
  const url = URL.createObjectURL(blob);
  const anchor = doc.createElement("a");
  anchor.href = url;
  anchor.download = fileName;
  anchor.rel = "noopener";
  anchor.hidden = true;
  doc.body.appendChild(anchor);
  try {
    anchor.click();
  } finally {
    anchor.remove();
    // Revoke once the browser's download manager has taken the URL.
    setTimeout(() => URL.revokeObjectURL(url), REVOKE_AFTER_MS);
  }
}

/** `brain-graph-<scope>-<YYYYMMDD-HHMM>.<ext>`: a stable, file-system-safe name. */
export function exportFileName(scope: string, extension: "png" | "json", now: Date = new Date()): string {
  const pad = (value: number) => String(value).padStart(2, "0");
  const stamp = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}`;
  const safeScope = scope.replace(/[^a-z0-9-]+/gi, "-").replace(/^-+|-+$/g, "") || "me";
  return `brain-graph-${safeScope}-${stamp}.${extension}`;
}
