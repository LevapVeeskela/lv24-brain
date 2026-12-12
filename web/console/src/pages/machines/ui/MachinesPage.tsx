import { useState } from "react";
import { observer } from "mobx-react-lite";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatList, formatRelativeTime, usePageStore } from "@/shared/lib";
import {
  Button, ConfirmDialog, EmptyState, ErrorState, Field, Input, LoadMore, Loading, Notice, PageHeader, Table, type TableColumn, Isolated, slot,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import { MAX_MACHINE_NAME_BYTES, MachineStatusBadge, machineLabel, type Machine } from "@/entities/machine";
import { MachinesStore, machineNameProblem } from "../model/MachinesStore";
import "./machines.css";

const ROOT = routeById("machines").testId;

/** Route `machines`: the caller's enrolled machines, rename and revoke. */
export const MachinesPage = observer(function MachinesPage() {
  const session = useSession();
  const { t } = useI18n();
  const userId = session.principal?.id ?? "";
  return (
    <div className="page machines-page" data-testid={ROOT}>
      <PageHeader title={t("machines.title")} description={t("machines.description")} />
      {userId && <Machines userId={userId} />}
    </div>
  );
});

const Machines = observer(function Machines({ userId }: { userId: string }) {
  const api = useApi();
  const store = usePageStore(() => new MachinesStore(api, userId), [userId]);
  const { t } = useI18n();
  const { list } = store;
  const [renaming, setRenaming] = useState<Machine | null>(null);
  const [revoking, setRevoking] = useState<Machine | null>(null);
  return (
    <>
      <Notice variant="info" data-testid="machines-gaps">
        <p>{t("machines.gap.lastSeen")}</p>
        <p>{t("machines.gap.engine")}</p>
        <p>{t("machines.gap.hooks")}</p>
      </Notice>
      <section className="machines-results" aria-busy={list.view === "loading"}>
        <p className="sr-only" role="status" data-testid="machines-result-count">
          {list.view === "filled" || list.view === "empty" ? t("machines.count", { count: list.items.length }) : ""}
        </p>
        {list.view === "loading" && <Loading label={t("common.loading")} data-testid="machines-loading" />}
        {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="machines-error" />}
        {list.view === "empty" && <EmptyState title={t("machines.empty")} hint={t("machines.emptyHint")} data-testid="machines-empty" />}
        {list.view === "filled" && (
          <>
            <MachinesTable rows={list.items} store={store}
              onRename={(machine) => { store.clearError(); setRenaming(machine); }}
              onRevoke={(machine) => { store.clearError(); setRevoking(machine); }} />
            <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
              onLoadMore={list.loadMore} testId="machines-load-more" />
          </>
        )}
      </section>
      {renaming && <RenameDialog store={store} machine={renaming} onClose={() => setRenaming(null)} />}
      {revoking && <RevokeDialog store={store} machine={revoking} onClose={() => setRevoking(null)} />}
    </>
  );
});

const MachinesTable = observer(function MachinesTable({ rows, store, onRename, onRevoke }: {
  rows: readonly Machine[]; store: MachinesStore; onRename: (machine: Machine) => void; onRevoke: (machine: Machine) => void;
}) {
  const { t, locale } = useI18n();
  const name = (row: Machine) => <strong data-testid="machines-row-name"><bdi>{machineLabel(row)}</bdi></strong>;
  const columns: TableColumn<Machine>[] = [
    { id: "name", header: t("machines.column.name"), cell: name, hideInCard: true },
    { id: "status", header: t("machines.column.status"), cell: (row) => <MachineStatusBadge status={row.status} data-testid="machines-row-status" /> },
    { id: "lastSeen", header: t("machines.column.lastSeen"), cell: (row) => row.lastSeen
      ? <time dateTime={row.lastSeen} title={formatDateTime(row.lastSeen, locale)}>{formatRelativeTime(row.lastSeen, locale)}</time>
      : <span className="muted">{t("machines.neverSeen")}</span> },
    { id: "engine", header: t("machines.column.engine"), cell: (row) => row.engineVersion || <span className="muted">{t("machines.engineUnknown")}</span> },
    { id: "platform", header: t("machines.column.platform"), cell: (row) => formatList([row.os, row.arch], locale, "unit") || "—" },
    { id: "enrolled", header: t("machines.column.enrolled"), cell: (row) => row.firstSeen ? formatDateTime(row.firstSeen, locale) : "—" },
  ];
  const actions = (row: Machine) => {
    const busy = store.busy?.id === row.id;
    return (
      <span className="machines-actions">
        {row.status !== "revoked" && (
          <Button variant="secondary" disabled={busy || store.busy !== null} onClick={() => onRename(row)} data-testid="machines-rename-btn">{t("machines.rename")}</Button>
        )}
        {row.status !== "revoked" && (
          <Button variant="danger" disabled={busy || store.busy !== null} onClick={() => onRevoke(row)} data-testid="machines-revoke-btn">{t("machines.revoke")}</Button>
        )}
      </span>
    );
  };
  return <Table caption={t("machines.caption")} columns={columns} rows={rows} rowKey={(row) => row.id} cardTitle={name} actions={actions} data-testid="machines-table" />;
});

const RenameDialog = observer(function RenameDialog({ store, machine: opened, onClose }: { store: MachinesStore; machine: Machine; onClose: () => void }) {
  // After a conflict the list holds the fresh row: its name and revision.
  const machine = store.machine(opened.id) ?? opened;
  const conflict = store.renameConflict?.id === machine.id;
  const { t } = useI18n();
  const [name, setName] = useState(machine.name);
  const [touched, setTouched] = useState(false);
  const problem = machineNameProblem(name);
  const failure = store.actionError?.id === machine.id && store.actionError.action === "rename" ? store.actionError.error : null;
  const fieldError = touched && problem ? t(problem === "empty" ? "machines.renameEmpty" : "machines.renameTooLong", { max: MAX_MACHINE_NAME_BYTES }) : undefined;
  return (
    <ConfirmDialog open title={<Isolated text={t("machines.renameTitle", { name: slot(0) })} values={[machineLabel(machine)]} />} confirmLabel={t("machines.renameConfirm")}
      cancelLabel={t("common.cancel")} busy={store.busy?.id === machine.id} confirmDisabled={problem !== null}
      data-testid="machines-rename-dialog" confirmTestId="machines-rename-confirm-btn" cancelTestId="machines-rename-cancel-btn"
      onCancel={onClose}
      onConfirm={() => {
        setTouched(true);
        if (problem === null) void store.rename(machine, name).then((ok) => { if (ok) onClose(); });
      }}>
      <Field id="machines-rename-name" label={t("machines.renameLabel")} required error={fieldError}>
        <Input id="machines-rename-name" value={name} autoComplete="off" required data-testid="machines-rename-input"
          aria-invalid={fieldError ? true : undefined} aria-describedby={fieldError ? "machines-rename-name-error" : undefined}
          onChange={(event) => setName(event.target.value)} onBlur={() => setTouched(true)} />
      </Field>
      {conflict && <Notice variant="warning" data-testid="machines-rename-conflict"><Isolated text={t("machines.renameConflict", { name: slot(0) })} values={[machineLabel(machine)]} /></Notice>}
      {failure !== null && <ErrorState error={failure} data-testid="machines-rename-error" />}
    </ConfirmDialog>
  );
});

const RevokeDialog = observer(function RevokeDialog({ store, machine, onClose }: { store: MachinesStore; machine: Machine; onClose: () => void }) {
  const { t } = useI18n();
  const failure = store.actionError?.id === machine.id && store.actionError.action === "revoke" ? store.actionError.error : null;
  return (
    <ConfirmDialog open title={<Isolated text={t("machines.revokeTitle", { name: slot(0) })} values={[machineLabel(machine)]} />} confirmLabel={t("machines.revokeConfirm")}
      cancelLabel={t("common.cancel")} danger busy={store.busy?.id === machine.id}
      data-testid="machines-revoke-dialog" confirmTestId="machines-revoke-confirm-btn" cancelTestId="machines-revoke-cancel-btn"
      onCancel={onClose} onConfirm={() => void store.revoke(machine).then((ok) => { if (ok) onClose(); })}>
      <p data-testid="machines-revoke-consequence">{t("machines.revokeConsequence")}</p>
      <p>{t("machines.revokeKeeps")}</p>
      {failure !== null && <ErrorState error={failure} data-testid="machines-revoke-error" />}
    </ConfirmDialog>
  );
});
