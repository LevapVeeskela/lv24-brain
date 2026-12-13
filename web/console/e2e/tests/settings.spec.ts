import { Api } from "./support/api";
import { expect, menuOf, signIn, test } from "./support/fixtures";

// Scenario 4: settings. An admin is refused (menu, page and API); a
// super-admin changes capture.level, the audit log shows both values, then the
// change is reset.

const KEY = "capture.level";
const ROW = "admin-settings-capture-level";

// Both tests use the same key: in parallel the admin's "unchanged" read could
// meet the super-admin's change. One worker, in file order.
test.describe.configure({ mode: "serial" });

test("an admin is not offered the settings page, gets the no-access page, and the server refuses a forced write", async ({ page }) => {
  await signIn(page, "bob");
  expect(await menuOf(page)).not.toContain("nav-admin-settings-link");
  await page.goto("/admin/settings");
  await expect(page.getByTestId("app-forbidden-state")).toBeVisible();
  await expect(page.getByTestId("admin-settings-page-root")).toHaveCount(0);

  const alice = await Api.as("alice");
  const before = await alice.ok<{ value: unknown }>("GET", `/v1/settings/${KEY}`);
  const bob = await Api.as("bob");
  const sent = before.value === "full" ? "metadata" : "full";
  const forced = await bob.call("PUT", `/v1/settings/${KEY}`, { value: sent });
  expect(forced.status).toBe(403);
  const after = (await alice.ok<{ value: unknown }>("GET", `/v1/settings/${KEY}`)).value;
  expect(after, "the refused write changed nothing").not.toEqual(sent);
  expect(after).toEqual(before.value);
});

test("a super-admin changes capture.level, the audit log shows the change with both values, then resets it", async ({ page }) => {
  const alice = await Api.as("alice");
  await signIn(page, "alice");
  await page.goto("/admin/settings");
  const select = page.getByTestId(`${ROW}-select`);
  await expect(select).toBeEnabled();
  const from = await select.inputValue();
  const options = await select.locator("option").evaluateAll((items) => items.map((item) => (item as HTMLOptionElement).value));
  const to = options.find((value) => value !== from);
  if (!to) throw new Error(`${KEY} offers a single value`);

  await select.selectOption(to);
  await page.getByTestId(`${ROW}-save-btn`).click();
  await expect(page.getByTestId("admin-settings-confirm-dialog")).toBeVisible();
  await page.getByTestId("admin-settings-confirm-btn").click();
  await expect(page.getByTestId("admin-settings-confirm-dialog")).toBeHidden();
  await expect(page.getByTestId("admin-settings-saved")).toBeVisible();
  expect((await alice.ok<{ value: unknown }>("GET", `/v1/settings/${KEY}`)).value).toBe(to);

  await page.goto("/admin/audit?action=settings.changed&entityKind=setting");
  const row = page.getByTestId("admin-audit-table").locator("tr, li").filter({ hasText: KEY }).first();
  await expect(row).toBeVisible();
  const detail = row.getByTestId("admin-audit-row-detail");
  await detail.locator("summary").click();
  await expect(detail.locator("dt").first()).toBeVisible();
  const fields = Object.fromEntries(await detail.locator("dt").evaluateAll((terms) =>
    terms.map((term) => [term.textContent ?? "", term.nextElementSibling?.textContent ?? ""])));
  // The row names the stored values; "from" is null while the setting was at its default.
  expect(fields.key).toBe(KEY);
  expect(["null", from]).toContain(fields.from);
  expect(fields.to).toBe(to);

  await page.goto("/admin/settings");
  await page.getByTestId(`${ROW}-reset-btn`).click();
  await page.getByTestId("admin-settings-confirm-btn").click();
  await expect(page.getByTestId("admin-settings-confirm-dialog")).toBeHidden();
  await expect(page.getByTestId(`${ROW}-reset-btn`)).toHaveCount(0);
  expect((await alice.ok<{ value: unknown }>("GET", `/v1/settings/${KEY}`)).value).toBe(from);
});
