import { RETURN_TO_PARAM, safeInternalPath, safeReturnTo } from "@/shared/lib";

/** Where the server's OIDC routes live; a start path anywhere else is ignored. */
const OIDC_PREFIX = "/v1/auth/";

/**
 * Whether the server's OIDC start path is one we follow: a clean in-app path
 * (the shared path rule) under `/v1/auth/`, without query or fragment.
 */
export function isOidcStartPath(loginPath: string, origin?: string): boolean {
  return loginPath.startsWith(OIDC_PREFIX) && !/[?#]/.test(loginPath) && safeInternalPath(loginPath, origin) !== null;
}

/**
 * Where the OIDC button goes: a top-level same-site navigation to the
 * server's start path with `client=web` and, when it passes the same rule
 * as the server's, the in-app path to come back to. `null` (no button) when
 * the start path is not one we follow.
 */
export function oidcStartPath(loginPath: string, returnTo: string | null, origin?: string): string | null {
  if (!isOidcStartPath(loginPath, origin)) return null;
  const params = new URLSearchParams({ client: "web" });
  const target = safeReturnTo(returnTo, origin);
  if (target) params.set(RETURN_TO_PARAM, target);
  return `${loginPath}?${params.toString()}`;
}
