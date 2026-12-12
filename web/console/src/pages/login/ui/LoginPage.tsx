import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { observer } from "mobx-react-lite";
import { Navigate, useSearchParams } from "react-router";
import { oidcStartPath, useSession, type SignInMethods } from "@/entities/session";
import { describeError } from "@/shared/api";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { RETURN_TO_PARAM, safeReturnTo } from "@/shared/lib";
import { Button, Card, ErrorState, Field, Input, Loading, Notice, describedBy } from "@/shared/ui";
import { signInErrorView, type SignInErrorView } from "../model/signInError";

type FieldName = "login" | "password";

/** Seconds left until `seconds` after the last change of `token`; ticks once a second. */
function useCountdown(seconds: number | undefined, token: unknown): number {
  const [left, setLeft] = useState(seconds ?? 0);
  useEffect(() => {
    if (!seconds) {
      setLeft(0);
      return undefined;
    }
    const deadline = Date.now() + seconds * 1000;
    const tick = (): number => {
      const remaining = Math.max(0, Math.ceil((deadline - Date.now()) / 1000));
      setLeft(remaining);
      return remaining;
    };
    tick();
    const handle = window.setInterval(() => {
      if (tick() === 0) window.clearInterval(handle);
    }, 1000);
    return () => window.clearInterval(handle);
  }, [seconds, token]);
  return left;
}

function ConsoleCheckNotice({ testId }: { testId: string }) {
  const { t } = useI18n();
  return (
    <Notice variant="error" data-testid={testId} data-error-kind="console_check">
      <div className="notice-body">
        <strong>{t("errors.consoleCheck.title")}</strong>
        <p>{t("errors.consoleCheck.hint")}</p>
        <p className="muted small">{t("auth.login.pageAddress", { origin: window.location.origin })}</p>
      </div>
    </Notice>
  );
}

function FailureNotice({ failure, secondsLeft }: { failure: SignInErrorView; secondsLeft: number }) {
  const { t } = useI18n();
  if (failure.kind === "console_check") return <ConsoleCheckNotice testId="auth-login-error" />;
  if (failure.kind === "rate_limited" && failure.retryAfterSeconds !== undefined) {
    if (secondsLeft === 0) return null;
    // Announced once with the initial wait; the visible countdown ticks silently.
    return (
      <Notice variant="error" data-testid="auth-login-error" data-error-kind="rate_limited">
        <span className="sr-only">{t("auth.login.rateLimited", { seconds: failure.retryAfterSeconds })}</span>
        <span aria-hidden="true" data-testid="auth-login-countdown">{t("auth.login.rateLimited", { seconds: secondsLeft })}</span>
      </Notice>
    );
  }
  return (
    <Notice variant="error" data-testid="auth-login-error" data-error-kind={failure.kind}>
      {t(failure.key, failure.params)}
    </Notice>
  );
}

