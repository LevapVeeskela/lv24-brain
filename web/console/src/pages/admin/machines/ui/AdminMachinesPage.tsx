import { useEffect, useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatList, formatRelativeTime, usePageStore } from "@/shared/lib";
import {
  Button, ConfirmDialog, EmptyState, ErrorState, Field, Isolated, LoadMore, Loading, Notice, PageHeader, Table, slot, type TableColumn,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import { MachineStatusBadge, machineLabel, type Machine } from "@/entities/machine";
import { UserDisabledBadge, UserSelect, canManageAccount } from "@/entities/user";
import { AdminMachinesStore, machineUserFromQuery } from "../model/AdminMachinesStore";
import { INVALID_MACHINES_ADDRESS } from "../model/address";
import "./admin-machines.css";

const ROOT = routeById("admin-machines").testId;

/** Route `admin-machines`: every user's machines, a user filter, revoke. */
export const AdminMachinesPage = observer(function AdminMachinesPage() {
  const { t } = useI18n();
  const [params] = useSearchParams();
  const principal = useSession().principal;
  const user = machineUserFromQuery(params);
  return (
    <div className="page admin-machines-page" data-testid={ROOT}>
      <PageHeader title={t("adminMachines.title")} description={t("adminMachines.description")} />
      {user === null && <ErrorState error={INVALID_MACHINES_ADDRESS} data-testid="admin-machines-invalid-address" />}
      {user !== null && principal && <Machines initialUser={user} viewerId={principal.id} capabilities={principal.capabilities} />}
    </div>
  );
});

const Machines = observer(function Machines({ initialUser, viewerId, capabilities }: { initialUser: string; viewerId: string; capabilities: readonly string[] }) {
  const api = useApi();
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const store = usePageStore(() => new AdminMachinesStore(api, initialUser), []);
  // By id: after a refused stale write the dialog shows the machine as read again.
  const [revokingId, setRevokingId] = useState<string | null>(null);
  const revoking = revokingId === null ? null : store.list.items.find((machine) => machine.id === revokingId) ?? null;
  const user = machineUserFromQuery(params);
  useEffect(() => {
    if (user !== null) void store.setUser(user);
  }, [store, user]);
  const { list } = store;
  return (
    <>
      <form className="admin-machines-filters" role="search" aria-label={t("adminMachines.filters")} data-testid="admin-machines-filters"
        onSubmit={(event) => event.preventDefault()}>
        <Field id="admin-machines-user" label={t("adminMachines.filter.user")}
          error={store.users.view === "error" ? t("adminMachines.filter.usersUnavailable") : undefined}>
          <UserSelect id="admin-machines-user" users={store.users.value ?? []} value={store.user} emptyLabel={t("adminMachines.filter.anyUser")}
            data-testid="admin-machines-user-select"
            onChange={(next) => {
              void store.setUser(next);
              setParams(next ? { user: next } : {});
            }} />
        </Field>
      </form>
      <section className="admin-machines-results" aria-busy={list.view === "loading"}>
        <p className="sr-only" role="status" data-testid="admin-machines-count">
          {list.view === "filled" || list.view === "empty" ? t("adminMachines.count", { count: list.items.length }) : ""}
        </p>
        {list.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-machines-loading" />}
        {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="admin-machines-error" />}
        {list.view === "empty" && <EmptyState title={t(store.user ? "adminMachines.emptyUser" : "adminMachines.empty")} data-testid="admin-machines-empty" />}
        {list.view === "filled" && (
          <>
            <MachinesTable store={store} viewerId={viewerId} capabilities={capabilities} onRevoke={(machine) => { store.clearError(); setRevokingId(machine.id); }} />
            <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
              onLoadMore={list.loadMore} testId="admin-machines-load-more" />
          </>
        )}
      </section>
      {revoking && <RevokeDialog store={store} machine={revoking} own={revoking.userId === viewerId} onClose={() => setRevokingId(null)} />}
    </>
  );
});

const MachinesTable = observer(function MachinesTable({ store, viewerId, capabilities, onRevoke }: {
  store: AdminMachinesStore; viewerId: string; capabilities: readonly string[]; onRevoke: (machine: Machine) => void;
}) {
  const { t, locale } = useI18n();
  const name = (row: Machine) => <strong data-testid="admin-machines-row-name"><bdi>{machineLabel(row)}</bdi></strong>;
  const columns: TableColumn<Machine>[] = [
    { id: "name", header: t("adminMachines.column.name"), cell: name, hideInCard: true },
    { id: "owner", header: t("adminMachines.column.owner"), cell: (row) => row.userId
      ? (
        <span className="admin-machines-owner">
          <Link to={`/admin/users/${encodeURIComponent(row.userId)}`} data-testid="admin-machines-row-owner"><bdi>{store.ownerName(row.userId)}</bdi></Link>
          <UserDisabledBadge disabledAt={store.owner(row.userId)?.disabledAt ?? ""} data-testid="admin-machines-row-owner-disabled" />
        </span>
      )
      : "—" },
    { id: "status", header: t("adminMachines.column.status"), cell: (row) => <MachineStatusBadge status={row.status} data-testid="admin-machines-row-status" /> },
    { id: "lastSeen", header: t("adminMachines.column.lastSeen"), cell: (row) => row.lastSeen
      ? <time dateTime={row.lastSeen} title={formatDateTime(row.lastSeen, locale)}>{formatRelativeTime(row.lastSeen, locale)}</time>
      : <span className="muted">{t("adminMachines.neverSeen")}</span> },
    { id: "engine", header: t("adminMachines.column.engine"), cell: (row) => row.engineVersion || "—" },
    { id: "platform", header: t("adminMachines.column.platform"), cell: (row) => formatList([row.os, row.arch], locale, "unit") || "—" },
  ];
  const actions = (row: Machine) => {
    if (row.status === "revoked") return null;
    const owner = store.owner(row.userId);
    // The own machine needs only the own-machines capability; an admin's or
    // super-administrator's machine needs a super-administrator; unknown owners are left to the server.
    const own = row.userId === viewerId;
    if (own ? !capabilities.includes("machines.manage_own") : owner && !canManageAccount(capabilities, owner.role)) {
      return <span className="muted small" data-testid="admin-machines-row-superadmin-only">{t("adminMachines.superadminOnly")}</span>;
    }
    return (
      <Button variant="danger" disabled={store.busy !== null} onClick={() => onRevoke(row)} data-testid="admin-machines-revoke-btn">{t("adminMachines.revoke")}</Button>
    );
  };
  return <Table caption={t("adminMachines.caption")} columns={columns} rows={store.list.items} rowKey={(row) => row.id} cardTitle={name} actions={actions} data-testid="admin-machines-table" />;
});

const RevokeDialog = observer(function RevokeDialog({ store, machine, own, onClose }: { store: AdminMachinesStore; machine: Machine; own: boolean; onClose: () => void }) {
  const { t } = useI18n();
  const failure = store.failure?.id === machine.id ? store.failure.error : null;
  return (
    <ConfirmDialog open danger
      title={<Isolated text={t("adminMachines.revokeTitle", { name: slot(0), owner: slot(1) })} values={[machineLabel(machine), store.ownerName(machine.userId)]} />}
      confirmLabel={t("adminMachines.revokeConfirm")} cancelLabel={t("common.cancel")} busy={store.busy === machine.id}
      confirmDisabled={machine.status === "revoked"}
      data-testid="admin-machines-revoke-dialog" confirmTestId="admin-machines-revoke-confirm-btn" cancelTestId="admin-machines-revoke-cancel-btn"
      onCancel={onClose} onConfirm={() => void store.revoke(machine).then((ok) => { if (ok) onClose(); })}>
      <p data-testid="admin-machines-revoke-consequence">{t("adminMachines.revokeConsequence")}</p>
      <p data-testid="admin-machines-revoke-final">{t(own ? "adminMachines.revokeOwnFinal" : "adminMachines.revokeFinal")}</p>
      <p>{t("adminMachines.revokeKeeps")}</p>
      {store.stale === machine.id
        ? <Notice variant="warning" data-testid="admin-machines-revoke-error" data-refusal="changed">{t("adminMachines.changed")}</Notice>
        : failure !== null && <ErrorState error={failure} data-testid="admin-machines-revoke-error" />}
    </ConfirmDialog>
  );
});
