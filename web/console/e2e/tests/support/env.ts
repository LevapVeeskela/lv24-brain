import { existsSync, readFileSync } from "node:fs";
import path from "node:path";

/** The stand the suite runs against; `npm run e2e` sets both (see e2e/README.md). */
export function standUrl(): string {
  const url = process.env.E2E_BASE_URL;
  if (!url) throw new Error("E2E_BASE_URL is not set: start the suite with `npm run e2e`");
  return url.replace(/\/$/, "");
}

function credsDir(): string {
  const dir = process.env.E2E_CREDS_DIR;
  if (!dir || !existsSync(dir)) throw new Error("E2E_CREDS_DIR is not set or missing: start the suite with `npm run e2e`");
  return dir;
}

/** Seeded logins (e2e/README.md "Signing in"). */
export type Login = "alice" | "bob" | "carol" | "dave" | "erin";

/**
 * A seeded user's password, read at run time from the stand's state directory.
 * Never log it, never put it in a test title, an assertion message or a file.
 */
export function passwordOf(login: Login): string {
  return readFileSync(path.join(credsDir(), `${login}.txt`), "utf8").trim();
}

/** A run-unique suffix for data a test writes, so tests and runs never share it. */
export function unique(prefix: string): string {
  return `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`;
}
