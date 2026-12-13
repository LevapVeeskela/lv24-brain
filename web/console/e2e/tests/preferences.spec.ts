import type { Page } from "@playwright/test";
import { expect, signIn, test } from "./support/fixtures";

// Scenario 8: language and theme. The rest of the suite runs in en; these
// tests switch explicitly.

/** The per-language dictionary chunks of the production build (vite names them after the module). */
const LANGUAGE_CHUNK = /\/assets\/(ru|zh)-[\w-]+\.js$/;

function languageChunks(page: Page): string[] {
  const seen: string[] = [];
  page.on("request", (request) => {
    const match = LANGUAGE_CHUNK.exec(new URL(request.url()).pathname);
    if (match?.[1]) seen.push(match[1]);
  });
  return seen;
}

/** Records `data-theme` of <html> when DOMContentLoaded fires, before any paint the app makes. */
async function themeAtDomContentLoaded(page: Page): Promise<void> {
  await page.addInitScript(() => {
    document.addEventListener("DOMContentLoaded", () => {
      (window as unknown as { __e2eTheme?: string | null }).__e2eTheme = document.documentElement.getAttribute("data-theme");
    }, { once: true });
  });
}

const storedTheme = (page: Page) => page.evaluate(() => (window as unknown as { __e2eTheme?: string | null }).__e2eTheme);

test("switching to Russian and the light theme: only the ru chunk loads, lang follows, both survive a reload", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await themeAtDomContentLoaded(page);
  const chunks = languageChunks(page);
  await signIn(page, "carol");
  expect(chunks).toEqual([]);

  await page.getByTestId("app-locale-select").selectOption("ru");
  await expect(page.locator("html")).toHaveAttribute("lang", "ru");
  await page.getByTestId("app-theme-select").selectOption("light");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  expect(chunks).toEqual(["ru"]);

  for (let reload = 0; reload < 2; reload += 1) {
    chunks.length = 0;
    await page.reload();
    await expect(page.getByTestId("app-shell")).toBeVisible();
    expect(await storedTheme(page), "data-theme at DOMContentLoaded").toBe("light");
    await expect(page.locator("html")).toHaveAttribute("lang", "ru");
    await expect(page.getByTestId("app-locale-select")).toHaveValue("ru");
    await expect(page.getByTestId("app-theme-select")).toHaveValue("light");
    expect(chunks).toEqual(["ru"]);
  }
});

test("a stored zh with a stored light theme on a dark system: theme before first paint, only the zh chunk", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  // The document's session probe (its boot refresh, answered 401) must be in
  // before the reload: the guard allows one probe per document and counts a
  // new document from its navigation request, so a probe of this document
  // that comes in after the reload has started would count as a second one.
  const probe = page.waitForEvent("console", (message) =>
    message.type() === "error" && /\/v1\/auth\/refresh$/.test(message.location().url));
  await page.goto("/login");
  await probe;
  await page.evaluate(() => {
    localStorage.setItem("lv24-brain-console.locale", "zh");
    localStorage.setItem("lv24-brain-console.theme", "light");
  });
  await themeAtDomContentLoaded(page);
  const chunks = languageChunks(page);
  await page.reload();
  await expect(page.getByTestId("auth-login-page-root")).toBeVisible();
  expect(await storedTheme(page)).toBe("light");
  await expect(page.locator("html")).toHaveAttribute("lang", "zh");
  expect(chunks).toEqual(["zh"]);
  // Only language and theme are kept in web storage.
  const keys = await page.evaluate(() => [...Object.keys(localStorage), ...Object.keys(sessionStorage)].sort());
  expect(keys).toEqual(["lv24-brain-console.locale", "lv24-brain-console.theme"]);
});
