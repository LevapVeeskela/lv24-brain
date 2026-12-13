// @vitest-environment jsdom
import { beforeAll, describe, expect, it } from "vitest";
import { loadAllLocales } from "@/shared/i18n/testing";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { renderRoutes } from "@/entities/session/testing";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { AccountPage } from "./AccountPage";

beforeAll(loadAllLocales);

useDom();

const OLD = "example-old-passphrase";
const NEW = "example-new-passphrase";
const me = (authSource: string) => json(200, { user: { id: "u-member", login: "member", authSource }, authSource: "jwt", capabilities: [] });

function open(handler: FakeHandler, authSource = "local", locale?: "ru") {
  const { api, requests } = fakeApi((request) => (request.path === "/v1/auth/me" ? me(authSource) : handler(request)));
  return { ...renderRoutes([{ path: "/account", element: <AccountPage /> }], "/account", api, locale ? { locale } : {}), requests };
}

async function fill(user: ReturnType<typeof userEvent.setup>, current: string, next: string, repeat: string) {
  await user.type(await screen.findByTestId("account-current-password-input"), current);
  await user.type(screen.getByTestId("account-new-password-input"), next);
  await user.type(screen.getByTestId("account-repeat-password-input"), repeat);
  await user.click(screen.getByTestId("account-password-submit-btn"));
}

