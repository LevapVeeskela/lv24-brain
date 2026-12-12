import type { Credentials, Principal, SessionGateway, SignInMethods } from "./types";

/**
 * Placeholder gateway until WP2: holds an optional principal (or a promise of
 * one, for the lazily loaded development stub) in memory and makes no network
 * calls. Sign-in always fails, so a production build without the real gateway
 * shows the sign-in page.
 */
export class InMemorySessionGateway implements SessionGateway {
  constructor(private principal: Principal | null | Promise<Principal | null> = null) {}

  async current(): Promise<Principal | null> {
    return this.principal;
  }

  async methods(): Promise<SignInMethods> {
    return { password: true };
  }

  async signIn(_credentials: Credentials): Promise<Principal> {
    throw new Error("sign-in arrives with the next package");
  }

  async signOut(): Promise<void> {
    this.principal = null;
  }
}
