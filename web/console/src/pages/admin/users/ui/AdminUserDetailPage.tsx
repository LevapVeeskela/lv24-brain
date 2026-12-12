import { useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatList, formatRelativeTime, usePageStore } from "@/shared/lib";
import { Button, Card, EmptyState, ErrorState, KeyValue, LoadMore, Loading, PageHeader, Table, type TableColumn } from "@/shared/ui";
import { useSession } from "@/entities/session";
import { isSafeSegment } from "@/entities/record";
import { MachineStatusBadge, machineLabel, type Machine } from "@/entities/machine";
import { UserRoleBadge, canManageAccount, useAuthSourceLabel, userLabel, type User } from "@/entities/user";
import { SessionsBrowser } from "@/widgets/sessions-list";
import { AdminUserDetailStore } from "../model/AdminUserDetailStore";
import { INVALID_USER_ADDRESS } from "../model/address";
import { RevokeSessionsDialog, RoleDialog } from "./UserDialogs";
import "./admin-users.css";

const ROOT = routeById("admin-user-detail").testId;

/** Route `admin-user-detail`: one account, its machines and sessions, the user actions. */
export const AdminUserDetailPage = observer(function AdminUserDetailPage() {
  const { id = "" } = useParams();
  const principal = useSession().principal;
  if (!isSafeSegment(id)) {
    return <div className="page admin-user-page" data-testid={ROOT}><ErrorState error={INVALID_USER_ADDRESS} data-testid="admin-user-invalid-address" /></div>;
  }
  return principal ? <UserView key={id} id={id} viewerId={principal.id} capabilities={principal.capabilities} /> : null;
});

