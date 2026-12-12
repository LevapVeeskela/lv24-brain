import { describeError } from "@/shared/api";
import type { MessageKey, MessageParams } from "@/shared/i18n";

/** What the sign-in form says after a failed attempt. */
export interface SignInErrorView {
  kind: "invalid_credentials" | "rate_limited" | "network" | "console_check" | "server" | "failed";
  key: MessageKey;
  params?: MessageParams;
  /** Seconds before another attempt makes sense (rate limit with Retry-After). */
  retryAfterSeconds?: number;
}

/**
 * Maps a sign-in failure to one message. Wrong login and wrong password
 * get the same text: the form never says which of the two was wrong.
 */
export function signInErrorView(error: unknown): SignInErrorView {
  const description = describeError(error);
  switch (description.kind) {
    case "unauthenticated":
      return { kind: "invalid_credentials", key: "auth.login.invalidCredentials" };
    case "rate_limited":
      return description.retryAfterSeconds !== undefined
        ? { kind: "rate_limited", key: "auth.login.rateLimited", retryAfterSeconds: description.retryAfterSeconds }
        : { kind: "rate_limited", key: "auth.login.rateLimitedGeneric" };
    case "network":
      return { kind: "network", key: "auth.login.network" };
    case "console_check":
      return { kind: "console_check", key: "errors.consoleCheck.hint" };
    case "server":
      return { kind: "server", key: "auth.login.server" };
    default:
      return { kind: "failed", key: "auth.login.failed" };
  }
}