/** The local form and, when the server offers it, the OIDC button. */
const LoginForm = observer(function LoginForm({ returnTo }: { returnTo: string | null }) {
  const session = useSession();
  const { t } = useI18n();
  const loginId = useId();
  const passwordId = useId();
  const loginRef = useRef<HTMLInputElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const [methods, setMethods] = useState<SignInMethods>({ password: true });
  const [pending, setPending] = useState(false);
  const [showPassword, setShowPassword] = useState(false);
  const [invalid, setInvalid] = useState<{ field: FieldName; key: MessageKey } | null>(null);
  const [failure, setFailure] = useState<SignInErrorView | null>(null);
  const secondsLeft = useCountdown(failure?.retryAfterSeconds, failure);

  useEffect(() => {
    let live = true;
    void session.methods().then((value) => {
      if (live) setMethods(value);
    });
    return () => {
      live = false;
    };
  }, [session]);

  // After a failed attempt the cleared password field gets focus, once it is enabled again.
  useEffect(() => {
    if (failure && !pending) passwordRef.current?.focus();
  }, [failure, pending]);

  const refuse = (field: FieldName, key: MessageKey): void => {
    setInvalid({ field, key });
    (field === "login" ? loginRef : passwordRef).current?.focus();
  };

  const submit = async (event: FormEvent<HTMLFormElement>): Promise<void> => {
    event.preventDefault();
    if (pending || secondsLeft > 0) return;
    const login = loginRef.current?.value ?? "";
    const password = passwordRef.current?.value ?? "";
    if (!login.trim()) return refuse("login", "auth.login.loginRequired");
    if (!password) return refuse("password", "auth.login.passwordRequired");
    setInvalid(null);
    setFailure(null);
    setPending(true);
    try {
      await session.signIn({ login, password });
    } catch (error) {
      // The password is cleared after every failed attempt and never kept.
      if (passwordRef.current) passwordRef.current.value = "";
      setFailure(signInErrorView(error));
      setPending(false);
      return;
    }
    setPending(false);
  };

  const oidcHref = methods.oidc ? oidcStartPath(methods.oidc.loginPath, returnTo) : null;
  const blocked = pending || secondsLeft > 0;
  const loginError = invalid?.field === "login" ? t(invalid.key) : undefined;
  const passwordError = invalid?.field === "password" ? t(invalid.key) : undefined;
  return (
    <>
      {failure && <FailureNotice failure={failure} secondsLeft={secondsLeft} />}
      {methods.password && (
        <form className="login-form" method="post" action="" noValidate onSubmit={(event) => void submit(event)} data-testid="auth-login-form"
          aria-busy={pending || undefined}>
          <Field id={loginId} label={t("auth.login.login")} error={loginError}>
            <Input ref={loginRef} id={loginId} name="username" autoComplete="username" autoCapitalize="none"
              spellCheck={false} autoFocus disabled={pending} aria-invalid={loginError ? true : undefined}
              aria-describedby={describedBy(loginId, false, Boolean(loginError))} data-testid="auth-login-login-input" />
          </Field>
          <Field id={passwordId} label={t("auth.login.password")} error={passwordError}>
            <div className="password-row">
              <Input ref={passwordRef} id={passwordId} name="password" type={showPassword ? "text" : "password"}
                autoComplete="current-password" autoCapitalize="none" spellCheck={false} disabled={pending}
                aria-invalid={passwordError ? true : undefined}
                aria-describedby={describedBy(passwordId, false, Boolean(passwordError))} data-testid="auth-login-password-input" />
              <Button variant="secondary" aria-pressed={showPassword} aria-controls={passwordId}
                onClick={() => setShowPassword(!showPassword)} data-testid="auth-login-password-toggle-btn">
                {t("auth.login.showPassword")}
              </Button>
            </div>
          </Field>
          <Button type="submit" variant="primary" loading={pending} disabled={blocked} data-testid="auth-login-submit-btn">
            {t("auth.login.submit")}
          </Button>
        </form>
      )}
      {oidcHref && methods.oidc && (
        <>
          {methods.password && <div className="login-divider" aria-hidden="true">{t("auth.login.or")}</div>}
          <a className="btn btn-secondary login-oidc" href={oidcHref} data-testid="auth-login-oidc-btn">
            {t("auth.login.oidc", { name: methods.oidc.displayName })}
          </a>
        </>
      )}
    </>
  );
});

const ENDED_TEXT = { expired: "auth.login.sessionEnded", elsewhere: "auth.login.signedOutElsewhere" } as const;

/** Why the user is here, once: dismissable, gone after a sign-in and when the page is left. */
const EndedNotice = observer(function EndedNotice() {
  const session = useSession();
  const { t } = useI18n();
  useEffect(() => () => session.dismissNotice(), [session]);
  const notice = session.notice;
  if (notice?.kind !== "expired" && notice?.kind !== "elsewhere") return null;
  return (
    <Notice variant="info" data-testid="auth-login-session-ended" data-reason={notice.kind}
      action={<Button variant="ghost" onClick={session.dismissNotice} data-testid="auth-login-session-ended-dismiss-btn">{t("common.dismiss")}</Button>}>
      <span className="notice-body">{t(ENDED_TEXT[notice.kind])}</span>
    </Notice>
  );
});

/**
 * Route `/login`. A visitor who is already signed in, or who signs in here,
 * goes to `return_to` when it passes the server's rule, otherwise to `/`.
 */
export const LoginPage = observer(function LoginPage() {
  const session = useSession();
  const { t } = useI18n();
  const [params] = useSearchParams();
  const returnTo = params.get(RETURN_TO_PARAM);

  if (session.status === "authenticated") return <Navigate to={safeReturnTo(returnTo) ?? "/"} replace />;
  const bootstrapKind = session.status === "error" ? describeError(session.error).kind : null;
  return (
    <div className="login-page" data-testid="auth-login-page-root">
      <Card className="login-card">
        <div>
          <h1>{t("auth.login.heading")}</h1>
          <p className="lead muted">{t("auth.login.lead")}</p>
        </div>
        <EndedNotice />
        {bootstrapKind === "console_check" && <ConsoleCheckNotice testId="auth-login-bootstrap-error" />}
        {bootstrapKind !== null && bootstrapKind !== "console_check" && (
          <ErrorState error={session.error} onRetry={() => void session.bootstrap()} data-testid="auth-login-bootstrap-error" />
        )}
        {session.status === "unknown"
          ? <Loading label={t("common.loading")} data-testid="auth-login-loading" />
          : <LoginForm returnTo={returnTo} />}
      </Card>
    </div>
  );
});
