import { chromium } from "@playwright/test";

/** Fails early with a clear message instead of Playwright's "run npx playwright install" advice. */
export default async function globalSetup(): Promise<void> {
  const missing = ["E2E_BASE_URL", "E2E_CREDS_DIR", "E2E_STRICT_URL", "E2E_STRICT_CREDS_DIR"].filter((name) => !process.env[name]);
  if (missing.length > 0) {
    throw new Error(`${missing.join(", ")} not set: run the suite with \`npm run e2e\`, which starts both stands (e2e/README.md).`);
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
