import { apiIdle, apiInFlight, expect, menuOf, signIn, test } from "./support/fixtures";
import type { Login } from "./support/env";

// Scenario 1: sign-in, the menu by role, a forbidden admin URL, sign-out, a
// wrong password, and an expired session mid-use.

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

test("an expired access token is renewed by one silent refresh; without the refresh cookie the sign-in page follows", async ({ page, context, guard }) => {
  // The access token's lifetime is the server's (minutes); the expiry is
  // simulated by answering ONE chosen API call with 401, as the server does for
  // an expired token. The test picks that call: the page is idle first, and the
  // call is the single one a user action triggers. Everything after it
  // (refresh, retry, sign-out) is real; every other call reaches the server.
  guard.allowConsoleErrors(
    // Part 1: the sessions list of the sessions page, answered 401 once.
    { url: /\/v1\/sessions\?/, text: /401/, max: 1, min: 1 },
    // Part 2: the machines list of the machines page, answered 401 once...
    { url: /\/v1\/machines\?/, text: /401/, max: 1, min: 1 },
    // ...and the refresh it starts, refused by the server without the cookie.
    { url: /\/v1\/auth\/refresh$/, text: /401/, max: 1, min: 1 },
  );
  const expired = (body = { error: { code: "unauthorized", message: "token expired" } }) =>
    ({ status: 401, contentType: "application/json", body: JSON.stringify(body) });
  // Tracked from the start, so the home page's own calls count too.
  const inFlight = apiInFlight(page);
  await signIn(page, "carol");
  const refreshes: string[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/v1/auth/refresh")) refreshes.push(request.method());
  });
  await apiIdle(inFlight);

  // Part 1: one expired call is renewed by one refresh and retried.
  let sessionsAnswered = 0;
  await page.route(/\/v1\/sessions\?/, async (route) => {
    if (sessionsAnswered > 0 || new URL(page.url()).pathname !== "/sessions") return route.fallback();
    sessionsAnswered += 1;
    await route.fulfill(expired());
  });
  await page.getByTestId("nav-sessions-link").click();
  await expect(page.getByTestId("sessions-list-page-root")).toBeVisible();
  await expect.poll(() => refreshes.length).toBe(1);
  await apiIdle(inFlight);
  await expect(page.getByTestId("app-shell")).toBeVisible();
  expect(sessionsAnswered).toBe(1);
  await page.unroute(/\/v1\/sessions\?/);

  // Part 2: the refresh cookie is gone, so the next expired call cannot be renewed.
  await context.clearCookies();
  let machinesAnswered = 0;
  await page.route(/\/v1\/machines\?/, async (route) => {
    if (machinesAnswered > 0) return route.fallback();
    machinesAnswered += 1;
    await route.fulfill(expired());
  });
  await page.getByTestId("nav-machines-link").click();
  await expect(page.getByTestId("auth-login-page-root")).toBeVisible();
  await expect(page.getByTestId("auth-login-session-ended")).toBeVisible();
  expect(machinesAnswered).toBe(1);
  // Exactly one more refresh: the one the expired machines call started.
  expect(refreshes.length).toBe(2);
});
