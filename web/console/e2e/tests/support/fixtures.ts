import { expect, test as base, type BrowserContext, type ConsoleMessage, type Page, type Request } from "@playwright/test";
import { type Login, passwordOf } from "./env";

/**
 * A console error the test expects: the exact route (request URL pattern), the
 * text it must contain, and how many times at most. A declaration that never
 * matches fails the test too: an allowance nobody needs is a stale one.
 */
export interface ExpectedConsoleError {
  url: RegExp;
  text: RegExp;
  max: number;
  /**
   * Default 1. 0 only where the browser's timing decides whether the error
   * happens at all; the declaration must say why.
   */
  min?: number;
}

interface Guard {
  /** Accepts console errors that match, each at most `max` times. */
  allowConsoleErrors(...expected: ExpectedConsoleError[]): void;
  /** A page in a new, guarded browser context (a second user); closed when the test ends. */
  newPage(): Promise<Page>;
}

/** The first session probe of a signed-out document: POST /v1/auth/refresh answers 401. */
const PROBE = /\/v1\/auth\/refresh$/;

interface ConsoleError {
  text: string;
  url: string;
  /** The first refresh 401 of its document: the session probe. */
  probe: boolean;
}

interface Findings {
  violations: string[];
  errors: ConsoleError[];
  pageErrors: string[];
}

async function install(context: BrowserContext, findings: Findings): Promise<void> {
  await context.exposeBinding("__e2eCspViolation", (_source, detail: string) => void findings.violations.push(detail));
  await context.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (event) => {
      const report = (window as unknown as { __e2eCspViolation?: (detail: string) => void }).__e2eCspViolation;
      report?.(`${event.violatedDirective} blocked ${event.blockedURI || "inline"} at ${event.sourceFile}:${event.lineNumber}`);
    });
  });
  watchPages(context, findings);
}

/** Console errors not covered by the probe or a declaration, plus declarations that were never used. */
export function unexpectedErrors(errors: readonly ConsoleError[], expected: readonly ExpectedConsoleError[]): string[] {
  const left = expected.map((rule) => ({ rule, used: 0 }));
  const problems: string[] = [];
  for (const error of errors) {
    if (error.probe) continue;
    const slot = left.find(({ rule, used }) => rule.url.test(error.url) && rule.text.test(error.text) && used < rule.max);
    if (slot) slot.used += 1;
    else problems.push(`console error: ${error.text} (${error.url})`);
  }
  for (const { rule, used } of left) {
    const min = rule.min ?? 1;
    if (used < min) problems.push(`declared console error happened ${used} times, expected at least ${min}: ${rule.url} ${rule.text}`);
  }
  return problems;
}

/**
 * Every test runs under two guards, checked when it ends, in every context it
 * uses (the default one and those from `guard.newPage()`):
 * - no `securitypolicyviolation` event (the server's CSP);
 * - no page error, and no console error except the session probe's 401 once
 *   per document and the declared ones, within their counts.
 */
export const test = base.extend<{ guard: Guard }>({
  guard: [async ({ context, browser }, use, testInfo) => {
    const findings: Findings = { violations: [], errors: [], pageErrors: [] };
    const expected: ExpectedConsoleError[] = [];
    const extra: BrowserContext[] = [];
    await install(context, findings);
    await use({
      allowConsoleErrors: (...more) => void expected.push(...more),
      newPage: async () => {
        const created = await browser.newContext();
        extra.push(created);
        await install(created, findings);
        return created.newPage();
      },
    });
    await Promise.all(extra.map((created) => created.close()));
    const problems = [...findings.pageErrors, ...unexpectedErrors(findings.errors, expected)];
    if (findings.violations.length > 0 || problems.length > 0) {
      await testInfo.attach("guard", { body: [...findings.violations.map((v) => `CSP: ${v}`), ...problems].join("\n"), contentType: "text/plain" });
    }
    expect(findings.violations, "securitypolicyviolation events").toEqual([]);
    expect(problems, "console errors").toEqual([]);
  }, { auto: true }],
});

function watchPages(context: BrowserContext, findings: Findings): void {
  const watch = (page: Page) => {
    let probeSeen = false;
    // A new document, not an in-app route change: `framenavigated` also fires
    // on history.pushState (checked with this Playwright and Chrome), a
    // navigation request only for a document load.
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) probeSeen = false;
    });
    page.on("pageerror", (error) => void findings.pageErrors.push(`page error: ${error.message}`));
    page.on("console", (message: ConsoleMessage) => {
      if (message.type() !== "error") return;
      const url = message.location().url;
      const probe = !probeSeen && PROBE.test(url) && message.text().includes("401");
      if (probe) probeSeen = true;
      findings.errors.push({ text: message.text(), url, probe });
    });
  };
  context.pages().forEach(watch);
  context.on("page", watch);
}

export { expect };

/**
 * Signs in through the sign-in page. The password is typed into the
 * password field only; traces are off in this suite (playwright.config.ts),
 * so it is never recorded.
 */
export async function signIn(page: Page, login: Login | string, password = passwordOf(login as Login)): Promise<void> {
  await page.goto("/login");
  await page.getByTestId("auth-login-login-input").fill(login);
  await page.getByTestId("auth-login-password-input").fill(password);
  await page.getByTestId("auth-login-submit-btn").click();
  await expect(page.getByTestId("app-shell")).toBeVisible();
}

/** The `nav-<route id>-link` test ids of the rendered menu, in order. */
export async function menuOf(page: Page): Promise<string[]> {
  const nav = page.getByTestId("app-nav");
  await expect(nav).toBeAttached();
  return nav.locator("a[data-testid^='nav-']").evaluateAll((links) => links.map((link) => link.getAttribute("data-testid") ?? ""));
}

/**
 * API calls of a page that have not finished yet. A test that answers one
 * request itself waits for zero first, so no call of the previous page can
 * still be in flight and take the answer meant for the one it triggers.
 */
export function apiInFlight(page: Page): () => number {
  const open = new Set<Request>();
  page.on("request", (request) => {
    if (new URL(request.url()).pathname.startsWith("/v1/")) open.add(request);
  });
  const done = (request: Request) => void open.delete(request);
  page.on("requestfinished", done);
  page.on("requestfailed", done);
  return () => open.size;
}

/** Waits until the page has no API call in flight. */
export async function apiIdle(inFlight: () => number): Promise<void> {
  await expect.poll(inFlight, { message: "API calls still in flight" }).toBe(0);
}
