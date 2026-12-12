import { makeAutoObservable } from "mobx";
import type { Credentials, Principal, SessionGateway, SessionStatus } from "./types";

/** Session state for the whole app; one instance, created in app/. */
export class SessionStore {
  status: SessionStatus = "unknown";
  principal: Principal | null = null;
  /** Why the session could not be resolved, while status is `error`. */
  error: unknown = null;
  private inFlight: Promise<void> | null = null;

  constructor(private readonly gateway: SessionGateway) {
    makeAutoObservable<SessionStore, "gateway" | "inFlight" | "resolve">(
      this, { gateway: false, inFlight: false, resolve: false }, { autoBind: true },
    );
  }

  /**
   * Resolves the session; never rejects: a failure becomes status `error`.
   * Also the retry. Single-flight: a call while one runs returns that one.
   */
  bootstrap(): Promise<void> {
    if (!this.inFlight) {
      this.status = "unknown";
      this.error = null;
      this.inFlight = this.resolve().finally(() => {
        this.inFlight = null;
      });
    }
    return this.inFlight;
  }

  private async resolve(): Promise<void> {
    try {
      this.setPrincipal(await this.gateway.current());
    } catch (error) {
      this.fail(error);
    }
  }

  async signIn(credentials: Credentials): Promise<void> {
    const principal = await this.gateway.signIn(credentials);
    this.setPrincipal(principal);
  }

  /** Clears the local session in every case; rejects when the server did not confirm. */
  async signOut(): Promise<void> {
    try {
      await this.gateway.signOut();
    } finally {
      this.setPrincipal(null);
    }
  }

  setPrincipal(principal: Principal | null): void {
    this.principal = principal;
    this.error = null;
    this.status = principal ? "authenticated" : "anonymous";
  }

  private fail(error: unknown): void {
    this.principal = null;
    this.error = error;
    this.status = "error";
  }
}
