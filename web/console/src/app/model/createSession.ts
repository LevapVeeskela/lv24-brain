import { InMemorySessionGateway, SessionStore, type Principal } from "@/entities/session";

/**
 * Builds the session store and starts resolving it; returns at once, so the
 * first render shows the loading state instead of waiting. In `vite dev` a
 * stub principal is loaded from `?as=`; the production build has no stub,
 * so without a session it shows the sign-in page. WP2 replaces the gateway
 * with the API one.
 */
export function createSession(search: string): SessionStore {
  let principal: Promise<Principal | null> | null = null;
  if (import.meta.env.DEV) {
    principal = import("./devPrincipal").then((dev) => dev.devPrincipal(dev.devRoleFrom(search)));
  }
  const session = new SessionStore(new InMemorySessionGateway(principal));
  void session.bootstrap();
  return session;
}