describe("account page", () => {
  it("has password fields with the right autocomplete and a POST form", async () => {
    open(() => undefined);
    const current = await screen.findByTestId("account-current-password-input");
    expect(current.getAttribute("type")).toBe("password");
    expect(current.getAttribute("autocomplete")).toBe("current-password");
    expect(screen.getByTestId("account-new-password-input").getAttribute("autocomplete")).toBe("new-password");
    expect(screen.getByTestId("account-repeat-password-input").getAttribute("autocomplete")).toBe("new-password");
    expect(screen.getByTestId("account-password-form").getAttribute("method")).toBe("post");
    expect(screen.getByTestId("account-theme-note")).toBeTruthy();
  });

  it("changes the password, sends it in the body only, and clears the fields", async () => {
    const view = open((request) => (request.path === "/v1/auth/password" ? new Response(null, { status: 204 }) : undefined));
    const user = userEvent.setup();
    await fill(user, OLD, NEW, NEW);
    expect(await screen.findByTestId("account-password-changed")).toBeTruthy();
    const sent = view.requests.find((request) => request.path === "/v1/auth/password");
    expect(sent?.method).toBe("POST");
    expect(sent?.body).toEqual({ current_password: OLD, new_password: NEW });
    expect(sent?.query.toString()).toBe("");
    for (const id of ["account-current-password-input", "account-new-password-input", "account-repeat-password-input"]) {
      expect((screen.getByTestId(id) as HTMLInputElement).value).toBe("");
    }
    expect(document.documentElement.outerHTML).not.toContain(NEW);
  });

  it("refuses a repeat that differs without a request", async () => {
    const view = open(() => undefined);
    const user = userEvent.setup();
    await fill(user, OLD, NEW, `${NEW}x`);
    expect(screen.getByText("The two new passwords differ.")).toBeTruthy();
    expect(view.requests.some((request) => request.path === "/v1/auth/password")).toBe(false);
  });

  it("shows a wrong current password and the server's rule on the right fields", async () => {
    let answer = (): Response => apiError(403, "invalid_current_password", "current password is incorrect");
    open((request) => (request.path === "/v1/auth/password" ? answer() : undefined));
    const user = userEvent.setup();
    await fill(user, OLD, NEW, NEW);
    expect(await screen.findByText("The current password is wrong.")).toBeTruthy();
    answer = () => apiError(400, "invalid_argument", "new_password: password must be at least 10 characters");
    await user.click(screen.getByTestId("account-password-submit-btn"));
    expect(await screen.findByText("The new password is too short: it needs at least 10 bytes.")).toBeTruthy();
    expect(screen.queryByTestId("account-password-server-text")).toBeNull();
    answer = () => apiError(400, "invalid_argument", "new_password: must differ from the current password");
    await user.click(screen.getByTestId("account-password-submit-btn"));
    expect(await screen.findByText("The new password must differ from the current one.")).toBeTruthy();
    answer = () => apiError(400, "invalid_argument", "new_password: some rule this console does not know");
    await user.click(screen.getByTestId("account-password-submit-btn"));
    expect(await screen.findByText("The server did not accept the new password.")).toBeTruthy();
    const server = screen.getByTestId("account-password-server-message");
    expect(server.textContent).toBe("new_password: some rule this console does not know");
    expect(server.getAttribute("lang")).toBe("en");
    expect(document.getElementById("account-new-password-hint")?.textContent).toContain("At least 10 and at most 1024 bytes");
    expect(screen.getByTestId("account-new-password-input").getAttribute("aria-invalid")).toBe("true");
    answer = () => apiError(429, "rate_limited");
    await user.click(screen.getByTestId("account-password-submit-btn"));
    expect(await screen.findByTestId("account-password-error")).toBeTruthy();
  });

  it("shows the form for an unknown account source and the server's refusal as the not-local notice", async () => {
    open((request) => (request.path === "/v1/auth/password" ? apiError(403, "forbidden", "password change is available only for local accounts") : undefined), "saml");
    const user = userEvent.setup();
    await fill(user, OLD, NEW, NEW);
    expect((await screen.findByTestId("account-password-not-local")).textContent).toContain("no password on this server");
  });

  it("after a 5xx says the password may be changed, clears the fields and warns about other sessions", async () => {
    open((request) => (request.path === "/v1/auth/password" ? apiError(503, "unavailable") : undefined));
    const user = userEvent.setup();
    await fill(user, OLD, NEW, NEW);
    expect((await screen.findByTestId("account-password-uncertain")).textContent).toContain("may already be changed");
    expect(screen.getByTestId("account-password-uncertain").textContent).toContain("still be signed in");
    for (const id of ["account-current-password-input", "account-new-password-input", "account-repeat-password-input"]) {
      expect((screen.getByTestId(id) as HTMLInputElement).value).toBe("");
    }
    expect(screen.queryByTestId("account-password-changed")).toBeNull();
  });

  it("shows the role translated", async () => {
    open(() => undefined, "local", "ru");
    expect((await screen.findByTestId("account-profile")).textContent).toContain("Участник");
  });

  it("hides the password form for an account from an identity provider", async () => {
    open(() => undefined, "oidc");
    expect(await screen.findByTestId("account-password-external")).toBeTruthy();
    expect(screen.queryByTestId("account-password-form")).toBeNull();
  });

  it("signs out everywhere after a confirm and ends this browser's session without a return address", async () => {
    const view = open((request) => (request.path === "/v1/auth/sessions/revoke-all" ? new Response(null, { status: 204 }) : undefined));
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("account-revoke-all-btn"));
    expect(screen.getByTestId("account-revoke-all-consequence").textContent).toContain("this browser’s included");
    await user.click(screen.getByTestId("account-revoke-all-cancel-btn"));
    expect(view.requests.some((request) => request.path === "/v1/auth/sessions/revoke-all")).toBe(false);
    await user.click(screen.getByTestId("account-revoke-all-btn"));
    await user.click(screen.getByTestId("account-revoke-all-confirm-btn"));
    await waitFor(() => expect(view.session.status).toBe("anonymous"));
    expect(view.session.keepReturnTo).toBe(false);
  });

  it("keeps the session when the server refuses revoke-all", async () => {
    const view = open((request) => (request.path === "/v1/auth/sessions/revoke-all" ? apiError(403, "forbidden") : undefined));
    const user = userEvent.setup();
    await user.click(await screen.findByTestId("account-revoke-all-btn"));
    await user.click(screen.getByTestId("account-revoke-all-confirm-btn"));
    expect(await screen.findByTestId("account-revoke-all-error")).toBeTruthy();
    expect(view.session.status).toBe("authenticated");
  });
});
