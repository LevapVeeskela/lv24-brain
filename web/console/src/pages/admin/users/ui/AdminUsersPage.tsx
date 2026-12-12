import { useEffect, useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { ROLES, routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, usePageStore } from "@/shared/lib";
import { Button, EmptyState, ErrorState, Field, Input, Isolated, LoadMore, Loading, PageHeader, Select, Table, slot, type TableColumn } from "@/shared/ui";
import { useSession } from "@/entities/session";
import { UserRoleBadge, canManageAccount, useAuthSourceLabel, useRoleLabel, userLabel, type User } from "@/entities/user";
import { AdminUsersStore } from "../model/AdminUsersStore";
import { queryFromUserFilters, userFiltersFromQuery, type UserFilters } from "../model/filters";
import { CreateUserDialog, RevokeSessionsDialog, RoleDialog } from "./UserDialogs";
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
type Pending = { kind: "create" } | { kind: "role"; userId: string } | { kind: "revoke"; userId: string } | null;

const Users = observer(function Users({ viewerId, capabilities }: { viewerId: string; capabilities: readonly string[] }) {
  const api = useApi();
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  const store = usePageStore(() => new AdminUsersStore(api, userFiltersFromQuery(params)), []);
  const [pending, setPending] = useState<Pending>(null);
  const [created, setCreated] = useState<User | null>(null);
  useEffect(() => store.setFilters(userFiltersFromQuery(new URLSearchParams(query))), [store, query]);
  const write = (filters: UserFilters) => {
    store.setFilters(filters);
    setParams(queryFromUserFilters(filters), { replace: true });
  };
  const open = (next: Pending) => {
    store.actions.clear();
    setPending(next);
  };
  const { users } = store;
  const target = pending && pending.kind !== "create" ? users.value?.find((user) => user.id === pending.userId) : undefined;
  return (
    <>
      <PageHeader title={t("adminUsers.title")} description={t("adminUsers.description")}
        actions={<Button variant="primary" onClick={() => open({ kind: "create" })} data-testid="admin-users-create-btn">{t("adminUsers.create.open")}</Button>} />
      <p className="sr-only" role="status" aria-live="polite" data-testid="admin-users-status">
        {created ? t("adminUsers.create.done", { login: created.login }) : store.actions.done?.action === "revoke" ? t("adminUsers.revoke.done") : ""}
      </p>
      {created && (
        <p className="admin-users-created" data-testid="admin-users-created">
          <Link to={`/admin/users/${encodeURIComponent(created.id)}`} data-testid="admin-users-created-link">
            <Isolated text={t("adminUsers.create.doneLink", { name: slot(0) })} values={[userLabel(created)]} />
          </Link>
        </p>
      )}
      <UserFilterBar filters={store.filters} onChange={write} />
      <section className="admin-users-results" aria-busy={users.view === "loading"}>
        <p className="sr-only" role="status" data-testid="admin-users-count">
          {users.view === "ready" ? t("adminUsers.count", { count: store.matching.length }) : ""}
        </p>
        {users.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-users-loading" />}
        {users.view === "error" && <ErrorState error={users.error} onRetry={store.load} data-testid="admin-users-error" />}
        {users.view === "ready" && store.matching.length === 0 && (store.filtered
          ? <EmptyState title={t("adminUsers.emptyFiltered")} hint={t("adminUsers.emptyFilteredHint")} data-testid="admin-users-empty-filtered" />
          : <EmptyState title={t("adminUsers.empty")} data-testid="admin-users-empty" />)}
        {users.view === "ready" && store.matching.length > 0 && (
          <>
            <UsersTable rows={store.visible} viewerId={viewerId} capabilities={capabilities} busy={store.actions.busy !== null}
              onRole={(user) => open({ kind: "role", userId: user.id })} onRevoke={(user) => open({ kind: "revoke", userId: user.id })} />
            <LoadMore shown={store.visible.length} hasMore={store.hasMore} onLoadMore={store.showMore} testId="admin-users-load-more" />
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
    </>
  );
});

function UserFilterBar({ filters, onChange }: { filters: UserFilters; onChange: (filters: UserFilters) => void }) {
  const { t } = useI18n();
  const roleLabel = useRoleLabel();
  return (
    <form className="admin-users-filters" role="search" aria-label={t("adminUsers.filters")} data-testid="admin-users-filters"
      onSubmit={(event) => event.preventDefault()}>
      <Field id="admin-users-search" label={t("adminUsers.filter.search")}>
        <Input id="admin-users-search" type="search" value={filters.q} autoComplete="off" spellCheck={false} data-testid="admin-users-search-input"
          placeholder={t("adminUsers.filter.searchPlaceholder")} onChange={(event) => onChange({ ...filters, q: event.target.value })} />
      </Field>
      <Field id="admin-users-role-filter" label={t("adminUsers.filter.role")}>
        <Select id="admin-users-role-filter" value={filters.role} data-testid="admin-users-role-filter-select"
          onChange={(event) => onChange({ ...filters, role: ROLES.find((role) => role === event.target.value) ?? "" })}>
          <option value="">{t("adminUsers.filter.anyRole")}</option>
          {[...ROLES].reverse().map((role) => <option key={role} value={role}>{roleLabel(role)}</option>)}
        </Select>
      </Field>
    </form>
  );
}

const UsersTable = observer(function UsersTable({ rows, viewerId, capabilities, busy, onRole, onRevoke }: {
  rows: readonly User[]; viewerId: string; capabilities: readonly string[]; busy: boolean;
  onRole: (user: User) => void; onRevoke: (user: User) => void;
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
    { id: "source", header: t("adminUsers.column.source"), cell: (row) => sourceLabel(row.authSource) },
    { id: "created", header: t("adminUsers.column.created"), cell: (row) => row.createdAt ? formatDateTime(row.createdAt, locale) : "—" },
  ];
  const actions = (row: User) => canManageAccount(capabilities, row.role) ? (
    <span className="admin-users-actions">
      <Button variant="secondary" disabled={busy} onClick={() => onRole(row)} data-testid="admin-users-role-btn">{t("adminUsers.role.open")}</Button>
      <Button variant="danger" disabled={busy} onClick={() => onRevoke(row)} data-testid="admin-users-revoke-btn">{t("adminUsers.revoke.open")}</Button>
    </span>
  ) : <span className="muted small" data-testid="admin-users-row-superadmin-only">{t("adminUsers.superadminOnly")}</span>;
  return <Table caption={t("adminUsers.caption")} columns={columns} rows={rows} rowKey={(row) => row.id} cardTitle={name} actions={actions} data-testid="admin-users-table" />;
});
