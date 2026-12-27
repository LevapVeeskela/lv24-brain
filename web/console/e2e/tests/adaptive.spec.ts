import type { Locator, Page } from "@playwright/test";
import type { Login } from "./support/env";
import { expect, signIn, test } from "./support/fixtures";

// Scenario 9: adaptive smoke at 375 px. Tables are cards, dialogs are
// full-screen, and six key pages have no horizontal scroll.

const PHONE = { width: 375, height: 812 };

const PAGES: Array<{ login: Login; path: string; root: string; cards?: string }> = [
  { login: "carol", path: "/", root: "home-dashboard-page-root" },
  { login: "carol", path: "/sessions", root: "sessions-list-page-root" },
  { login: "carol", path: "/knowledge?project=apollo&scope=all", root: "knowledge-browse-page-root" },
  { login: "carol", path: "/tokens", root: "tokens-list-page-root", cards: "tokens-table" },
  { login: "bob", path: "/admin/users", root: "admin-users-page-root", cards: "admin-users-table" },
  { login: "bob", path: "/admin/audit", root: "admin-audit-page-root", cards: "admin-audit-table" },
];

const noHorizontalScroll = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);

async function expectFullScreen(page: Page, dialog: Locator): Promise<void> {
  await expect(dialog).toBeVisible();
  const box = await dialog.boundingBox();
  expect(box).not.toBeNull();
  expect(Math.round(box?.width ?? 0)).toBe(PHONE.width);
  expect(Math.round(box?.height ?? 0)).toBeGreaterThanOrEqual(PHONE.height - 1);
  expect(await noHorizontalScroll(page)).toBeLessThanOrEqual(0);
}

for (const login of ["carol", "bob"] as const) {
  test(`phone width, ${login}'s pages: no horizontal scroll, tables as cards`, async ({ page }) => {
    await page.setViewportSize(PHONE);
    await signIn(page, login);
    for (const item of PAGES.filter((entry) => entry.login === login)) {
      await page.goto(item.path);
      await expect(page.getByTestId(item.root)).toBeVisible();
      await expect(page.getByTestId("app-nav")).toBeHidden();
      if (item.cards) {
        await expect(page.getByTestId(item.cards)).toHaveAttribute("data-layout", "cards");
      }
      await expect(page.locator("main table:visible")).toHaveCount(0);
      expect(await noHorizontalScroll(page), `${item.path} scrolls sideways`).toBeLessThanOrEqual(0);
    }
  });
}

test("the tablet search keeps the query readable and restores the admin's author filter", async ({ page }) => {
  await page.setViewportSize({ width: 768, height: 900 });
  await signIn(page, "bob");
  await page.goto("/knowledge?project=apollo");
  const scope = page.getByTestId("knowledge-scope-select");
  const search = page.getByTestId("knowledge-search-input");
  await expect(scope).toHaveValue("mine");
  await search.fill("apollo");
  await expect(page.getByTestId("knowledge-search-scope")).toBeVisible();
  await expect(scope).toHaveCount(0);
  await expect(page.getByTestId("knowledge-audit-notice")).toBeVisible();
  const widthInEm = await search.evaluate((field) => field.clientWidth / parseFloat(getComputedStyle(field).fontSize));
  expect(widthInEm).toBeGreaterThanOrEqual(12);
  expect(await noHorizontalScroll(page)).toBeLessThanOrEqual(0);
  await search.press("Escape");
  await expect(search).toHaveValue("");
  await expect(scope).toHaveValue("mine");
  await expect(page.getByTestId("knowledge-audit-notice")).toHaveCount(0);
});

test("phone width: dialogs fill the screen", async ({ page }) => {
  await page.setViewportSize(PHONE);
  await signIn(page, "carol");
  await page.goto("/tokens");
  await page.getByTestId("tokens-revoke-btn").first().click();
  const revoke = page.getByTestId("tokens-revoke-dialog");
  await expectFullScreen(page, revoke);
  await revoke.getByTestId("tokens-revoke-cancel-btn").click();
  await expect(revoke).toBeHidden();

  await page.getByTestId("app-nav-toggle-btn").click();
  await expect(page.getByTestId("app-nav")).toBeVisible();
  await page.getByTestId("nav-account-link").click();
  await expect(page.getByTestId("account-settings-page-root")).toBeVisible();
  await expect(page.getByTestId("app-nav")).toBeHidden();
});
