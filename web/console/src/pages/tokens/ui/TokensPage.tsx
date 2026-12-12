import { useState } from "react";
import { observer } from "mobx-react-lite";
import { Link } from "react-router";
import { useApi } from "@/shared/api";
import { isRole, routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatList, formatRelativeTime, ownValue, usePageStore } from "@/shared/lib";
import {
  Badge, Button, Card, ConfirmDialog, CopyButton, EmptyState, ErrorState, Field, Input, Loading, Notice, PageHeader, Select, Table, type BadgeTone, type TableColumn, Isolated, slot,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import { TokensStore } from "../model/TokensStore";
import {
  EXPIRY_CHOICES, MAX_TOKEN_NAME_LENGTH, MAX_TOKEN_PROJECTS, TOKEN_SCOPES, UncertainTokenError, newTokenProblem, tokenState,
  type ApiTokenRow, type TokenScope, type TokenState,
} from "../model/tokens";
import "./tokens.css";

const ROOT = routeById("tokens").testId;

const STATE: Record<TokenState, { key: MessageKey; tone: BadgeTone }> = {
  active: { key: "tokens.state.active", tone: "success" },
  expired: { key: "tokens.state.expired", tone: "warning" },
  revoked: { key: "tokens.state.revoked", tone: "danger" },
};

/**
 * A scope only narrows the token's role: write on a viewer's token, or admin
 * below admin, grants nothing (the server accepts write for a viewer and
 * refuses admin), so the form offers neither.
 */
function scopeUseful(scope: TokenScope, role: string | undefined): boolean {
  if (scope === "admin") return role === "admin" || role === "superadmin";
  if (scope === "write") return role !== "viewer";
  return true;
}

const SCOPE: Record<string, MessageKey> = {
  read: "tokens.scope.read", write: "tokens.scope.write", admin: "tokens.scope.admin", superadmin: "tokens.scope.superadmin",
};

/** Route `tokens`: the caller's API tokens. */
export const TokensPage = observer(function TokensPage() {
  const api = useApi();
  const store = usePageStore(() => new TokensStore(api), []);
  const { t } = useI18n();
  const [revoking, setRevoking] = useState<ApiTokenRow | null>(null);
  const { list } = store;
  return (
    <div className="page tokens-page" data-testid={ROOT}>
      <PageHeader title={t("tokens.title")} description={t("tokens.description")} />
      <CreateTokenCard store={store} />
      <section className="tokens-results" aria-busy={list.view === "loading"}>
        <h2>{t("tokens.listTitle")}</h2>
        <p className="sr-only" role="status" data-testid="tokens-result-count">
          {list.view === "filled" || list.view === "empty" ? t("tokens.count", { count: list.items.length }) : ""}
        </p>
        {list.view === "loading" && <Loading label={t("common.loading")} data-testid="tokens-loading" />}
        {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="tokens-error" />}
        {list.view === "empty" && <EmptyState title={t("tokens.empty")} hint={t("tokens.emptyHint")} data-testid="tokens-empty" />}
        {list.view === "filled" && <TokensTable store={store} rows={list.items} onRevoke={(token) => { store.clearErrors(); setRevoking(token); }} />}
      </section>
      {revoking && <RevokeTokenDialog store={store} token={revoking} onClose={() => setRevoking(null)} />}
    </div>
  );
});

const TokensTable = observer(function TokensTable({ store, rows, onRevoke }: {
  store: TokensStore; rows: readonly ApiTokenRow[]; onRevoke: (token: ApiTokenRow) => void;
}) {
  const { t, locale } = useI18n();
  const time = (value: string, empty: string) => value
    ? <time dateTime={value} title={formatDateTime(value, locale)}>{formatRelativeTime(value, locale)}</time>
    : <span className="muted">{empty}</span>;
  const name = (row: ApiTokenRow) => <strong data-testid="tokens-row-name"><bdi>{row.name || row.id}</bdi></strong>;
  const scopes = (row: ApiTokenRow) => row.scopes.length === 0
    ? t("tokens.scopesFull", { role: isRole(row.role) ? t(`role.${row.role}`) : row.role || "—" })
    : formatList(row.scopes.map((scope) => { const key = ownValue(SCOPE, scope); return key ? t(key) : scope; }), locale);
  const columns: TableColumn<ApiTokenRow>[] = [
    { id: "name", header: t("tokens.column.name"), cell: name, hideInCard: true },
    { id: "prefix", header: t("tokens.column.prefix"), cell: (row) => <code data-testid="tokens-row-prefix">{t("tokens.prefixShown", { prefix: row.prefix })}</code> },
    { id: "state", header: t("tokens.column.state"), cell: (row) => {
      const state = STATE[tokenState(row)];
      return <Badge tone={state.tone} data-testid="tokens-row-state" data-state={tokenState(row)}>{t(state.key)}</Badge>;
    } },
    { id: "lastUsed", header: t("tokens.column.lastUsed"), cell: (row) => <span data-testid="tokens-row-last-used">{time(row.lastUsedAt, t("tokens.neverUsed"))}</span> },
    { id: "created", header: t("tokens.column.created"), cell: (row) => time(row.createdAt, "—") },
    { id: "expires", header: t("tokens.column.expires"), cell: (row) => row.expiresAt ? formatDateTime(row.expiresAt, locale) : t("tokens.neverExpires") },
    { id: "scopes", header: t("tokens.column.scopes"), cell: scopes },
    { id: "projects", header: t("tokens.column.projects"), cell: (row) => row.projectIds.length === 0
      ? t("tokens.allProjects") : formatList(row.projectIds.map(store.projectName), locale) },
  ];
  const actions = (row: ApiTokenRow) => {
    if (tokenState(row) === "revoked") return null;
    if (row.machineId) return <Link to={routeById("machines").path} className="small" data-testid="tokens-machine-link">{t("tokens.machineToken")}</Link>;
    return <Button variant="danger" disabled={store.revoking !== null} onClick={() => onRevoke(row)} data-testid="tokens-revoke-btn">{t("tokens.revoke")}</Button>;
  };
  return <Table caption={t("tokens.caption")} columns={columns} rows={rows} rowKey={(row) => row.id} cardTitle={name} actions={actions} data-testid="tokens-table" />;
});

const RevokeTokenDialog = observer(function RevokeTokenDialog({ store, token, onClose }: { store: TokensStore; token: ApiTokenRow; onClose: () => void }) {
  const { t } = useI18n();
  const failure = store.revokeError?.id === token.id ? store.revokeError.error : null;
  return (
    <ConfirmDialog open title={<Isolated text={t("tokens.revokeTitle", { name: slot(0) })} values={[token.name || token.id]} />} confirmLabel={t("tokens.revokeConfirm")}
      cancelLabel={t("common.cancel")} danger busy={store.revoking === token.id}
      data-testid="tokens-revoke-dialog" confirmTestId="tokens-revoke-confirm-btn" cancelTestId="tokens-revoke-cancel-btn"
      onCancel={onClose} onConfirm={() => void store.revoke(token).then((ok) => { if (ok) onClose(); })}>
      <p data-testid="tokens-revoke-consequence">{t("tokens.revokeConsequence")}</p>
      {failure !== null && <ErrorState error={failure} data-testid="tokens-revoke-error" />}
    </ConfirmDialog>
  );
});

/**
 * The create form and the dialog that shows the new secret once. The secret
 * lives only in this component's state: it is dropped when the dialog closes
 * and never reaches a store, the URL, a log or web storage.
 */
const CreateTokenCard = observer(function CreateTokenCard({ store }: { store: TokensStore }) {
  const { t } = useI18n();
  const session = useSession();
  const [name, setName] = useState("");
  const [expiry, setExpiry] = useState<number>(90);
  const [scopes, setScopes] = useState<TokenScope[]>([]);
  const [projectIds, setProjectIds] = useState<string[]>([]);
  const [touched, setTouched] = useState(false);
  const [secret, setSecret] = useState<string | null>(null);
  const role = session.principal?.role;
  const offered = TOKEN_SCOPES.filter((scope) => scopeUseful(scope, role));
  const draft = { name, expiresInDays: expiry, scopes, projectIds };
  const problem = newTokenProblem(draft);
  const nameError = touched && (problem === "nameEmpty" || problem === "nameTooLong")
    ? t(problem === "nameEmpty" ? "tokens.nameEmpty" : "tokens.nameTooLong", { max: MAX_TOKEN_NAME_LENGTH }) : undefined;
  const toggle = <T,>(list: readonly T[], value: T) => (list.includes(value) ? list.filter((item) => item !== value) : [...list, value]);
  const submit = async () => {
    setTouched(true);
    if (problem !== null) return;
    const created = await store.create(draft);
    if (created === null) return;
    setSecret(created);
    setName("");
    setTouched(false);
  };
  const projects = store.projects.value ?? [];
  return (
    <Card className="tokens-create" data-testid="tokens-create-card">
      <h2>{t("tokens.createTitle")}</h2>
      <form className="tokens-form" data-testid="tokens-create-form" noValidate
        onSubmit={(event) => { event.preventDefault(); void submit(); }}>
        <Field id="tokens-name" label={t("tokens.name")} required error={nameError} hint={t("tokens.nameHint")}>
          <Input id="tokens-name" value={name} required maxLength={MAX_TOKEN_NAME_LENGTH * 2} autoComplete="off" data-testid="tokens-name-input"
            aria-invalid={nameError ? true : undefined}
            aria-describedby={nameError ? "tokens-name-hint tokens-name-error" : "tokens-name-hint"}
            onChange={(event) => setName(event.target.value)} onBlur={() => setTouched(true)} />
        </Field>
        <Field id="tokens-expiry" label={t("tokens.expiry")}>
          <Select id="tokens-expiry" value={String(expiry)} data-testid="tokens-expiry-select" onChange={(event) => setExpiry(Number(event.target.value))}>
            {EXPIRY_CHOICES.map((days) => (
              <option key={days} value={String(days)}>{days === 0 ? t("tokens.expiryNever") : t("tokens.expiryDays", { count: days })}</option>
            ))}
          </Select>
        </Field>
        <fieldset className="tokens-choices" data-testid="tokens-scopes">
          <legend>{t("tokens.scopes")}</legend>
          <p className="muted small">{t("tokens.scopesHint")}</p>
          {offered.map((scope) => (
            <label key={scope} className="tokens-choice">
              <input type="checkbox" checked={scopes.includes(scope)} data-testid={`tokens-scope-${scope}`}
                onChange={() => setScopes(toggle(scopes, scope))} />
              {t(SCOPE[scope] ?? "tokens.scope.read")}
            </label>
          ))}
        </fieldset>
        <fieldset className="tokens-choices" data-testid="tokens-projects">
          <legend>{t("tokens.projects")}</legend>
          <p className="muted small">{t("tokens.projectsHint", { max: MAX_TOKEN_PROJECTS })}</p>
          {store.projects.view === "error" && <ErrorState error={store.projects.error} onRetry={store.projects.load} data-testid="tokens-projects-error" />}
          {projects.map((project) => (
            <label key={project.id} className="tokens-choice">
              <input type="checkbox" checked={projectIds.includes(project.id)} data-testid="tokens-project-option"
                onChange={() => setProjectIds(toggle(projectIds, project.id))} />
              {project.name}
            </label>
          ))}
        </fieldset>
        {store.createError instanceof UncertainTokenError && (
          <Notice variant="error" data-testid="tokens-create-uncertain">{t("tokens.createUncertain")}</Notice>
        )}
        {store.createError !== null && !(store.createError instanceof UncertainTokenError) && <ErrorState error={store.createError} data-testid="tokens-create-error" />}
        <div className="tokens-form-actions">
          <Button type="submit" variant="primary" disabled={store.creating} data-testid="tokens-create-btn">{t("tokens.create")}</Button>
        </div>
      </form>
      {secret !== null && <TokenRevealDialog secret={secret} onClose={() => setSecret(null)} />}
    </Card>
  );
});

function TokenRevealDialog({ secret, onClose }: { secret: string; onClose: () => void }) {
  const { t } = useI18n();
  return (
    <ConfirmDialog open title={t("tokens.revealTitle")} confirmLabel={t("tokens.revealDone")} cancelLabel={t("tokens.revealClose")}
      data-testid="tokens-reveal-dialog" confirmTestId="tokens-reveal-done-btn" cancelTestId="tokens-reveal-close-btn"
      onConfirm={onClose} onCancel={onClose}>
      <Notice variant="warning" data-testid="tokens-reveal-once">{t("tokens.revealOnce")}</Notice>
      <Field id="tokens-reveal-value" label={t("tokens.revealLabel")}>
        <Input id="tokens-reveal-value" value={secret} readOnly autoComplete="off" spellCheck={false} data-testid="tokens-reveal-value"
          onFocus={(event) => event.currentTarget.select()} />
      </Field>
      <CopyButton value={secret} data-testid="tokens-reveal-copy-btn" />
    </ConfirmDialog>
  );
}
