import { makeAutoObservable, runInAction } from "mobx";
import { ApiError, NetworkError, expectBody, expectNoContent, type ApiClient, type components } from "@/shared/api";
import { InvalidAnswerError, ResourceStore, fieldsOf, textOf, toLoadError, type Unchecked } from "@/shared/lib";

type RawUser = Unchecked<components["schemas"]["User"]>;

/** How the signed-in user's account is kept: `local` has a password here, `oidc` signs in elsewhere. */
export interface AccountFacts {
  login: string;
  authSource: string;
}

export function toAccountFacts(value: unknown): AccountFacts {
  const raw = fieldsOf(value, () => new InvalidAnswerError("account"));
  const user: Partial<RawUser> = fieldsOf(raw.user, () => new InvalidAnswerError("account"));
  return { login: textOf(user.login), authSource: textOf(user.authSource) };
}

/** Why the server refused a password change, for the form. */
export type PasswordFailure =
  | { kind: "current" }
  /** The server keeps no password for this account (OIDC) or the caller is not a login session. */
  | { kind: "notLocal" }
  /** A 5xx or no answer: the change may have been applied before the failure. */
  | { kind: "uncertain" }
  /** 400: `rule` is the known rule the server named, null for a message this console does not know. */
  | { kind: "rule"; message: string; rule: PasswordRule | null }
  | { kind: "other"; error: unknown };

/**
 * The password rules the server applies (internal/auth/password.go and the
 * change-password handler): at least 10 and at most 1024 bytes of UTF-8
 * (fixed in the code, not configurable), and not the current password.
 */
export type PasswordRule = { rule: "tooShort"; min: number } | { rule: "tooLong"; max: number } | { rule: "sameAsCurrent" };

/** The server's fixed English messages for those rules, read from the error message. */
export function passwordRuleOf(message: string): PasswordRule | null {
  const short = /must be at least (\d+) characters/.exec(message);
  if (short) return { rule: "tooShort", min: Number(short[1]) };
  const long = /must be at most (\d+) bytes/.exec(message);
  if (long) return { rule: "tooLong", max: Number(long[1]) };
  if (/must differ from the current password/.test(message)) return { rule: "sameAsCurrent" };
  return null;
}

export function passwordFailure(error: unknown): PasswordFailure {
  if (error instanceof ApiError && error.status === 403 && error.code === "invalid_current_password") return { kind: "current" };
  if (error instanceof ApiError && error.status === 403) return { kind: "notLocal" };
  if ((error instanceof ApiError && error.status >= 500) || error instanceof NetworkError) return { kind: "uncertain" };
  if (error instanceof ApiError && error.status === 400) return { kind: "rule", message: error.message, rule: passwordRuleOf(error.message) };
  return { kind: "other", error };
}

/**
 * The account page's server calls. The password values pass through
 * `changePassword` into the request body and are not kept: the form's
 * component state holds them and clears them afterwards.
 */
export class AccountStore {
  readonly account: ResourceStore<AccountFacts>;
  changing = false;
  passwordError: PasswordFailure | null = null;
  passwordChanged = false;
  revoking = false;
  revokeError: unknown = null;
  #api: ApiClient;

  constructor(api: ApiClient) {
    this.#api = api;
    this.account = new ResourceStore(async (signal) => toAccountFacts(await expectBody(api.GET("/v1/auth/me", { signal }))));
    makeAutoObservable(this, { account: false }, { autoBind: true });
  }

  /**
   * `user.authSource` is the account's source: `local` keeps a password
   * here, `oidc` signs in at its identity provider and hides the form. Any
   * other value shows the form; the server's 403 for a non-local account is
   * then shown as its error.
   */
  get canChangePassword(): boolean {
    return this.account.value?.authSource !== "oidc";
  }

  load(): Promise<void> {
    return this.account.load();
  }

  /**
   * POST /v1/auth/password: other login sessions end, this one stays.
   * "uncertain": the server failed (5xx) or did not answer after the request
   * left; the password may already be the new one.
   */
  async changePassword(current: string, next: string): Promise<"changed" | "refused" | "uncertain"> {
    if (this.changing) return "refused";
    this.changing = true;
    this.passwordError = null;
    this.passwordChanged = false;
    try {
      await expectNoContent(this.#api.POST("/v1/auth/password", { body: { current_password: current, new_password: next } }));
      runInAction(() => {
        this.passwordChanged = true;
      });
      return "changed";
    } catch (failure) {
      const reason = passwordFailure(toLoadError(failure));
      runInAction(() => {
        this.passwordError = reason;
      });
      return reason.kind === "uncertain" ? "uncertain" : "refused";
    } finally {
      runInAction(() => {
        this.changing = false;
      });
    }
  }

  /**
   * POST /v1/auth/sessions/revoke-all: every login session of the user ends,
   * this browser's too. The caller signs out locally afterwards.
   */
  async revokeAllSessions(): Promise<boolean> {
    if (this.revoking) return false;
    this.revoking = true;
    this.revokeError = null;
    try {
      await expectNoContent(this.#api.POST("/v1/auth/sessions/revoke-all", {}));
      return true;
    } catch (failure) {
      runInAction(() => {
        this.revokeError = toLoadError(failure);
      });
      return false;
    } finally {
      runInAction(() => {
        this.revoking = false;
      });
    }
  }

  dismissPasswordNotice() {
    this.passwordChanged = false;
  }

  dispose() {
    this.account.dispose();
  }
}
