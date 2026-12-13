import { test } from "@playwright/test";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";

/**
 * The stand of the running test's Playwright project (playwright.config.ts):
 * "chrome" runs on the main stand, "strict" on the second one (short access
 * tokens, a reason required for admin reads). `npm run e2e` starts both and
 * passes their addresses and credentials directories in the environment.
 */
interface StandOfProject {
  url: string;
  credsDir: string;
}

function currentStand(): StandOfProject {
  let metadata: Record<string, unknown> = {};
  try {
    metadata = test.info().project.metadata as Record<string, unknown>;
  } catch {
    // Outside a test (global setup): the main stand.
  }
  const url = typeof metadata.standUrl === "string" ? metadata.standUrl : process.env.E2E_BASE_URL;
  const credsDir = typeof metadata.credsDir === "string" ? metadata.credsDir : process.env.E2E_CREDS_DIR;
  if (!url) throw new Error("the stand address is not set: start the suite with `npm run e2e`");
  if (!credsDir || !existsSync(credsDir)) throw new Error("the stand's credentials directory is not set or missing: start the suite with `npm run e2e`");
  return { url: url.replace(/\/$/, ""), credsDir };
}

/** The stand the current test runs against. */
export function standUrl(): string {
  return currentStand().url;
}

/** Seeded logins (e2e/README.md "Signing in"). */
export type Login = "alice" | "bob" | "carol" | "dave" | "erin";

/**
 * A seeded user's password, read at run time from the stand's state directory.
 * Never log it, never put it in a test title, an assertion message or a file.
 */
export function passwordOf(login: Login): string {
  return readFileSync(path.join(currentStand().credsDir, `${login}.txt`), "utf8").trim();
}

/** A run-unique suffix for data a test writes, so tests and runs never share it. */
export function unique(prefix: string): string {
  return `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`;
}
