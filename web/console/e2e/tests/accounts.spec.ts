import { randomBytes } from "node:crypto";
import { Api } from "./support/api";
import { unique } from "./support/env";
import { apiIdle, apiInFlight, expect, signIn, test } from "./support/fixtures";

// Scenario 5: an admin disables a member; the member's open page is signed out
// on its next call and sign-in answers as for a wrong password; enabling the
// account lets the member in again. The member is created for this test only.

test("disable signs the member out on the next call and refuses sign-in like a wrong password; enable restores it", async ({ page, guard }) => {
  guard.allowConsoleErrors(
    // After the disable the member's page makes exactly one call: the machines
    // page's list (its only call; the page was idle before, and the console does
    // not poll). The server refuses it, then the refresh it starts.
    { url: /\/v1\/machines\?/, text: /401/, max: 1, min: 1 },
    { url: /\/v1\/auth\/refresh$/, text: /401/, max: 1, min: 1 },
    // Both refused sign-ins (disabled, then a wrong password).
    { url: /\/v1\/auth\/login$/, text: /401/, max: 2 },
  );
  const login = unique("member").replace(/[^a-z0-9-]/g, "");
  // A throwaway password for a throwaway user, kept in memory only.
  const password = `E2e-${randomBytes(18).toString("base64url")}`;
  const alice = await Api.as("alice");
  const created = await alice.ok<{ id: string }>("POST", "/v1/users", { login, displayName: "Disposable member", password, role: "member" });

  // Tracked from the start, so the home page's own calls count too.
  const inFlight = apiInFlight(page);
  await signIn(page, login, password);
  const admin = await guard.newPage();
  await signIn(admin, "bob");
  await admin.goto(`/admin/users/${created.id}`);
  await admin.getByTestId("admin-user-disable-btn").click();
  await admin.getByTestId("admin-users-disable-confirm-btn").click();
  await expect(admin.getByTestId("admin-user-disabled")).toBeVisible();

  // The member's open page: its next call is refused and the console leaves.
  await apiIdle(inFlight);
  await page.getByTestId("nav-machines-link").click();
  await expect(page.getByTestId("auth-login-page-root")).toBeVisible();

  await page.getByTestId("auth-login-login-input").fill(login);
  await page.getByTestId("auth-login-password-input").fill(password);
  const first = page.waitForResponse((response) => response.url().endsWith("/v1/auth/login"));
  await page.getByTestId("auth-login-submit-btn").click();
  expect((await first).status()).toBe(401);
  const refused = page.getByTestId("auth-login-error");
  await expect(refused).toBeVisible();
  const disabledText = await refused.textContent();

  await page.getByTestId("auth-login-password-input").fill(`${password}-wrong`);
  const second = page.waitForResponse((response) => response.url().endsWith("/v1/auth/login"));
  await page.getByTestId("auth-login-submit-btn").click();
  expect((await second).status()).toBe(401);
  await expect(refused).toBeVisible();
  expect(await refused.textContent(), "a disabled account answers like a wrong password").toBe(disabledText);

  await admin.getByTestId("admin-user-enable-btn").click();
  await admin.getByTestId("admin-users-enable-confirm-btn").click();
  await expect(admin.getByTestId("admin-user-enabled")).toBeVisible();
  await signIn(page, login, password);
  await expect(page.getByTestId("app-user-name")).toBeVisible();
});
