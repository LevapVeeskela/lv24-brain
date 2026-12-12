import { useState } from "react";
import { observer } from "mobx-react-lite";
import type { Role } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { ConfirmDialog, CopyButton, ErrorState, Field, Input, Isolated, Notice, Select, slot } from "@/shared/ui";
import { AUTH_SOURCES, grantableRoles, isDisabled, useRoleLabel, userLabel, type AuthSource, type User } from "@/entities/user";
import { generatePassword, loginProblem, MAX_PASSWORD_BYTES, MIN_PASSWORD_BYTES, passwordProblem } from "../model/password";
import { userRefusalKey } from "../model/refusal";
import type { UserAction, UserActions } from "../model/UserActions";

/** The failure of an action: the page's own words for a known refusal, else the generic error state. */
export function ActionFailure({ error, action, testId, refreshed = false }: { error: unknown; action: UserAction; testId: string; refreshed?: boolean }) {
  const { t } = useI18n();
  if (error === null) return null;
  const key = refreshed ? "adminUsers.refused.changedReloaded" : userRefusalKey(error, action);
  return key
    ? <Notice variant={refreshed ? "warning" : "error"} data-testid={testId} data-refusal={key}>{t(key)}</Notice>
    : <ErrorState error={error} data-testid={testId} />;
}

/**
 * A new account. The password lives in this dialog's state only: it is sent
 * once, never stored, and gone when the dialog closes. The server sends it to
 * nobody, so the admin hands it over.
 */
