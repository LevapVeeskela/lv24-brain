import { chromium, type FullConfig } from "@playwright/test";

/** Fails early with a clear message instead of Playwright's "run npx playwright install" advice. */
export default async function globalSetup(config: FullConfig): Promise<void> {
  const missing = ["E2E_BASE_URL", "E2E_CREDS_DIR", "E2E_STRICT_URL", "E2E_STRICT_CREDS_DIR"].filter((name) => !process.env[name]);
  if (missing.length > 0) {
    throw new Error(`${missing.join(", ")} not set: run the suite with \`npm run e2e\`, which starts both stands (e2e/README.md).`);
  }
  const channel = config.projects[0]?.use.channel;
  try {
    const browser = await chromium.launch({ channel });
    await browser.close();
  } catch (error) {
    const required = channel ? "Google Chrome (channel chrome)" : "the matching Chromium headless shell";
    throw new Error(
      `Playwright could not launch ${required}. Use a host where it is already installed. This suite never downloads a browser.\n` +
      `Cause: ${error instanceof Error ? error.message.split("\n")[0] : String(error)}`,
    );
  }
}
