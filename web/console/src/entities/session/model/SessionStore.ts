import { makeAutoObservable } from "mobx";
import type { Credentials, Principal, SessionEvent, SessionGateway, SessionStatus, SignInMethods } from "./types";

/**
 * A one-time note about the session for the user:
 * - `expired`: the session could not be renewed (the sign-in page says so);
 * - `elsewhere`: signed out in another tab;
 * - `switched`: this browser is now signed in as another user (`name`).
 */
export type SessionNotice =
  | { kind: "expired" }
  | { kind: "elsewhere" }
  | { kind: "switched"; name: string };

/** Session state for the whole app; one instance, created in app/. */
export class SessionStore {
  status: SessionStatus = "unknown";
  principal: Principal | null = null;
  /** Why the session could not be resolved, while status is `error`. */
  error: unknown = null;
  /** What to tell the user once; cleared by `dismissNotice` and by a sign-in. */
  notice: SessionNotice | null = null;
  /**
   * Whether the sign-in page should bring the user back where they were:
   * true for an expired session and for an anonymous deep link, false after
   * a deliberate sign-out here or in another tab (a shared computer must not
   * send the next person to the previous user's page).
   */
  keepReturnTo = true;
  /** Counts switches to another user; the signed-in area is rebuilt on each. */
  switches = 0;
  /** Another user's session is being taken over: the signed-in area is not shown. */
  switching = false;
  /** After a switch: go to the home page before anything of the signed-in area mounts. */
  relocate = false;
  private inFlight: Promise<void> | null = null;

  constructor(private readonly gateway: SessionGateway) {
    makeAutoObservable<SessionStore, "gateway" | "inFlight" | "resolve" | "adopt">(
      this, { gateway: false, inFlight: false, resolve: false, adopt: false }, { autoBind: true },
    );
    gateway.subscribe?.((event) => this.handle(event));
  }

  /** Events the gateway reports outside a call. */
  handle(event: SessionEvent): void {
    if (event.type === "ended") {
      if (this.status !== "authenticated") return;
      this.switching = false;
      this.relocate = false;
      this.setPrincipal(null);
      this.notice = { kind: event.reason };
      this.keepReturnTo = event.reason === "expired";
    } else if (event.type === "switching") {
      if (this.status === "authenticated") this.switching = true;
    } else if (event.type === "principal") {
      // Only a live session changes hands; a late event after sign-out is ignored.
      if (this.status === "authenticated") this.adopt(event.principal);
    } else if (this.status !== "authenticated") {
      // Another tab signed in: a tab waiting on the sign-in page follows.
      void this.bootstrap();
    }
    // Signed in here as well: the next refresh shows whether the user changed.
  }

  /** A new principal from the server: another user (switch, rebuild) or new rights for the same one. */
  private adopt(principal: Principal): void {
    const switched = this.principal !== null && this.principal.id !== principal.id;
    this.switching = false;
    this.setPrincipal(principal);
    if (!switched) return;
    this.relocate = true;
    this.switches += 1;
    this.notice = { kind: "switched", name: principal.displayName || principal.login };
  }

  dismissNotice(): void {
    this.notice = null;
  }

  /** The app reached the home page after a switch. */
  relocated(): void {
    this.relocate = false;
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

  /** The sign-in methods the server offers (password always; OIDC when configured). */
  methods(): Promise<SignInMethods> {
    return this.gateway.methods();
  }

  /** Rejects with the API error; the credentials are not kept. */
  async signIn(credentials: Credentials): Promise<void> {
    const principal = await this.gateway.signIn(credentials);
    this.setPrincipal(principal);
    this.notice = null;
    this.keepReturnTo = true;
  }

  /** Clears the local session in every case; rejects when the server did not confirm. */
  async signOut(): Promise<void> {
    this.keepReturnTo = false;
    this.notice = null;
    this.switching = false;
    this.relocate = false;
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
