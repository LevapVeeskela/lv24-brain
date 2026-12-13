import { expect, menuOf, signIn, test } from "./support/fixtures";
import type { Login } from "./support/env";

// Scenario 1: sign-in, the menu by role, a forbidden admin URL, sign-out and a
// wrong password. An expired session mid-use runs on the second stand
// (strict/expiry.spec.ts), where access tokens live 10 seconds.

const MINE = ["home", "sessions", "knowledge", "takeaways", "inbox", "graph", "machines", "tokens", "access", "account"];
const ADMIN = ["admin-users", "admin-machines", "admin-projects", "admin-sessions", "admin-graph", "admin-audit",
  "admin-access-audit", "admin-logs", "admin-capture", "admin-health"];
const SUPERADMIN = ["admin-settings", "admin-datasets", "admin-exchange"];
const links = (ids: string[]) => ids.map((id) => `nav-${id}-link`);

const ROLES: Array<{ login: Login; role: string; menu: string[]; forbidden: string | null }> = [
  { login: "dave", role: "viewer", menu: links(MINE), forbidden: "/admin/users" },
  { login: "carol", role: "member", menu: links(MINE), forbidden: "/admin/audit" },
  { login: "bob", role: "admin", menu: links([...MINE, ...ADMIN]), forbidden: "/admin/settings" },
  { login: "alice", role: "superadmin", menu: links([...MINE, ...ADMIN, ...SUPERADMIN]), forbidden: null },
];

for (const { login, role, menu, forbidden } of ROLES) {
  test(`${role} (${login}) sees exactly the menu of the role${forbidden ? `; ${forbidden} typed by hand shows the no-access page` : ""}`, async ({ page }) => {
    await signIn(page, login);
    await expect(page.getByTestId("app-user-role")).toHaveAttribute("data-role", role);
    expect(await menuOf(page)).toEqual(menu);
    if (forbidden) {
      await page.goto(forbidden);
      await expect(page.getByTestId("app-forbidden-state")).toBeVisible();
      // The page's own root is not rendered: no data of that page reached the screen.
      await expect(page.locator("[data-testid$='-page-root']")).toHaveCount(0);
    }
  });
}

test("sign-out ends the session: the sign-in page, and a protected URL stays behind it", async ({ page }) => {
  await signIn(page, "carol");
  await page.getByTestId("app-sign-out-btn").click();
  await expect(page.getByTestId("auth-login-page-root")).toBeVisible();
  await page.goto("/sessions");
  await expect(page.getByTestId("auth-login-page-root")).toBeVisible();
  await expect(page.getByTestId("app-shell")).toHaveCount(0);
});

test("a wrong password shows the sign-in error and signs nobody in", async ({ page, guard }) => {
  guard.allowConsoleErrors({ url: /\/v1\/auth\/login$/, text: /401/, max: 1 });
  await signIn(page, "carol");
  await page.getByTestId("app-sign-out-btn").click();
  await page.getByTestId("auth-login-login-input").fill("carol");
  await page.getByTestId("auth-login-password-input").fill("not-the-password");
  await page.getByTestId("auth-login-submit-btn").click();
  await expect(page.getByTestId("auth-login-error")).toBeVisible();
  await expect(page.getByTestId("app-shell")).toHaveCount(0);
});
