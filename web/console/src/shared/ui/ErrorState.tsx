import type { HTMLAttributes, ReactNode } from "react";
import { useI18n, type MessageKey, type MessageParams } from "../i18n";
import { describeError, type ErrorDescription, type ErrorKind } from "../api/errors";
import { Button } from "./Button";

const TEXT: Record<ErrorKind, { title: MessageKey; hint: MessageKey }> = {
  unauthenticated: { title: "errors.unauthenticated.title", hint: "errors.unauthenticated.hint" },
  forbidden: { title: "errors.forbidden.title", hint: "errors.forbidden.hint" },
  console_check: { title: "errors.consoleCheck.title", hint: "errors.consoleCheck.hint" },
  not_found: { title: "errors.notFound.title", hint: "errors.notFound.hint" },
  rate_limited: { title: "errors.rateLimited.title", hint: "errors.rateLimited.hintGeneric" },
  server: { title: "errors.server.title", hint: "errors.server.hint" },
  network: { title: "errors.network.title", hint: "errors.network.hint" },
  session_retry: { title: "errors.sessionRetry.title", hint: "errors.sessionRetry.hint" },
  client: { title: "errors.client.title", hint: "errors.client.hint" },
  unknown: { title: "errors.unknown.title", hint: "errors.unknown.hint" },
};

export interface ErrorText {
  title: MessageKey;
  hint: MessageKey;
  hintParams?: MessageParams;
  /** Server code line, omitted for network and unknown errors. */
  code?: string;
  /** Server message line; only for client (4xx) errors, where it explains the input. */
  detail?: string;
}

/** Pure mapping from an error description to the texts shown. */
export function errorText(description: ErrorDescription): ErrorText {
  const text = TEXT[description.kind];
  const base: ErrorText = { title: text.title, hint: text.hint, code: description.code };
  if (description.kind === "rate_limited" && description.retryAfterSeconds !== undefined) {
    return { ...base, hint: "errors.rateLimited.hint", hintParams: { seconds: description.retryAfterSeconds } };
  }
  if (description.kind === "client") return { ...base, detail: description.message };
  return base;
}

/**
 * One inline component for every API failure: the `{error:{code,message}}`
 * envelope and the HTTP status map to a title, a hint, the code and a retry.
 */
export function ErrorState({
  error,
  onRetry,
  action,
  className = "",
  ...props
}: HTMLAttributes<HTMLDivElement> & { error: unknown; onRetry?: () => void; action?: ReactNode }) {
  const { t } = useI18n();
  const description = describeError(error);
  const text = errorText(description);
  const testId = (props as Record<string, unknown>)["data-testid"];
  return (
    <div {...props} className={`error-state error-${description.kind} ${className}`.trim()} role="alert"
      data-error-kind={description.kind}>
      <strong>{t(text.title)}</strong>
      <p>{t(text.hint, text.hintParams)}</p>
      {text.detail && <p className="muted">{t("errors.detail", { message: text.detail })}</p>}
      {text.code && <p className="muted small">{t("errors.code", { code: text.code })}</p>}
      {(onRetry && description.retryable) || action ? (
        <div className="error-actions">
          {onRetry && description.retryable && (
            <Button onClick={onRetry} data-testid={typeof testId === "string" ? `${testId}-retry-btn` : undefined}>{t("errors.retry")}</Button>
          )}
          {action}
        </div>
      ) : null}
    </div>
  );
}
