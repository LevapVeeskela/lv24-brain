import type { Page } from "@playwright/test";
import { apiIdle, apiInFlight, expect, signIn, test } from "../support/fixtures";

// Scenario: a real access-token expiry mid-use, on the strict stand (access
// tokens live 10 seconds, `up --access-token-ttl 10`).
//
// A visible console renews its token shortly before it expires, so a request
// would never meet an expired one. To let one do so, the page's clock is
// paused after sign-in (Playwright's clock: Date and timers stop, the network
// does not), as when a laptop lid is closed: the proactive refresh does not
// run, and the server's clock lets the token expire for real. The next call
// then carries an expired token and the server answers 401 on its own.

/** The stand's access-token lifetime (run.mjs starts it with 10). */
const TTL_MS = 10_000;
/** The server accepts a token this long after its expiry (httpapi api.go, Leeway). */
const SERVER_LEEWAY_MS = 30_000;
/** Margin for the time between the last token and the pause, and clock steps. */
const MARGIN_MS = 4_000;

test.setTimeout(TTL_MS + SERVER_LEEWAY_MS + MARGIN_MS + 60_000);

/** Signs in, waits for the page to be idle, then stops its clock; returns its refresh requests from then on. */
async function signInAndPause(page: Page): Promise<{ refreshes: string[] }> {
  await page.clock.install();
  const inFlight = apiInFlight(page);
  await signIn(page, "carol");
  await apiIdle(inFlight);
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 1));
  const refreshes: string[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/v1/auth/refresh")) refreshes.push(request.method());
  });
  return { refreshes };
}

test("after a real expiry the next call is renewed by one silent refresh and retried; without the refresh cookie the sign-in page follows", async ({ page, guard }) => {
  guard.allowConsoleErrors(
    // The first page: the machines list, sent with the expired token, answered 401 by the server.
    { url: /\/v1\/machines\?/, text: /401/, max: 1, min: 1 },
    // The second page: the same call, the same answer.
    { url: /\/v1\/machines\?/, text: /401/, max: 1, min: 1 },
    // The second page: its refresh without the cookie, refused by the server.
    { url: /\/v1\/auth\/refresh$/, text: /401/, max: 1, min: 1 },
  );
  // Two signed-in pages in two browser contexts, so one waiting period covers both cases.
  const renewed = await signInAndPause(page);
  const cookieless = await guard.newPage();
  const ended = await signInAndPause(cookieless);
  await cookieless.context().clearCookies();
  const machineCalls = { renewed: 0, ended: 0 };
  page.on("request", (request) => void (/\/v1\/machines\?/.test(request.url()) && (machineCalls.renewed += 1)));
  cookieless.on("request", (request) => void (/\/v1\/machines\?/.test(request.url()) && (machineCalls.ended += 1)));

  // Real time passes; the pages' clocks stand still, so neither renews its token.
  await new Promise((resolve) => setTimeout(resolve, TTL_MS + SERVER_LEEWAY_MS + MARGIN_MS));

  // With the cookie: the expired call starts exactly one refresh, the retry succeeds.
  await page.getByTestId("nav-machines-link").click();
  await expect(page.getByTestId("machines-list-page-root")).toBeVisible();
  // Not apiIdle here: Playwright reports no requestfinished for the 401 the
  // paused page answered with a retry, so the request counter would stay at 1.
  await expect(page.getByTestId("machines-table")).toBeVisible();
  await expect(page.getByTestId("app-shell")).toBeVisible();
  expect(renewed.refreshes).toEqual(["POST"]);
  expect(machineCalls.renewed).toBe(2);

  // Without the cookie: the refresh is refused and the sign-in page says the session ended.
  await cookieless.getByTestId("nav-machines-link").click();
  await expect(cookieless.getByTestId("auth-login-page-root")).toBeVisible();
  await expect(cookieless.getByTestId("auth-login-session-ended")).toBeVisible();
  expect(ended.refreshes).toEqual(["POST"]);
  expect(machineCalls.ended).toBe(1);
});