const UserView = observer(function UserView({ id, viewerId, capabilities }: { id: string; viewerId: string; capabilities: readonly string[] }) {
  const api = useApi();
  const { t } = useI18n();
  const store = usePageStore(() => new AdminUserDetailStore(api, id), [id]);
  const { user } = store;
  return (
    <div className="page admin-user-page" data-testid={ROOT}>
      <Link to={routeById("admin-users").path} className="admin-user-back" data-testid="admin-user-back-link">{t("adminUsers.detail.back")}</Link>
      {user.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-user-loading" />}
      {user.view === "error" && <ErrorState error={user.error} onRetry={store.load} data-testid="admin-user-error" />}
      {user.view === "ready" && user.value && <UserContent store={store} user={user.value} viewerId={viewerId} capabilities={capabilities} />}
    </div>
  );
});

const UserContent = observer(function UserContent({ store, user, viewerId, capabilities }: {
  store: AdminUserDetailStore; user: User; viewerId: string; capabilities: readonly string[];
}) {
  const { t, locale } = useI18n();
  const sourceLabel = useAuthSourceLabel();
  const [pending, setPending] = useState<"role" | "revoke" | null>(null);
  const manages = canManageAccount(capabilities, user.role);
  const self = user.id === viewerId;
  const readsPrivate = capabilities.includes("records.read_others_private");
  const open = (next: "role" | "revoke") => {
    store.actions.clear();
    setPending(next);
  };
  return (
    <>
      <PageHeader title={userLabel(user)} description={<bdi data-testid="admin-user-login">{user.login}</bdi>}
        actions={manages ? (
          <span className="admin-user-header-actions">
            <Button variant="secondary" disabled={store.actions.busy !== null} onClick={() => open("role")} data-testid="admin-user-role-btn">{t("adminUsers.role.open")}</Button>
            <Button variant="danger" disabled={store.actions.busy !== null} onClick={() => open("revoke")} data-testid="admin-user-revoke-btn">{t("adminUsers.revoke.open")}</Button>
          </span>
        ) : <span className="muted small" data-testid="admin-user-superadmin-only">{t("adminUsers.superadminOnly")}</span>} />
      <p className="sr-only" role="status" aria-live="polite" data-testid="admin-user-status">
        {store.actions.done?.action === "revoke" ? t("adminUsers.revoke.done") : store.actions.done?.action === "role" ? t("adminUsers.role.done") : ""}
      </p>
      <Card data-testid="admin-user-facts">
        <KeyValue items={[
          { label: t("adminUsers.column.role"), value: <UserRoleBadge role={user.role} data-testid="admin-user-role" /> },
          { label: t("adminUsers.column.source"), value: sourceLabel(user.authSource), testId: "admin-user-source" },
          { label: t("adminUsers.detail.id"), value: <code>{user.id}</code> },
          { label: t("adminUsers.column.created"), value: user.createdAt ? formatDateTime(user.createdAt, locale) : "—" },
          { label: t("adminUsers.detail.updated"), value: user.updatedAt ? formatDateTime(user.updatedAt, locale) : "—" },
        ]} />
      </Card>
      <section className="admin-user-section" aria-labelledby="admin-user-machines-title" data-testid="admin-user-machines">
        <h2 id="admin-user-machines-title">{t("adminUsers.detail.machines")}</h2>
        <UserMachines store={store} />
        <p><Link to={`/admin/machines?user=${encodeURIComponent(user.id)}`} data-testid="admin-user-machines-link">{t("adminUsers.detail.machinesLink")}</Link></p>
      </section>
      {readsPrivate && (
        <section className="admin-user-section" aria-labelledby="admin-user-sessions-title" data-testid="admin-user-sessions">
          <h2 id="admin-user-sessions-title">{t("adminUsers.detail.sessions")}</h2>
          <SessionsBrowser fixedUser={{ id: user.id, userName: () => userLabel(user) }} auditGate />
        </section>
      )}
      {readsPrivate && (
        <section className="admin-user-section" aria-labelledby="admin-user-more-title">
          <h2 id="admin-user-more-title">{t("adminUsers.detail.more")}</h2>
          <p className="admin-user-links">
            <Link to={`/admin/graph?scope=${encodeURIComponent(`user:${user.id}`)}`} data-testid="admin-user-graph-link">{t("adminUsers.detail.graphLink")}</Link>
          </p>
          <p className="muted small" data-testid="admin-user-graph-hint">{t("adminUsers.detail.graphHint")}</p>
        </section>
      )}
      {pending === "role" && <RoleDialog actions={store.actions} user={user} capabilities={capabilities} self={self} onClose={() => setPending(null)} />}
      {pending === "revoke" && <RevokeSessionsDialog actions={store.actions} user={user} self={self} onClose={() => setPending(null)} />}
    </>
  );
});

const UserMachines = observer(function UserMachines({ store }: { store: AdminUserDetailStore }) {
  const { t, locale } = useI18n();
  const { machines } = store;
  const name = (row: Machine) => <strong><bdi>{machineLabel(row)}</bdi></strong>;
  const columns: TableColumn<Machine>[] = [
    { id: "name", header: t("adminMachines.column.name"), cell: name, hideInCard: true },
    { id: "status", header: t("adminMachines.column.status"), cell: (row) => <MachineStatusBadge status={row.status} /> },
    { id: "lastSeen", header: t("adminMachines.column.lastSeen"), cell: (row) => row.lastSeen
      ? <time dateTime={row.lastSeen} title={formatDateTime(row.lastSeen, locale)}>{formatRelativeTime(row.lastSeen, locale)}</time>
      : <span className="muted">{t("adminMachines.neverSeen")}</span> },
    { id: "engine", header: t("adminMachines.column.engine"), cell: (row) => row.engineVersion || "—" },
    { id: "platform", header: t("adminMachines.column.platform"), cell: (row) => formatList([row.os, row.arch], locale, "unit") || "—" },
  ];
  if (machines.view === "loading") return <Loading label={t("common.loading")} data-testid="admin-user-machines-loading" />;
  if (machines.view === "error") return <ErrorState error={machines.error} onRetry={machines.load} data-testid="admin-user-machines-error" />;
  if (machines.view === "empty") return <EmptyState title={t("adminUsers.detail.noMachines")} data-testid="admin-user-machines-empty" />;
  return (
    <>
      <Table caption={t("adminUsers.detail.machines")} columns={columns} rows={machines.items} rowKey={(row) => row.id} cardTitle={name} data-testid="admin-user-machines-table" />
      <LoadMore shown={machines.items.length} hasMore={machines.hasMore} loading={machines.loadingMore} error={machines.moreError}
        onLoadMore={machines.loadMore} testId="admin-user-machines-load-more" />
    </>
  );
});
