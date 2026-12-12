import type { components } from "@/shared/api";
import type { AccessPrincipal } from "@/shared/config";

/**
 * unknown: resolving at start; anonymous: no session; authenticated: signed in;
 * error: the session could not be resolved (server unreachable or failing).
 */
export type SessionStatus = "unknown" | "anonymous" | "authenticated" | "error";

/** The signed-in user as the server reports it ("who am I"). */
export interface Principal extends AccessPrincipal {
  id: string;
  login: string;
  displayName: string;
}

export interface Credentials {
  login: string;
  password: string;
}

/** `GET /v1/auth/methods`: password always, OIDC when configured. */
export type SignInMethods = components["schemas"]["SignInMethods"];

/**
 * What the gateway reports outside a call:
 * - `ended`: the session is over; `expired` when the refresh was refused,
 *   `elsewhere` when this browser was signed out in another tab;
 * - `signed-in-elsewhere`: another tab signed in (a tab on the sign-in page follows);
 * - `switching`: the cookie belongs to another user now; the app unmounts
 *   the signed-in area until `principal` names the new user;
 * - `principal`: who is signed in now, read from `/me` after a refresh
 *   showed another user or a changed role (capabilities included).
 */
export type SessionEvent =
  | { type: "ended"; reason: "expired" | "elsewhere" }
  | { type: "signed-in-elsewhere" }
  | { type: "switching" }
  | { type: "principal"; principal: Principal };

/**
 * The session boundary (ApiSessionGateway over the API: `client=web`
 * sign-in, refresh cookie, `X-Brain-Console: 1`). The access token stays
 * inside the implementation, in memory; it never reaches the store or web
 * storage.
 */
export interface SessionGateway {
  /**
   * The current principal, or `null` when there is no session (after one
   * silent refresh; an invalid refresh cookie is `null`, not an error).
   * Rejects only when the server cannot answer.
   */
  current(): Promise<Principal | null>;
  /** The sign-in methods the server offers. */
  methods(): Promise<SignInMethods>;
  signIn(credentials: Credentials): Promise<Principal>;
  /** Clears the local session even when the server call fails (then rejects). */
  signOut(): Promise<void>;
  /** Session events outside a call; returns the unsubscribe. Optional for test doubles. */
  subscribe?(listener: (event: SessionEvent) => void): () => void;
}
