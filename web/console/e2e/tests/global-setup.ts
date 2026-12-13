import { chromium } from "@playwright/test";

/** Fails early with a clear message instead of Playwright's "run npx playwright install" advice. */
export default async function globalSetup(): Promise<void> {
  if (!process.env.E2E_BASE_URL || !process.env.E2E_CREDS_DIR) {
    throw new Error("E2E_BASE_URL and E2E_CREDS_DIR are not set: run the suite with `npm run e2e` (e2e/README.md).");
  }
  try {
    const browser = await chromium.launch({ channel: "chrome" });
    await browser.close();
  } catch (error) {
    throw new Error(
      "Google Chrome is not installed where Playwright looks for it (channel \"chrome\"). Install Chrome " +
      "from its vendor; this suite never downloads a browser (do not run `npx playwright install`).\n" +
      `Cause: ${error instanceof Error ? error.message.split("\n")[0] : String(error)}`,
    );
  }
}
