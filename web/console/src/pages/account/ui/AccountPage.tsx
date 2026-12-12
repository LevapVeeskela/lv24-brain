import { useState } from "react";
import { observer } from "mobx-react-lite";
import { useApi } from "@/shared/api";
import { isRole, routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { usePageStore } from "@/shared/lib";
import { Button, Card, ConfirmDialog, ErrorState, Field, Input, KeyValue, Loading, Notice, PageHeader } from "@/shared/ui";
import { useSession } from "@/entities/session";
import { LocaleSwitch } from "@/features/locale-switch";
import { AccountStore, type PasswordRule } from "../model/AccountStore";
import "./account.css";

const ROOT = routeById("account").testId;

/** Route `account`: password, sign-in sessions, language. */
export const AccountPage = observer(function AccountPage() {
  const api = useApi();
  const store = usePageStore(() => new AccountStore(api), []);
  const { t } = useI18n();
  const session = useSession();
  const principal = session.principal;
  return (
    <div className="page account-page" data-testid={ROOT}>
      <PageHeader title={t("account.title")} description={t("account.description")} />
      <div className="account-grid">
        <Card className="account-card" data-testid="account-profile">
          <h2>{t("account.profile")}</h2>
          <KeyValue items={[
            { label: t("account.login"), value: principal?.login ?? "—", testId: "account-login" },
            { label: t("account.displayName"), value: principal?.displayName || "—" },
            { label: t("account.role"), value: principal && isRole(principal.role) ? t(`role.${principal.role}`) : principal?.role ?? "—" },
          ]} />
        </Card>
        <PasswordCard store={store} />
        <SessionsCard store={store} />
        <Card className="account-card" data-testid="account-preferences">
          <h2>{t("account.preferences")}</h2>
          <LocaleSwitch />
          <p className="muted small" data-testid="account-theme-note">{t("account.themeNote")}</p>
        </Card>
      </div>
    </div>
  );
});

const PasswordCard = observer(function PasswordCard({ store }: { store: AccountStore }) {
  const { t } = useI18n();
  const { account } = store;
  return (
    <Card className="account-card" data-testid="account-password">
      <h2>{t("account.password.title")}</h2>
      {account.view === "loading" && <Loading label={t("common.loading")} data-testid="account-loading" />}
      {account.view === "error" && <ErrorState error={account.error} onRetry={account.load} data-testid="account-error" />}
      {account.view === "ready" && !store.canChangePassword && (
        <Notice variant="info" data-testid="account-password-external">{t("account.password.external")}</Notice>
      )}
      {account.view === "ready" && store.canChangePassword && <PasswordForm store={store} />}
    </Card>
  );
});

/** The three values live in this component's state only and are cleared after a change. */
/** The translated text of a password rule the server named; the generic sentence for an unknown one. */
function ruleText(rule: PasswordRule | null, t: ReturnType<typeof useI18n>["t"]): string {
  if (rule?.rule === "tooShort") return t("account.password.ruleTooShort", { min: rule.min });
  if (rule?.rule === "tooLong") return t("account.password.ruleTooLong", { max: rule.max });
  if (rule?.rule === "sameAsCurrent") return t("account.password.ruleSame");
  return t("account.password.rule");
}

const PasswordForm = observer(function PasswordForm({ store }: { store: AccountStore }) {
  const { t } = useI18n();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [repeat, setRepeat] = useState("");
  const [submitted, setSubmitted] = useState(false);
  const failure = store.passwordError;
  const mismatch = submitted && repeat !== next ? t("account.password.mismatch") : undefined;
  const missingCurrent = submitted && !current ? t("account.password.required") : undefined;
  const missingNext = submitted && !next ? t("account.password.required") : undefined;
  const currentError = missingCurrent ?? (failure?.kind === "current" ? t("account.password.wrongCurrent") : undefined);
  const nextError = missingNext ?? (failure?.kind === "rule" ? ruleText(failure.rule, t) : undefined);
  // A message this console does not know: our sentence above, the server's own (English) text below it.
  const serverText = failure?.kind === "rule" && failure.rule === null && failure.message ? failure.message : "";
  const submit = async () => {
    setSubmitted(true);
    store.dismissPasswordNotice();
    if (!current || !next || repeat !== next) return;
    // Changed, or perhaps changed (5xx): the values are not kept either way.
    if ((await store.changePassword(current, next)) !== "refused") {
      setCurrent("");
      setNext("");
      setRepeat("");
      setSubmitted(false);
    }
  };
  const field = (id: string, error: string | undefined, hint?: string) => ({
    "aria-invalid": error ? true : undefined,
    "aria-describedby": [hint ? `${id}-hint` : "", error ? `${id}-error` : ""].filter(Boolean).join(" ") || undefined,
  });
  return (
    <form className="account-form" method="post" noValidate data-testid="account-password-form"
      onSubmit={(event) => { event.preventDefault(); void submit(); }}>
      <p className="muted small">{t("account.password.effect")}</p>
      <Field id="account-current-password" label={t("account.password.current")} required error={currentError}>
        <Input id="account-current-password" type="password" autoComplete="current-password" required value={current}
          data-testid="account-current-password-input" {...field("account-current-password", currentError)}
          onChange={(event) => setCurrent(event.target.value)} />
      </Field>
      <Field id="account-new-password" label={t("account.password.new")} required error={nextError} hint={t("account.password.rulesHint")}>
        <Input id="account-new-password" type="password" autoComplete="new-password" required value={next}
          data-testid="account-new-password-input" {...field("account-new-password", nextError, "hint")}
          onChange={(event) => setNext(event.target.value)} />
      </Field>
      <Field id="account-repeat-password" label={t("account.password.repeat")} required error={mismatch}>
        <Input id="account-repeat-password" type="password" autoComplete="new-password" required value={repeat}
          data-testid="account-repeat-password-input" {...field("account-repeat-password", mismatch)}
          onChange={(event) => setRepeat(event.target.value)} />
      </Field>
      {serverText && (
        <p className="muted small" data-testid="account-password-server-text">
          {t("account.password.serverSaid")} <span lang="en" data-testid="account-password-server-message">{serverText}</span>
        </p>
      )}
      {failure?.kind === "uncertain" && <Notice variant="warning" data-testid="account-password-uncertain">{t("account.password.uncertain")}</Notice>}
      {failure?.kind === "notLocal" && <Notice variant="error" data-testid="account-password-not-local">{t("account.password.notLocal")}</Notice>}
      {failure?.kind === "other" && <ErrorState error={failure.error} data-testid="account-password-error" />}
      {store.passwordChanged && <Notice variant="info" role="status" data-testid="account-password-changed">{t("account.password.changed")}</Notice>}
      <div className="account-actions">
        <Button type="submit" variant="primary" disabled={store.changing} data-testid="account-password-submit-btn">{t("account.password.submit")}</Button>
      </div>
    </form>
  );
});

const SessionsCard = observer(function SessionsCard({ store }: { store: AccountStore }) {
  const { t } = useI18n();
  const session = useSession();
  const [confirming, setConfirming] = useState(false);
  const revoke = async () => {
    if (!(await store.revokeAllSessions())) return;
    setConfirming(false);
    // This browser's session ended with the others: sign out locally and land on /login without a return address.
    await session.signOut().catch(() => undefined);
  };
  return (
    <Card className="account-card" data-testid="account-sessions">
      <h2>{t("account.sessions.title")}</h2>
      <p>{t("account.sessions.description")}</p>
      <p className="muted small" data-testid="account-sessions-gap">{t("account.sessions.othersOnly")}</p>
      <div className="account-actions">
        <Button variant="danger" onClick={() => setConfirming(true)} data-testid="account-revoke-all-btn">{t("account.sessions.revokeAll")}</Button>
      </div>
      <ConfirmDialog open={confirming} title={t("account.sessions.revokeAll")} confirmLabel={t("account.sessions.confirm")}
        cancelLabel={t("common.cancel")} danger busy={store.revoking}
        data-testid="account-revoke-all-dialog" confirmTestId="account-revoke-all-confirm-btn" cancelTestId="account-revoke-all-cancel-btn"
        onCancel={() => setConfirming(false)} onConfirm={() => void revoke()}>
        <p data-testid="account-revoke-all-consequence">{t("account.sessions.consequence")}</p>
        {store.revokeError !== null && <ErrorState error={store.revokeError} data-testid="account-revoke-all-error" />}
      </ConfirmDialog>
    </Card>
  );
});
