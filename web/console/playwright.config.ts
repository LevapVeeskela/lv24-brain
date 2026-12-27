import { defineConfig, devices } from "@playwright/test";
import os from "node:os";
import path from "node:path";

/**
 * Console end-to-end suite (e2e/README.md "End-to-end suite"). Run it with
 * `npm run e2e`: that builds the console, starts and seeds a stand, sets
 * E2E_BASE_URL and E2E_CREDS_DIR, runs this config and takes the stand down.
 *
 * - Browser: installed Chrome by default, optional preinstalled Chromium headless shell. The suite never
 *   downloads a browser. e2e/tests/global-setup.ts fails with a clear message
 *   when Chrome is missing.
 * - Traces and videos are off: a trace records typed values (the password),
 *   request headers (the bearer token) and cookies (the refresh token).
 *   Screenshots are taken on failure only; the password field is a
 *   type=password input, so it shows dots.
 * - A failed locator assertion writes error-context.md with the page's
 *   accessibility snapshot, which lists text-box values (a typed password
 *   too); e2e/tests/support/redact-reporter.ts removes them when the test ends.
 *   Keep it in `reporter`; run.mjs refuses a `--reporter` override.
 * - Output stays outside the repository (the OS temp directory).
 * - Two projects on two stands: "chrome" runs every spec outside
 *   e2e/tests/strict on the main stand (the server's default access-token
 *   lifetime, no reason required); "strict" runs e2e/tests/strict on a second
 *   stand started with `--access-token-ttl 10 --require-reason`. A short
 *   lifetime on the main stand would make the other tests' console errors
 *   depend on timing.
 */
const shell = process.env.E2E_HEADLESS_SHELL === "1";
if (shell && process.env.E2E_HEADED === "1") {
  throw new Error("E2E_HEADLESS_SHELL requires headless mode. Unset E2E_HEADED.");
}
const desktop = { ...devices["Desktop Chrome"], viewport: { width: 1280, height: 900 } };
const outputRoot = path.join(os.tmpdir(), "lv24-brain-console-e2e-output");

export default defineConfig({
  testDir: "e2e/tests",
  testMatch: "**/*.spec.ts",
  globalSetup: "./e2e/tests/global-setup.ts",
  outputDir: path.join(outputRoot, "results"),
  fullyParallel: true,
  workers: Number(process.env.E2E_WORKERS ?? 2),
  retries: 0,
  forbidOnly: true,
  timeout: 60_000,
  expect: { timeout: 10_000 },
  reporter: [["list"], ["./e2e/tests/support/redact-reporter.ts"]],
  use: {
    baseURL: process.env.E2E_BASE_URL,
    channel: shell ? undefined : "chrome",
    headless: process.env.E2E_HEADED !== "1",
    locale: "en-US",
    colorScheme: "dark",
    trace: "off",
    video: "off",
    screenshot: "only-on-failure",
    acceptDownloads: true,
    launchOptions: {
      // Lets headless Chrome fall back to software WebGL where there is no GPU.
      args: ["--enable-unsafe-swiftshader"],
    },
  },
  projects: [
    {
      name: "chrome",
      testIgnore: "**/strict/**",
      metadata: { standUrl: process.env.E2E_BASE_URL, credsDir: process.env.E2E_CREDS_DIR },
      use: { ...desktop, baseURL: process.env.E2E_BASE_URL },
    },
    {
      name: "strict",
      testDir: "e2e/tests/strict",
      metadata: { standUrl: process.env.E2E_STRICT_URL, credsDir: process.env.E2E_STRICT_CREDS_DIR },
      use: { ...desktop, baseURL: process.env.E2E_STRICT_URL },
    },
  ],
});
