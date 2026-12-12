import type { ReactNode } from "react";
import { render } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { ApiProvider, type ApiClient } from "@/shared/api";
import type { Capability } from "@/shared/config";
import { I18nProvider, type Locale } from "@/shared/i18n";
import { InMemorySessionGateway } from "../model/InMemorySessionGateway";
import { SessionStore } from "../model/SessionStore";
import { SessionProvider } from "../ui/SessionContext";
import type { Principal } from "../model/types";

/** Capabilities of the viewer role (test-only). */
export const VIEWER_CAPABILITIES: Capability[] = ["records.read_shared", "records.read_own_private", "machines.read_own"];
/** Capabilities of the member role (test-only). */
export const MEMBER_CAPABILITIES: Capability[] = [
  "records.read_shared", "records.read_own_private", "records.write", "records.share_own", "machines.read_own", "machines.manage_own",
];
/** Capabilities of the admin role (test-only). */
export const ADMIN_CAPABILITIES: Capability[] = [
  ...MEMBER_CAPABILITIES, "records.read_others_private", "users.manage", "projects.manage", "audit.read",
];

export function testPrincipal(role: "viewer" | "member" | "admin" = "member"): Principal {
  const capabilities = role === "admin" ? ADMIN_CAPABILITIES : role === "viewer" ? VIEWER_CAPABILITIES : MEMBER_CAPABILITIES;
  return { id: `u-${role}`, login: role, displayName: role, role, capabilities };
}

/**
 * Test-only: routes on a memory router with the providers app/ gives a page
 * (a signed-in session, English, the API client), plus a `/login` route.
 */
export function renderRoutes(
  routes: { path: string; element: ReactNode }[], path: string, api: ApiClient,
  options: { principal?: Principal; locale?: Locale } = {},
) {
  const session = new SessionStore(new InMemorySessionGateway(options.principal ?? testPrincipal()));
  void session.bootstrap();
  const router = createMemoryRouter([...routes, { path: "/login", element: <p data-testid="test-login-page">login</p> }], { initialEntries: [path] });
  const view = render(
    <I18nProvider locale={options.locale ?? "en"} onLocaleChange={() => undefined}>
      <SessionProvider session={session}><ApiProvider client={api}><RouterProvider router={router} /></ApiProvider></SessionProvider>
    </I18nProvider>,
  );
  return { ...view, router, session };
}