export const CreateUserDialog = observer(function CreateUserDialog({ actions, capabilities, onClose, onCreated }: {
  actions: UserActions; capabilities: readonly string[]; onClose: () => void; onCreated: (user: User) => void;
}) {
  const { t } = useI18n();
  const roleLabel = useRoleLabel();
  const roles = grantableRoles(capabilities);
  const [login, setLogin] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [role, setRole] = useState<Role>("member");
  const [source, setSource] = useState<AuthSource>("local");
  const [password, setPassword] = useState("");
  const [visible, setVisible] = useState(false);
  const [touched, setTouched] = useState(false);
  const loginError = touched && loginProblem(login) ? t("adminUsers.create.loginEmpty") : undefined;
  const passwordIssue = source === "local" ? passwordProblem(password) : null;
  const passwordError = touched && passwordIssue
    ? t(passwordIssue === "tooShort" ? "adminUsers.create.passwordTooShort" : "adminUsers.create.passwordTooLong", { min: MIN_PASSWORD_BYTES, max: MAX_PASSWORD_BYTES })
    : undefined;
  const submit = () => {
    setTouched(true);
    if (loginProblem(login) || passwordIssue) return;
    void actions.create({
      login: login.trim(), displayName: displayName.trim(), role, authSource: source, ...(source === "local" ? { password } : {}),
    }).then((user) => {
      if (user) onCreated(user);
    });
  };
  return (
    <ConfirmDialog open title={t("adminUsers.create.title")} confirmLabel={t("adminUsers.create.confirm")} cancelLabel={t("common.cancel")}
      busy={actions.busy === "create"} onCancel={onClose} onConfirm={submit}
      data-testid="admin-users-create-dialog" confirmTestId="admin-users-create-confirm-btn" cancelTestId="admin-users-create-cancel-btn">
      <Field id="admin-users-create-login" label={t("adminUsers.create.login")} required error={loginError}>
        <Input id="admin-users-create-login" value={login} autoComplete="off" spellCheck={false} required data-testid="admin-users-create-login-input"
          aria-invalid={loginError ? true : undefined} aria-describedby={loginError ? "admin-users-create-login-error" : undefined}
          onChange={(event) => setLogin(event.target.value)} />
      </Field>
      <Field id="admin-users-create-name" label={t("adminUsers.create.displayName")}>
        <Input id="admin-users-create-name" value={displayName} autoComplete="off" data-testid="admin-users-create-name-input"
          onChange={(event) => setDisplayName(event.target.value)} />
      </Field>
      <Field id="admin-users-create-role" label={t("adminUsers.create.role")} hint={roles.length < 4 ? t("adminUsers.role.adminOnlyHint") : undefined}>
        <Select id="admin-users-create-role" value={role} data-testid="admin-users-create-role-select"
          aria-describedby={roles.length < 4 ? "admin-users-create-role-hint" : undefined}
          onChange={(event) => setRole(roles.find((item) => item === event.target.value) ?? "member")}>
          {roles.map((item) => <option key={item} value={item}>{roleLabel(item)}</option>)}
        </Select>
      </Field>
      <Field id="admin-users-create-source" label={t("adminUsers.create.source")} hint={t(source === "local" ? "adminUsers.create.sourceLocalHint" : "adminUsers.create.sourceOidcHint")}>
        <Select id="admin-users-create-source" value={source} data-testid="admin-users-create-source-select" aria-describedby="admin-users-create-source-hint"
          onChange={(event) => setSource(AUTH_SOURCES.find((item) => item === event.target.value) ?? "local")}>
          {AUTH_SOURCES.map((item) => <option key={item} value={item}>{t(item === "local" ? "user.authSource.local" : "user.authSource.oidc")}</option>)}
        </Select>
      </Field>
      {source === "local" && (
        <>
          <Field id="admin-users-create-password" label={t("adminUsers.create.password")} required error={passwordError}
            hint={t("adminUsers.create.passwordHint", { min: MIN_PASSWORD_BYTES, max: MAX_PASSWORD_BYTES })}>
            <Input id="admin-users-create-password" type={visible ? "text" : "password"} value={password} autoComplete="new-password" spellCheck={false}
              required data-testid="admin-users-create-password-input" aria-invalid={passwordError ? true : undefined}
              aria-describedby={passwordError ? "admin-users-create-password-hint admin-users-create-password-error" : "admin-users-create-password-hint"}
              onChange={(event) => setPassword(event.target.value)} />
          </Field>
          <div className="admin-users-password-actions">
            <button type="button" className="btn btn-secondary" data-testid="admin-users-create-generate-btn"
              onClick={() => { setPassword(generatePassword()); setVisible(true); }}>{t("adminUsers.create.generate")}</button>
            <button type="button" className="btn btn-ghost" aria-pressed={visible} data-testid="admin-users-create-show-btn"
              onClick={() => setVisible(!visible)}>{t(visible ? "adminUsers.create.hidePassword" : "adminUsers.create.showPassword")}</button>
            {password && <CopyButton value={password} data-testid="admin-users-create-copy-btn" />}
          </div>
          <Notice variant="info" data-testid="admin-users-create-handover">{t("adminUsers.create.handover")}</Notice>
        </>
      )}
      <ActionFailure error={actions.errorOf("create")} action="create" testId="admin-users-create-error" />
    </ConfirmDialog>
  );
});

/** Changes the role. The choices follow the caller's capabilities; the server still decides. */
export const RoleDialog = observer(function RoleDialog({ actions, user, capabilities, self, onClose }: {
  actions: UserActions; user: User; capabilities: readonly string[]; self: boolean; onClose: () => void;
}) {
  const { t } = useI18n();
  const roleLabel = useRoleLabel();
  const roles = grantableRoles(capabilities);
  const [role, setRole] = useState<string>(user.role);
  const chosen = roles.find((item) => item === role);
  return (
    <ConfirmDialog open title={<Isolated text={t("adminUsers.role.title", { name: slot(0) })} values={[userLabel(user)]} />}
      confirmLabel={t("adminUsers.role.confirm")} cancelLabel={t("common.cancel")} busy={actions.busy === "role"}
      confirmDisabled={chosen === undefined || chosen === user.role}
      onCancel={onClose} onConfirm={() => { if (chosen) void actions.changeRole(user, chosen).then((done) => { if (done) onClose(); }); }}
      data-testid="admin-users-role-dialog" confirmTestId="admin-users-role-confirm-btn" cancelTestId="admin-users-role-cancel-btn">
      <p data-testid="admin-users-role-current">{t("adminUsers.role.current", { role: roleLabel(user.role) })}</p>
      <Field id="admin-users-role" label={t("adminUsers.role.new")} hint={roles.length < 4 ? t("adminUsers.role.adminOnlyHint") : undefined}>
        <Select id="admin-users-role" value={role} data-testid="admin-users-role-select"
          aria-describedby={roles.length < 4 ? "admin-users-role-hint" : undefined} onChange={(event) => setRole(event.target.value)}>
          {!roles.some((item) => item === user.role) && <option value={user.role}>{roleLabel(user.role)}</option>}
          {roles.map((item) => <option key={item} value={item}>{roleLabel(item)}</option>)}
        </Select>
      </Field>
      <p data-testid="admin-users-role-consequence">{t("adminUsers.role.consequence")}</p>
      {self && <Notice variant="warning" data-testid="admin-users-role-self">{t("adminUsers.role.self")}</Notice>}
      <ActionFailure error={actions.errorOf("role", user.id)} refreshed={actions.refreshedOf("role", user.id)} action="role" testId="admin-users-role-error" />
    </ConfirmDialog>
  );
});

