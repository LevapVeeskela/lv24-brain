import { useEffect, useRef, useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatList, formatRelativeTime, usePageStore } from "@/shared/lib";
import { Button, Card, EmptyState, ErrorState, Isolated, KeyValue, LoadMore, Loading, Notice, PageHeader, ReasonDialog, Table, slot, type TableColumn } from "@/shared/ui";
import { useSession } from "@/entities/session";
import { isSafeSegment } from "@/entities/record";
import { MachineStatusBadge, machineLabel, type Machine } from "@/entities/machine";
import { UserDisabledBadge, UserRoleBadge, canManageAccount, isDisabled, useAuthSourceLabel, userLabel, type User, type UserStats } from "@/entities/user";
import { SessionsBrowser } from "@/widgets/sessions-list";
import { AdminUserDetailStore, isAuditUnavailable } from "../model/AdminUserDetailStore";
import { INVALID_USER_ADDRESS } from "../model/address";
import { RevokeSessionsDialog, RoleDialog, StateDialog } from "./UserDialogs";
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
  const store = usePageStore(() => new AdminUserDetailStore(api, id, id === viewerId), [id, viewerId]);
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
  const [pending, setPending] = useState<"role" | "revoke" | "state" | null>(null);
  const manages = canManageAccount(capabilities, user.role);
  const self = user.id === viewerId;
  const readsPrivate = capabilities.includes("records.read_others_private");
  const disabled = isDisabled(user);
  const busy = store.actions.busy !== null;
  const done = store.actions.done?.action;
  const open = (next: "role" | "revoke" | "state") => {
    store.actions.clear();
    setPending(next);
  };
  return (
    <>
      <PageHeader title={userLabel(user)} description={<bdi data-testid="admin-user-login">{user.login}</bdi>}
        actions={manages ? (
          <span className="admin-user-header-actions">
            <Button variant="secondary" disabled={busy} onClick={() => open("role")} data-testid="admin-user-role-btn">{t("adminUsers.role.open")}</Button>
            <Button variant="danger" disabled={busy} onClick={() => open("revoke")} data-testid="admin-user-revoke-btn">{t("adminUsers.revoke.open")}</Button>
            {!self && (disabled
              ? <Button variant="secondary" disabled={busy} onClick={() => open("state")} data-testid="admin-user-enable-btn">{t("adminUsers.enable.open")}</Button>
              : <Button variant="danger" disabled={busy} onClick={() => open("state")} data-testid="admin-user-disable-btn">{t("adminUsers.disable.open")}</Button>)}
          </span>
        ) : <span className="muted small" data-testid="admin-user-superadmin-only">{t("adminUsers.superadminOnly")}</span>} />
      <p className="sr-only" role="status" aria-live="polite" data-testid="admin-user-status">
        {done === "revoke" ? t("adminUsers.revoke.done") : done === "role" ? t("adminUsers.role.done")
          : done === "disable" ? t("adminUsers.disable.done") : done === "enable" ? t("adminUsers.enable.done") : ""}
      </p>
      {self && manages && <p className="muted small" data-testid="admin-user-state-self">{t("adminUsers.state.self")}</p>}
      <Card data-testid="admin-user-facts">
        <KeyValue items={[
          { label: t("adminUsers.column.role"), value: <UserRoleBadge role={user.role} data-testid="admin-user-role" /> },
          {
            label: t("adminUsers.column.state"),
            value: disabled
              ? <span className="admin-user-state"><UserDisabledBadge disabledAt={user.disabledAt} data-testid="admin-user-disabled" /> {formatDateTime(user.disabledAt, locale)}</span>
              : <span data-testid="admin-user-enabled">{t("user.state.enabled")}</span>,
          },
          { label: t("adminUsers.column.source"), value: sourceLabel(user.authSource), testId: "admin-user-source" },
          { label: t("adminUsers.detail.id"), value: <code>{user.id}</code> },
          { label: t("adminUsers.column.created"), value: user.createdAt ? formatDateTime(user.createdAt, locale) : "—" },
          { label: t("adminUsers.detail.updated"), value: user.updatedAt ? formatDateTime(user.updatedAt, locale) : "—" },
        ]} />
      </Card>
      {(self || readsPrivate) && <UserStatsSection store={store} />}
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
      {pending === "state" && !self && <StateDialog actions={store.actions} user={user} onClose={() => setPending(null)} />}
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

/**
 * The knowledge counts. Another user's are an audited private read: held
 * behind "Show counts" with the audit notice; a required reason is asked for
 * in a dialog that stays open (busy) through the read and keeps the typed
 * reason on a failure; a 503 audit_unavailable is explained. Focus returns to
 * the section heading when the dialog closes. The viewer's own counts are
 * read at once (no audit row).
 */
const UserStatsSection = observer(function UserStatsSection({ store }: { store: AdminUserDetailStore }) {
  const { t } = useI18n();
  const { stats } = store;
  const heading = useRef<HTMLHeadingElement>(null);
  const [reasonOpen, setReasonOpen] = useState(true);
  const pending = store.statsReasonPending;
  const wasPending = useRef(pending);
  useEffect(() => {
    if (wasPending.current && !pending) heading.current?.focus();
    wasPending.current = pending;
  }, [pending]);
  const failure = store.statsReasonError;
  return (
    <section className="admin-user-section" aria-labelledby="admin-user-stats-title" data-testid="admin-user-stats">
      <h2 id="admin-user-stats-title" ref={heading} tabIndex={-1}>{t("adminUsers.stats.title")}</h2>
      {!store.self && (
        <Notice variant="warning" data-testid="admin-user-stats-audit-notice"
          action={!store.statsReleased ? <Button onClick={() => void store.showStats()} data-testid="admin-user-stats-show-btn">{t("adminUsers.stats.show")}</Button> : undefined}>
          {t("adminUsers.stats.audited")}
        </Notice>
      )}
      {store.statsReleased && (pending
        ? (
          <Notice variant="warning" data-testid="admin-user-stats-reason-required"
            action={<Button onClick={() => setReasonOpen(true)} data-testid="admin-user-stats-reason-btn">{t("sessions.detail.giveReason")}</Button>}>
            {t("adminUsers.stats.reasonTitle")}
          </Notice>
        )
        : <StatsBody store={store} />)}
      {store.statsReleased && stats.view === "ready" && stats.value && <StatsCounts stats={stats.value} />}
      {pending && (
        <ReasonDialog open={reasonOpen} title={t("adminUsers.stats.reasonTitle")} busy={stats.view === "loading"} testId="admin-user-stats-reason-dialog"
          error={failure !== null ? <StatsFailure error={failure} /> : undefined}
          onCancel={() => { setReasonOpen(false); heading.current?.focus(); }}
          onConfirm={(reason) => void store.readStatsWithReason(reason)} />
      )}
    </section>
  );
});

const StatsBody = observer(function StatsBody({ store }: { store: AdminUserDetailStore }) {
  const { t } = useI18n();
  const { stats } = store;
  if (stats.view === "loading") return <Loading label={t("common.loading")} data-testid="admin-user-stats-loading" />;
  if (stats.view === "ready") {
    return store.statsReason
      ? <p className="muted small" data-testid="admin-user-stats-reason"><Isolated text={t("adminUsers.stats.reasonShown", { reason: slot(0) })} values={[store.statsReason]} /></p>
      : null;
  }
  return <StatsFailure error={stats.error} onRetry={() => void store.showStats()} />;
});

function StatsFailure({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  const { t } = useI18n();
  if (isAuditUnavailable(error)) {
    return (
      <Notice variant="error" data-testid="admin-user-stats-audit-unavailable"
        action={onRetry ? <Button onClick={onRetry} data-testid="admin-user-stats-retry-btn">{t("errors.retry")}</Button> : undefined}>
        {t("adminUsers.stats.unavailable")}
      </Notice>
    );
  }
  return <ErrorState error={error} onRetry={onRetry} data-testid="admin-user-stats-error" />;
}

function StatsCounts({ stats }: { stats: UserStats }) {
  const { t, locale } = useI18n();
  const number = (value: number) => value.toLocaleString(locale);
  return (
    <Card data-testid="admin-user-stats-counts">
      <KeyValue items={[
        { label: t("adminUsers.stats.notes"), value: number(stats.notes), testId: "admin-user-stats-notes" },
        { label: t("adminUsers.stats.decisions"), value: number(stats.decisions), testId: "admin-user-stats-decisions" },
        { label: t("adminUsers.stats.attempts"), value: number(stats.attempts), testId: "admin-user-stats-attempts" },
        { label: t("adminUsers.stats.handoffs"), value: number(stats.handoffs), testId: "admin-user-stats-handoffs" },
        { label: t("adminUsers.stats.takeaways"), value: number(stats.takeaways), testId: "admin-user-stats-takeaways" },
        { label: t("adminUsers.stats.takeawaysProposed"), value: number(stats.takeawaysProposed), testId: "admin-user-stats-proposed" },
        {
          label: stats.sessionsSince ? t("adminUsers.stats.sessions", { since: formatDateTime(stats.sessionsSince, locale) }) : t("adminUsers.detail.sessions"),
          value: number(stats.sessions), testId: "admin-user-stats-sessions",
        },
        { label: t("adminUsers.stats.machines"), value: number(stats.machines), testId: "admin-user-stats-machines" },
      ]} />
    </Card>
  );
}
