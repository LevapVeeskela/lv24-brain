// @vitest-environment jsdom
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiSessionGateway, InMemorySessionGateway, type SessionGateway } from "@/entities/session";
import {
  ALICE_PASSWORD, BOB_PASSWORD, FakeAuthServer, fakeChannelHub, fakeLocks, tabDeps, type FakeServerOptions,
} from "@/entities/session/testing";
import { useDom } from "@/shared/lib/testing/dom";
import { SessionRetryError } from "@/shared/api";
import { routeById } from "@/shared/config";
import { principalFor, renderApp } from "./testing/renderApp";

useDom(1280);

const gateways: ApiSessionGateway[] = [];
afterEach(() => {
  for (const gateway of gateways.splice(0)) gateway.dispose();
  vi.useRealTimers();
});

function apiGateway(
  server: FakeAuthServer,
  shared = { locks: fakeLocks(), channel: null as ReturnType<ReturnType<typeof fakeChannelHub>["channel"]> | null },
  overrides: Parameters<typeof tabDeps>[2] = {},
) {
  const gateway = new ApiSessionGateway(tabDeps(server, shared, overrides));
  gateways.push(gateway);
  return gateway;
}

function signInPage(path = "/login", options: FakeServerOptions = {}) {
  const server = new FakeAuthServer(options);
  const gateway = apiGateway(server);
  const view = renderApp({ path, gateway });
  return { ...view, server, gateway };
}

async function fill(login: string, password: string) {
  const user = userEvent.setup();
  await user.type(await screen.findByTestId("auth-login-login-input"), login);
  await user.type(screen.getByTestId("auth-login-password-input"), password);
  return user;
}

const passwordInput = () => screen.getByTestId<HTMLInputElement>("auth-login-password-input");

