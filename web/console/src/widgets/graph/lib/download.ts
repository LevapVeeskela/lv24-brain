/** `brain-graph-<scope>-<YYYYMMDD-HHMM>.<ext>`: a stable, file-system-safe name. */
export function exportFileName(scope: string, extension: "png" | "json", now: Date = new Date()): string {
  const pad = (value: number) => String(value).padStart(2, "0");
  const stamp = `${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}`;
  const safeScope = scope.replace(/[^a-z0-9-]+/gi, "-").replace(/^-+|-+$/g, "") || "me";
  return `brain-graph-${safeScope}-${stamp}.${extension}`;
}
