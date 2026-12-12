import { useEffect, useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { DIRECTORY_QUERY_MAX_LENGTH, ROLES, routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, usePageStore } from "@/shared/lib";
import { Button, EmptyState, ErrorState, Field, Input, Isolated, LoadMore, Loading, PageHeader, Select, Table, slot, type TableColumn } from "@/shared/ui";
import { useSession } from "@/entities/session";
import {
  USER_STATES, UserDisabledBadge, UserRoleBadge, canManageAccount, isDisabled, useAuthSourceLabel, useRoleLabel, userLabel, type User,
} from "@/entities/user";
import { AdminUsersStore } from "../model/AdminUsersStore";
import { queryFromUserFilters, userFiltersFromQuery, type UserFilters } from "../model/filters";
import { CreateUserDialog, RevokeSessionsDialog, RoleDialog, StateDialog } from "./UserDialogs";
import "./admin-users.css";

const ROOT = routeById("admin-users").testId;

/** Route `admin-users`: every account; create, change the role, end sign-ins. */
export const AdminUsersPage = observer(function AdminUsersPage() {
  const { t } = useI18n();
  const principal = useSession().principal;
  return (
    <div className="page admin-users-page" data-testid={ROOT}>
      {principal && <Users viewerId={principal.id} capabilities={principal.capabilities} />}
      {!principal && <PageHeader title={t("adminUsers.title")} />}
    </div>
  );
});

/** The dialog open; by user id, so a dialog shows the account as read last (after a stale write too). */
type Pending = { kind: "create" } | { kind: "role" | "revoke" | "state"; userId: string } | null;

/** The status line after an action (read by screen readers). */
const DONE_KEY = { revoke: "adminUsers.revoke.done", disable: "adminUsers.disable.done", enable: "adminUsers.enable.done" } as const;

const Users = observer(function Users({ viewerId, capabilities }: { viewerId: string; capabilities: readonly string[] }) {
  const api = useApi();
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  const store = usePageStore(() => new AdminUsersStore(api, userFiltersFromQuery(params)), []);
  const [pending, setPending] = useState<Pending>(null);
  const [created, setCreated] = useState<User | null>(null);
  // Back, forward or a link changed the query: the store takes it (a no-op for its own writes).
  useEffect(() => void store.setFilters(userFiltersFromQuery(new URLSearchParams(query))), [store, query]);
  const write = (filters: UserFilters) => {
    if (filters.q !== store.filters.q) store.setSearch(filters.q);
    else void store.setFilters(filters);
    setParams(queryFromUserFilters(filters), { replace: true });
  };
  const open = (next: Pending) => {
    store.actions.clear();
    setPending(next);
  };
  const { list } = store;
  const target = pending && pending.kind !== "create" ? list.items.find((user) => user.id === pending.userId) : undefined;
  const done = store.actions.done?.action;
  return (
    <>
      <PageHeader title={t("adminUsers.title")} description={t("adminUsers.description")}
        actions={<Button variant="primary" onClick={() => open({ kind: "create" })} data-testid="admin-users-create-btn">{t("adminUsers.create.open")}</Button>} />
      <p className="sr-only" role="status" aria-live="polite" data-testid="admin-users-status">
        {created ? t("adminUsers.create.done", { login: created.login }) : done && done !== "create" && done !== "role" ? t(DONE_KEY[done]) : ""}
      </p>
      {created && (
        <p className="admin-users-created" data-testid="admin-users-created">
          <Link to={`/admin/users/${encodeURIComponent(created.id)}`} data-testid="admin-users-created-link">
            <Isolated text={t("adminUsers.create.doneLink", { name: slot(0) })} values={[userLabel(created)]} />
          </Link>
        </p>
      )}
      <UserFilterBar filters={store.filters} onChange={write} />
      <section className="admin-users-results" aria-busy={list.view === "loading" || list.refreshing}>
        <p className="muted small" role="status" data-testid="admin-users-count" data-total={store.total ?? undefined}>
          {list.view === "filled" && store.total !== null ? t("adminUsers.shownOf", { shown: list.items.length, total: store.total }) : ""}
        </p>
        {list.refreshError !== null && <ErrorState error={list.refreshError} onRetry={() => void list.reload()} data-testid="admin-users-refresh-error" />}
        {list.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-users-loading" />}
        {list.view === "error" && <ErrorState error={list.error} onRetry={store.load} data-testid="admin-users-error" />}
        {list.view === "empty" && (store.filtered
          ? <EmptyState title={t("adminUsers.emptyFiltered")} hint={t("adminUsers.emptyFilteredHint")} data-testid="admin-users-empty-filtered" />
          : <EmptyState title={t("adminUsers.empty")} data-testid="admin-users-empty" />)}
        {list.view === "filled" && (
          <>
            <UsersTable rows={list.items} viewerId={viewerId} capabilities={capabilities} busy={store.actions.busy !== null}
              onOpen={(kind, user) => open({ kind, userId: user.id })} />
            <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
              onLoadMore={() => void list.loadMore()} testId="admin-users-load-more" />
          </>
        )}
      </section>
      {pending?.kind === "create" && (
        <CreateUserDialog actions={store.actions} capabilities={capabilities} onClose={() => setPending(null)}
          onCreated={(user) => { setCreated(user); setPending(null); }} />
      )}
      {pending?.kind === "role" && target && (
        <RoleDialog actions={store.actions} user={target} capabilities={capabilities} self={target.id === viewerId} onClose={() => setPending(null)} />
      )}
      {pending?.kind === "revoke" && target && (
        <RevokeSessionsDialog actions={store.actions} user={target} self={target.id === viewerId} onClose={() => setPending(null)} />
      )}
      {pending?.kind === "state" && target && <StateDialog actions={store.actions} user={target} onClose={() => setPending(null)} />}
    </>
  );
});

function UserFilterBar({ filters, onChange }: { filters: UserFilters; onChange: (filters: UserFilters) => void }) {
  const { t } = useI18n();
  const roleLabel = useRoleLabel();
  const stateKey = { enabled: "user.state.enabled", disabled: "user.state.disabled" } as const;
  return (
    <form className="admin-users-filters" role="search" aria-label={t("adminUsers.filters")} data-testid="admin-users-filters"
      onSubmit={(event) => event.preventDefault()}>
      <Field id="admin-users-search" label={t("adminUsers.filter.search")}>
        <Input id="admin-users-search" type="search" value={filters.q} maxLength={DIRECTORY_QUERY_MAX_LENGTH} autoComplete="off" spellCheck={false} data-testid="admin-users-search-input"
          placeholder={t("adminUsers.filter.searchPlaceholder")} onChange={(event) => onChange({ ...filters, q: event.target.value })} />
      </Field>
      <Field id="admin-users-role-filter" label={t("adminUsers.filter.role")}>
        <Select id="admin-users-role-filter" value={filters.role} data-testid="admin-users-role-filter-select"
          onChange={(event) => onChange({ ...filters, role: ROLES.find((role) => role === event.target.value) ?? "" })}>
          <option value="">{t("adminUsers.filter.anyRole")}</option>
          {[...ROLES].reverse().map((role) => <option key={role} value={role}>{roleLabel(role)}</option>)}
        </Select>
      </Field>
      <Field id="admin-users-state-filter" label={t("adminUsers.filter.state")}>
        <Select id="admin-users-state-filter" value={filters.state} data-testid="admin-users-state-filter-select"
          onChange={(event) => onChange({ ...filters, state: USER_STATES.find((state) => state === event.target.value) ?? "" })}>
          <option value="">{t("adminUsers.filter.anyState")}</option>
          {USER_STATES.map((state) => <option key={state} value={state}>{t(stateKey[state])}</option>)}
        </Select>
      </Field>
    </form>
  );
}

const UsersTable = observer(function UsersTable({ rows, viewerId, capabilities, busy, onOpen }: {
  rows: readonly User[]; viewerId: string; capabilities: readonly string[]; busy: boolean;
  onOpen: (kind: "role" | "revoke" | "state", user: User) => void;
}) {
  const { t, locale } = useI18n();
  const sourceLabel = useAuthSourceLabel();
  const name = (row: User) => (
    <Link to={`/admin/users/${encodeURIComponent(row.id)}`} data-testid="admin-users-row-link">
      <bdi>{userLabel(row)}</bdi>{row.id === viewerId && <span className="muted"> {t("adminUsers.you")}</span>}
    </Link>
  );
  const columns: TableColumn<User>[] = [
    { id: "name", header: t("adminUsers.column.name"), cell: name, hideInCard: true },
    { id: "login", header: t("adminUsers.column.login"), cell: (row) => <bdi data-testid="admin-users-row-login">{row.login}</bdi> },
    { id: "role", header: t("adminUsers.column.role"), cell: (row) => <UserRoleBadge role={row.role} data-testid="admin-users-row-role" /> },
    {
      id: "state", header: t("adminUsers.column.state"),
      cell: (row) => isDisabled(row)
        ? <UserDisabledBadge disabledAt={row.disabledAt} data-testid="admin-users-row-disabled" />
        : <span className="muted" data-testid="admin-users-row-enabled">{t("user.state.enabled")}</span>,
    },
    { id: "source", header: t("adminUsers.column.source"), cell: (row) => sourceLabel(row.authSource) },
    { id: "created", header: t("adminUsers.column.created"), cell: (row) => row.createdAt ? formatDateTime(row.createdAt, locale) : "—" },
  ];
  const actions = (row: User) => canManageAccount(capabilities, row.role) ? (
    <span className="admin-users-actions">
      <Button variant="secondary" disabled={busy} onClick={() => onOpen("role", row)} data-testid="admin-users-role-btn">{t("adminUsers.role.open")}</Button>
      <Button variant="danger" disabled={busy} onClick={() => onOpen("revoke", row)} data-testid="admin-users-revoke-btn">{t("adminUsers.revoke.open")}</Button>
      {row.id !== viewerId && (isDisabled(row)
        ? <Button variant="secondary" disabled={busy} onClick={() => onOpen("state", row)} data-testid="admin-users-enable-btn">{t("adminUsers.enable.open")}</Button>
        : <Button variant="danger" disabled={busy} onClick={() => onOpen("state", row)} data-testid="admin-users-disable-btn">{t("adminUsers.disable.open")}</Button>)}
    </span>
  ) : <span className="muted small" data-testid="admin-users-row-superadmin-only">{t("adminUsers.superadminOnly")}</span>;
  return <Table caption={t("adminUsers.caption")} columns={columns} rows={rows} rowKey={(row) => row.id} cardTitle={name} actions={actions} data-testid="admin-users-table" />;
});