describe("the sign-in page", () => {
  it("is a labelled local form with the right autocomplete; focus starts on the login", async () => {
    signInPage();
    const login = await screen.findByTestId<HTMLInputElement>("auth-login-login-input");
    expect(login.getAttribute("autocomplete")).toBe("username");
    expect(passwordInput().getAttribute("autocomplete")).toBe("current-password");
    expect(passwordInput().type).toBe("password");
    expect(screen.getByLabelText("Login")).toBe(login);
    expect(screen.getByLabelText("Password")).toBe(passwordInput());
    expect(document.activeElement).toBe(login);
    // Display settings without signing in; no sign-up link.
    expect(screen.getByTestId("app-locale-select")).toBeTruthy();
    expect(screen.getByTestId("app-theme-select")).toBeTruthy();
    expect(screen.queryByText(/sign up|register/i)).toBeNull();
  });

  it("signs in with Enter and goes to a safe return_to", async () => {
    const { router, server } = signInPage("/login?return_to=%2Fsessions%3Ftab%3Dx");
    const user = await fill("alice", ALICE_PASSWORD);
    await user.keyboard("{Enter}");
    await screen.findByTestId("app-shell");
    expect(router.state.location.pathname).toBe("/sessions");
    expect(router.state.location.search).toBe("?tab=x");
    expect(server.calls).toContain("POST /v1/auth/login");
  });

  it.each(["//evil.example.test/x", "https://evil.example.test/", "/v1/auth/me", "/login", "/a/../b"])(
    "ignores a hostile return_to %s and goes home", async (target) => {
      const { router } = signInPage(`/login?return_to=${encodeURIComponent(target)}`);
      const user = await fill("alice", ALICE_PASSWORD);
      await user.click(screen.getByTestId("auth-login-submit-btn"));
      await screen.findByTestId("app-shell");
      expect(router.state.location.pathname).toBe("/");
    },
  );

  it("sends a signed-in visitor of /login on to return_to", async () => {
    const { router } = renderApp({ role: "member", path: "/login?return_to=%2Fmachines" });
    await screen.findByTestId("app-shell");
    expect(router.state.location.pathname).toBe("/machines");
  });

  it("validates before sending: focus goes to the first empty field", async () => {
    const { server } = signInPage();
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("auth-login-submit-btn"));
    expect(screen.getByText("Enter your login.")).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByTestId("auth-login-login-input"));
    await user.type(screen.getByTestId("auth-login-login-input"), "alice{Enter}");
    expect(screen.getByText("Enter your password.")).toBeTruthy();
    expect(document.activeElement).toBe(passwordInput());
    expect(server.calls).not.toContain("POST /v1/auth/login");
  });

  it("wrong password: one generic message, the password cleared and focused, nothing kept", async () => {
    const { session, router } = signInPage();
    const user = await fill("alice", "wrong-secret");
    await user.keyboard("{Enter}");
    const error = await screen.findByTestId("auth-login-error");
    expect(error.textContent).toBe("The login or password is not correct.");
    expect(error.getAttribute("data-error-kind")).toBe("invalid_credentials");
    expect(passwordInput().value).toBe("");
    expect(document.activeElement).toBe(passwordInput());
    expect(JSON.stringify(session)).not.toContain("wrong-secret");
    const { pathname, search, hash } = router.state.location;
    expect(`${pathname}${search}${hash}`).not.toContain("wrong-secret");
  });

  it("rate limited: the wait counts down and the button stays disabled until it ends", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    signInPage("/login", { rateLimitSeconds: 2 });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    await user.type(await screen.findByTestId("auth-login-login-input"), "alice");
    await user.type(passwordInput(), "x{Enter}");
    expect((await screen.findByTestId("auth-login-countdown")).textContent).toContain("2 s");
    expect(screen.getByTestId<HTMLButtonElement>("auth-login-submit-btn").disabled).toBe(true);
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    expect(screen.getByTestId("auth-login-countdown").textContent).toContain("1 s");
    await act(() => vi.advanceTimersByTimeAsync(1_100));
    expect(screen.queryByTestId("auth-login-error")).toBeNull();
    expect(screen.getByTestId<HTMLButtonElement>("auth-login-submit-btn").disabled).toBe(false);
  });

  it("console_check_failed names the setting", async () => {
    signInPage("/login", { consoleCheckFails: true });
    const user = await fill("alice", ALICE_PASSWORD);
    await user.keyboard("{Enter}");
    const error = await screen.findByTestId("auth-login-error");
    expect(error.getAttribute("data-error-kind")).toBe("console_check");
    expect(error.textContent).toContain("BRAIN_PUBLIC_URL");
    expect(error.textContent).toContain(window.location.origin);
  });

  it.each([
    ["network", () => Promise.reject(new TypeError("offline")), "The server cannot be reached."],
    ["server", () => Promise.resolve(new Response("{}", { status: 503 })), "The server failed to answer."],
  ] as const)("shows the %s error", async (kind, failure, text) => {
    const server = new FakeAuthServer();
    const deps = tabDeps(server, { locks: fakeLocks(), channel: null });
    const gateway = new ApiSessionGateway({
      ...deps,
      fetch: (request) => (new URL(request.url).pathname === "/v1/auth/login" ? failure() : server.fetch(request)),
    });
    gateways.push(gateway);
    renderApp({ path: "/login", gateway });
    const user = await fill("alice", ALICE_PASSWORD);
    await user.keyboard("{Enter}");
    const error = await screen.findByTestId("auth-login-error");
    expect(error.getAttribute("data-error-kind")).toBe(kind);
    expect(error.textContent).toContain(text);
  });

  it("shows the OIDC button with the server's name as text, and the right start URL", async () => {
    signInPage("/login?return_to=%2Fknowledge", { oidc: { displayName: "<b>Example SSO</b>", loginPath: "/v1/auth/oidc/login" } });
    const button = await screen.findByTestId<HTMLAnchorElement>("auth-login-oidc-btn");
    expect(button.textContent).toBe("Sign in with <b>Example SSO</b>");
    expect(button.querySelector("b")).toBeNull();
    expect(button.getAttribute("href")).toBe("/v1/auth/oidc/login?client=web&return_to=%2Fknowledge");
  });

  it("shows no OIDC button when the server offers none", async () => {
    signInPage();
    await screen.findByTestId("auth-login-form");
    await waitFor(() => expect(screen.queryByTestId("auth-login-oidc-btn")).toBeNull());
  });

  it("show/hide password works from the keyboard", async () => {
    signInPage();
    const user = userEvent.setup();
    const toggle = await screen.findByTestId("auth-login-password-toggle-btn");
    toggle.focus();
    await user.keyboard(" ");
    expect(passwordInput().type).toBe("text");
    // One accessible state: the label stays, aria-pressed carries the state.
    expect(toggle.getAttribute("aria-pressed")).toBe("true");
    expect(toggle.textContent).toBe("Show password");
    await user.keyboard("{Enter}");
    expect(passwordInput().type).toBe("password");
    expect(toggle.getAttribute("aria-pressed")).toBe("false");
    expect(toggle.textContent).toBe("Show password");
  });

  it("the form is a POST to the page itself, so credentials never land in a query string", async () => {
    signInPage();
    const form = await screen.findByTestId("auth-login-form");
    expect(form.getAttribute("method")).toBe("post");
    expect(form.getAttribute("action")).toBe("");
  });

  it("explains console_check_failed on bootstrap", async () => {
    const server = new FakeAuthServer({ consoleCheckFails: true });
    server.seedSession();
    renderApp({ path: "/login", gateway: apiGateway(server) });
    const notice = await screen.findByTestId("auth-login-bootstrap-error");
    expect(notice.textContent).toContain("BRAIN_PUBLIC_URL");
  });
});