/** Ends every login session of the user. */
export const RevokeSessionsDialog = observer(function RevokeSessionsDialog({ actions, user, self, onClose }: {
  actions: UserActions; user: User; self: boolean; onClose: () => void;
}) {
  const { t } = useI18n();
  return (
    <ConfirmDialog open danger title={<Isolated text={t("adminUsers.revoke.title", { name: slot(0) })} values={[userLabel(user)]} />}
      confirmLabel={t("adminUsers.revoke.confirm")} cancelLabel={t("common.cancel")} busy={actions.busy === "revoke"}
      onCancel={onClose} onConfirm={() => void actions.revokeSessions(user).then((done) => { if (done) onClose(); })}
      data-testid="admin-users-revoke-dialog" confirmTestId="admin-users-revoke-confirm-btn" cancelTestId="admin-users-revoke-cancel-btn">
      <p data-testid="admin-users-revoke-consequence">{t("adminUsers.revoke.consequence")}</p>
      <p>{t("adminUsers.revoke.keeps")}</p>
      {self && <Notice variant="warning" data-testid="admin-users-revoke-self">{t("adminUsers.revoke.self")}</Notice>}
      <ActionFailure error={actions.errorOf("revoke", user.id)} action="revoke" testId="admin-users-revoke-error" />
    </ConfirmDialog>
  );
});

/**
 * Disables an enabled account or enables a disabled one (docs/security.md
 * § "Disabled accounts"). Never offered for your own account. A stale write
 * (409 conflict) re-reads the account: the dialog then shows its current
 * state and asks again.
 */
export const StateDialog = observer(function StateDialog({ actions, user, onClose }: { actions: UserActions; user: User; onClose: () => void }) {
  const { t } = useI18n();
  const disable = !isDisabled(user);
  const action = disable ? "disable" : "enable";
  return (
    <ConfirmDialog open danger={disable}
      title={<Isolated text={t(disable ? "adminUsers.disable.title" : "adminUsers.enable.title", { name: slot(0) })} values={[userLabel(user)]} />}
      confirmLabel={t(disable ? "adminUsers.disable.confirm" : "adminUsers.enable.confirm")} cancelLabel={t("common.cancel")} busy={actions.busy === action}
      onCancel={onClose} onConfirm={() => void actions.setDisabled(user, disable).then((done) => { if (done) onClose(); })}
      data-testid={`admin-users-${action}-dialog`} confirmTestId={`admin-users-${action}-confirm-btn`} cancelTestId={`admin-users-${action}-cancel-btn`}>
      <p data-testid="admin-users-state-consequence">{t(disable ? "adminUsers.disable.consequence" : "adminUsers.enable.consequence")}</p>
      {disable && <p data-testid="admin-users-state-keeps">{t("adminUsers.disable.keeps")}</p>}
      <ActionFailure error={actions.failure?.userId === user.id && (actions.failure.action === "disable" || actions.failure.action === "enable") ? actions.failure.error : null}
        refreshed={actions.refreshedOf("disable", user.id) || actions.refreshedOf("enable", user.id)} action={action} testId="admin-users-state-error" />
    </ConfirmDialog>
  );
});
