import { ApiSessionGateway, InMemorySessionGateway, SessionStore, browserSessionDeps, type Principal } from "@/entities/session";
import { createApiClient, type ApiClient } from "@/shared/api";

export interface SessionServices {
  session: SessionStore;
  /** The typed API client pages use; it carries the in-memory access token. */
  api: ApiClient;
  /** The development stub principal is active (vite dev with `?as=` only). */
  devStub: boolean;
}

/**
 * Builds the session and starts resolving it (refresh through the cookie,
 * then "who am I"); returns at once, so the first render shows the loading
 * state. The production build always uses the API gateway; the stub and its
 * fixtures are behind `import.meta.env.DEV` and are not in the build.
 */
export function createSession(search: string): SessionServices {
  // `vite dev` only: `?as=member|admin|superadmin` selects the stub instead of signing in.
  // The condition stays inline so the production build drops the branch and the stub chunk.
  if (import.meta.env.DEV && new URLSearchParams(search).has("as")) {
    const principal: Promise<Principal | null> = import("./devPrincipal").then((dev) => dev.devPrincipal(dev.devRoleFrom(search)));
    const session = new SessionStore(new InMemorySessionGateway(principal));
    void session.bootstrap();
    // A client without a session: pages load, and the API answers 401 unless a token is set up separately.
    return { session, api: createApiClient(), devStub: true };
  }
  const gateway = new ApiSessionGateway(browserSessionDeps());
  const session = new SessionStore(gateway);
  void session.bootstrap();
  return { session, api: gateway.client, devStub: false };
}