describe("the session in the shell", () => {
  it("shows the display name and the role badge of the real principal", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    renderApp({ path: "/", gateway: apiGateway(server) });
    expect((await screen.findByTestId("app-user-name")).textContent).toBe("Alice");
    expect(screen.getByTestId("app-user-role").textContent).toBe("Super-administrator");
    expect(screen.getByTestId("nav-section-superadmin")).toBeTruthy();
  });

  it("falls back to the login when there is no display name", async () => {
    const gateway: SessionGateway = new InMemorySessionGateway({ ...principalFor("member"), displayName: "" });
    renderApp({ path: "/", gateway });
    expect((await screen.findByTestId("app-user-name")).textContent).toBe("alice");
  });

  it("sign-out goes to the sign-in page without the session-ended notice", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const { router } = renderApp({ path: "/machines", gateway: apiGateway(server) });
    await userEvent.setup().click(await screen.findByTestId("app-sign-out-btn"));
    await screen.findByTestId("auth-login-page-root");
    expect(router.state.location.pathname).toBe("/login");
    expect(screen.queryByTestId("auth-login-session-ended")).toBeNull();
    expect(server.jar).toBeNull();
  });

  it("a session that ends mid-work lands on /login with return_to and one notice", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const gateway = apiGateway(server);
    const { router } = renderApp({ path: "/sessions?tab=x", gateway });
    await screen.findByTestId("app-shell");
    server.expireTokens();
    server.jar = null; // the refresh cookie is gone or revoked
    await act(async () => {
      await gateway.client.GET("/v1/sessions");
    });
    const notice = await screen.findByTestId("auth-login-session-ended");
    expect(notice.textContent).toContain("Your session ended. Sign in again.");
    expect(notice.getAttribute("data-reason")).toBe("expired");
    expect(router.state.location.pathname).toBe("/login");
    expect(new URLSearchParams(router.state.location.search).get("return_to")).toBe("/sessions?tab=x");
  });

  it("the ended notice can be dismissed, and is gone after leaving the page", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const gateway = apiGateway(server);
    const { router, session } = renderApp({ path: "/sessions", gateway });
    await screen.findByTestId("app-shell");
    server.expireTokens();
    server.jar = null;
    await act(async () => {
      await gateway.client.GET("/v1/sessions");
    });
    await userEvent.setup().click(await screen.findByTestId("auth-login-session-ended-dismiss-btn"));
    expect(screen.queryByTestId("auth-login-session-ended")).toBeNull();
    expect(session.notice).toBeNull();
    // Leaving the page clears it too.
    session.handle({ type: "ended", reason: "expired" });
    await act(async () => {
      await router.navigate("/login?x=1");
    });
    expect(session.notice).toBeNull();
  });

  it("an explicit sign-out lands on plain /login: no return_to, no notice", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const { router } = renderApp({ path: "/sessions?tab=x", gateway: apiGateway(server) });
    await userEvent.setup().click(await screen.findByTestId("app-sign-out-btn"));
    await screen.findByTestId("auth-login-page-root");
    expect(router.state.location.pathname).toBe("/login");
    expect(router.state.location.search).toBe("");
    expect(screen.queryByTestId("auth-login-session-ended")).toBeNull();
  });

  it("an anonymous deep link keeps return_to", async () => {
    const { router } = renderApp({ path: "/sessions?tab=x", gateway: apiGateway(new FakeAuthServer()) });
    await screen.findByTestId("auth-login-page-root");
    expect(new URLSearchParams(router.state.location.search).get("return_to")).toBe("/sessions?tab=x");
  });

  it("a 401 mid-work refreshes silently and the user stays", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const gateway = apiGateway(server);
    renderApp({ path: "/machines", gateway });
    await screen.findByTestId("app-shell");
    server.expireTokens();
    let status = 0;
    await act(async () => {
      status = (await gateway.client.GET("/v1/machines")).response.status;
    });
    expect(status).toBe(200);
    expect(screen.getByTestId("app-shell")).toBeTruthy();
    expect(server.audit).toEqual([]);
  });

  it("sign-out in another tab shows the sign-in page here", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    const here = apiGateway(server, { locks, channel: hub.channel() });
    const other = apiGateway(server, { locks, channel: hub.channel() });
    renderApp({ path: "/machines", gateway: here });
    await screen.findByTestId("app-shell");
    await other.current();
    await act(() => other.signOut());
    const notice = await screen.findByTestId("auth-login-session-ended");
    expect(notice.textContent).toContain("You signed out in another tab.");
    expect(notice.getAttribute("data-reason")).toBe("elsewhere");
  });

  it("sign-out in another tab lands on plain /login (no return_to)", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    const here = apiGateway(server, { locks, channel: hub.channel() });
    const other = apiGateway(server, { locks, channel: hub.channel() });
    const { router } = renderApp({ path: "/machines", gateway: here });
    await screen.findByTestId("app-shell");
    await other.current();
    await act(() => other.signOut());
    await screen.findByTestId("auth-login-page-root");
    expect(router.state.location.search).toBe("");
  });

  it.each([true, false])("another user signing in in another tab switches this one cleanly (broadcast: %s)", async (broadcast) => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    const here = apiGateway(server, { locks, channel: broadcast ? hub.channel() : null });
    const other = apiGateway(server, { locks, channel: broadcast ? hub.channel() : null });
    const { router } = renderApp({ path: "/users?q=alice", gateway: here });
    expect((await screen.findByTestId("app-user-name")).textContent).toBe("Alice");
    const shellBefore = screen.getByTestId("app-shell");
    await act(async () => {
      await other.signIn({ login: "bob", password: BOB_PASSWORD });
    });
    if (!broadcast) {
      // No channel: the next call that meets a 401 refreshes and sees the other user.
      server.expireTokens();
      await act(async () => {
        await expect(here.client.GET("/v1/users")).rejects.toBeInstanceOf(SessionRetryError);
      });
    }
    await waitFor(() => expect(screen.getByTestId("app-user-name").textContent).toBe("Bob"));
    expect(screen.getByTestId("app-user-role").textContent).toBe("Member");
    expect(screen.queryByTestId("nav-section-superadmin")).toBeNull();
    // The signed-in area was rebuilt and moved to the home page: nothing of the previous page stays.
    expect(screen.getByTestId("app-shell")).not.toBe(shellBefore);
    expect(router.state.location.pathname).toBe("/");
    expect(router.state.location.search).toBe("");
    // Shown once (the toast and its polite announcement).
    await waitFor(() => expect(screen.getByTestId("feedback-live-polite").textContent).toBe("You are now signed in as Bob."));
    expect(screen.getAllByText("You are now signed in as Bob.")).toHaveLength(2);
  });

  it("a switch unmounts the previous user's page at once and mounts nothing for its URL under the new user", async () => {
    const server = new FakeAuthServer();
    server.seedSession();
    const locks = fakeLocks();
    const hub = fakeChannelHub();
    let held: (() => void) | null = null;
    let holdMe = false;
    // Tab 1's /me for the new user is held: the window in which the switch is pending.
    const fetch = async (request: Request) => {
      if (holdMe && new URL(request.url).pathname === "/v1/auth/me") await new Promise<void>((resume) => (held = resume));
      return server.fetch(request);
    };
    const here = apiGateway(server, { locks, channel: hub.channel() }, { fetch });
    const other = apiGateway(server, { locks, channel: hub.channel() });
    const machines = routeById("machines");
    const { router } = renderApp({ path: machines.path, gateway: here, api: here.client });
    await screen.findByTestId(machines.testId);
    const mountedUnderBob: string[] = [];
    let switched = false;
    here.subscribe((event) => {
      if (event.type === "switching") switched = true;
    });
    const watcher = new MutationObserver(() => {
      if (switched && document.querySelector(`[data-testid="${machines.testId}"]`)) mountedUnderBob.push(router.state.location.pathname);
    });
    watcher.observe(document.body, { childList: true, subtree: true });
    holdMe = true;
    await act(async () => {
      await other.signIn({ login: "bob", password: BOB_PASSWORD });
    });
    // At once: the signed-in area is gone, the shared loading state is shown.
    await screen.findByTestId("app-session-switching");
    expect(screen.queryByTestId("app-shell")).toBeNull();
    expect(screen.queryByTestId(machines.testId)).toBeNull();
    const callsBefore = server.calls.length;
    await act(async () => {
      holdMe = false;
      held?.();
    });
    await waitFor(() => expect(screen.getByTestId("app-user-name").textContent).toBe("Bob"));
    watcher.disconnect();
    expect(router.state.location.pathname).toBe("/");
    expect(mountedUnderBob).toEqual([]);
    expect(screen.queryByTestId(machines.testId)).toBeNull();
    await waitFor(() => expect(screen.getByTestId("feedback-live-polite").textContent).toBe("You are now signed in as Bob."));
    // Nothing but session calls went out for bob while the switch was pending.
    const bobCalls = server.calls.slice(0, callsBefore).filter((_call, index) => server.userOf(server.seenAuthorization[index] ?? null) === "bob");
    expect(bobCalls.filter((call) => !call.includes("/v1/auth/"))).toEqual([]);
  });
});
