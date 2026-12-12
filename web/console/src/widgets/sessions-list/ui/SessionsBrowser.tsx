import { useEffect, type ReactNode } from "react";
import { observer } from "mobx-react-lite";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatDuration, formatNumber, formatRelativeTime, usePageStore } from "@/shared/lib";
import { Button, EmptyState, ErrorState, Field, Input, LoadMore, Loading, Notice, Select, Table, type TableColumn } from "@/shared/ui";
import { useSession } from "@/entities/session";
import { machineLabel } from "@/entities/machine";
import {
  SESSION_OUTCOMES, SESSION_STATUSES, SessionOutcomeBadge, SessionStatusBadge, SessionVisibilityBadge, isSessionStatus, sessionDurationMs,
  sessionOutcomeMeta, sessionStatusMeta, type WorkSession,
} from "@/entities/work-session";
import { SessionsListStore } from "../model/SessionsListStore";
import {
  isSessionOutcome, queryFromSessionFilters, sessionFiltersFromQuery, type SessionFilters,
} from "../model/filters";
import "./sessions-list.css";

import { INVALID_SESSIONS_ADDRESS } from "../model/address";
import { auditState, auditTarget, confirmationOf, covers, searchOf, type AuditConfirmation } from "../model/audit";

export interface UserFilterSlot {
  /** Renders the admin's user control; `onChange("")` is every user. */
  render: (value: string, onChange: (userId: string) => void) => ReactNode;
  /** The name shown in the user column; the id when absent or unknown. */
  userName?: (userId: string) => string;
}

/**
 * The location state a row link sets: where the detail's back link returns,
 * and the audited-read confirmation the list had for that address (the back
 * link hands it back so the list does not ask again).
 */
export interface SessionsListLinkState {
  back: string;
  audit?: AuditConfirmation;
}

export interface SessionsBrowserProps {
  /**
   * The admin page passes a user control: the list then reads `user=`
   * (every user when empty) instead of the caller's own sessions.
   */
  userFilter?: UserFilterSlot;
  /**
   * One user's sessions (an admin's user page): sent as `user=`, not in the
   * URL and not changeable. Takes precedence over `userFilter`.
   */
  fixedUser?: { id: string; userName?: (userId: string) => string };
  /**
   * The list of another user's or every user's sessions is read only after
   * the admin confirms that target; a changed target asks again. A
   * confirmation is kept in the list entry's history state (Back, the
   * detail's back link, a reload of the same address), never in storage.
   */
  auditGate?: boolean;
}

/**
 * The sessions list with its filters, kept in the URL. `/sessions` mounts it
 * without options (the caller's own sessions); `/admin/sessions` mounts it
 * with `userFilter`.
 */
export const SessionsBrowser = observer(function SessionsBrowser({ userFilter, fixedUser, auditGate = false }: SessionsBrowserProps) {
  const [params] = useSearchParams();
  const viewerId = useSession().principal?.id ?? "";
  // A fixed user is not part of the address: a `user` parameter there names nothing.
  const slot = fixedUser ? undefined : userFilter;
  const parsed = sessionFiltersFromQuery(params, { userFilter: slot !== undefined });
  if (!parsed.valid) return <ErrorState error={INVALID_SESSIONS_ADDRESS} data-testid="sessions-invalid-address" />;
  // The signed-in area always has a principal; without one nothing is read (an own list needs the own id).
  if (!viewerId) return null;
  const initial = fixedUser ? { ...parsed.filters, user: fixedUser.id } : parsed.filters;
  return <Browser initial={initial} userFilter={slot} fixedUser={fixedUser} auditGate={auditGate} viewerId={viewerId} />;
});

const Browser = observer(function Browser({ initial, userFilter, fixedUser, auditGate, viewerId }: {
  initial: SessionFilters; userFilter?: UserFilterSlot; fixedUser?: SessionsBrowserProps["fixedUser"]; auditGate: boolean; viewerId: string;
}) {
  const api = useApi();
  const session = useSession();
  const location = useLocation();
  const [params, setParams] = useSearchParams();
  const withUsers = userFilter !== undefined || fixedUser !== undefined;
  const readsOthers = withUsers && (session.principal?.capabilities.includes("records.read_others_private") ?? false);
  const gate = auditGate && readsOthers;
  const kept = confirmationOf(location.state);
  const store = usePageStore(
    () => new SessionsListStore(api, initial, {
      userFilter: withUsers, viewerId, auditGate: gate,
      confirmed: covers(kept, auditTarget(initial.user), location.search) ? auditTarget(initial.user) : null,
    }),
    [withUsers, viewerId, fixedUser?.id],
  );
  const navigate = useNavigate();
  const { t } = useI18n();
  const query = params.toString();
  const fixedId = fixedUser?.id;
  const withSlot = userFilter !== undefined;
  useEffect(() => {
    const next = sessionFiltersFromQuery(new URLSearchParams(query), { userFilter: withSlot });
    if (!next.valid) return;
    // An old bookmark's dropped value (a relative "since=7d"): rewrite the address without it.
    if (next.dropped) setParams(addressOf(next.filters, fixedId !== undefined), { replace: true });
    const filters = fixedId !== undefined ? { ...next.filters, user: fixedId } : next.filters;
    void store.syncFrom(filters).then(() => {
      // Back or forward to an entry whose confirmation covers its own address.
      if (covers(confirmationOf(location.state), auditTarget(filters.user), location.search)) void store.accept(auditTarget(filters.user));
    });
  }, [store, query, withSlot, fixedId, setParams, location.state, location.search]);
  /** The confirmation to keep with an address of these filters (only for the confirmed target). */
  const keep = (search: string): AuditConfirmation | null =>
    gate && store.confirmed !== null && store.confirmed === store.target ? { target: store.confirmed, search } : null;
  // Filters that cannot be sent are not written either: the URL keeps the last
  // valid ones, so the query effect never overwrites what the user is typing.
  const write = (apply: () => void, replace = false) => {
    apply();
    if (!store.sendable) return;
    const address = addressOf(store.filters, fixedUser !== undefined);
    setParams(address, { replace, state: auditState(keep(searchOf(address))) });
  };
  const confirm = () => {
    void store.release();
    // The entry itself remembers the confirmation: Back from a detail lands here without asking again.
    void navigate({ pathname: location.pathname, search: location.search, hash: location.hash },
      { replace: true, state: { ...(isRecord(location.state) ? location.state : {}), ...auditState(keep(location.search)) } });
  };
  const notice = readsOthers && store.filters.user !== viewerId;
  const userName = fixedUser?.userName ?? userFilter?.userName;
  return (
    <div className="sessions-browser">
      <SessionFilterBar store={store} write={write} userFilter={userFilter} />
      {store.held ? (
        <Notice variant="warning" data-testid="sessions-audit-gate"
          action={<Button variant="primary" onClick={confirm} data-testid="sessions-audit-gate-btn">{t("sessions.auditGateShow")}</Button>}>
          {t("sessions.auditGate")}
        </Notice>
      ) : notice && <Notice variant="warning" data-testid="sessions-audit-notice">{t("sessions.auditNotice")}</Notice>}
      {!store.held && <SessionResults store={store} userName={userName} />}
    </div>
  );
});

const isRecord = (value: unknown): value is Record<string, unknown> => value !== null && typeof value === "object";

/** The address of the filters; a fixed user is left out of it. */
function addressOf(filters: SessionFilters, fixedUser: boolean): Record<string, string> {
  return queryFromSessionFilters(fixedUser ? { ...filters, user: "" } : filters);
}

const SessionFilterBar = observer(function SessionFilterBar({ store, write, userFilter }: {
  store: SessionsListStore; write: (apply: () => void, replace?: boolean) => void; userFilter?: UserFilterSlot;
}) {
  const { t } = useI18n();
  const { filters } = store;
  const projects = store.projects.value ?? [];
  const machines = store.machines.value ?? [];
  const untilError = store.untilInvalid ? t("sessions.filter.dayInvalid") : store.rangeInverted ? t("sessions.filter.rangeInverted") : undefined;
  return (
    <form className="sessions-filters" role="search" aria-label={t("sessions.filters")} data-testid="sessions-filters"
      onSubmit={(event) => event.preventDefault()}>
      {userFilter && <div className="sessions-filter-user">{userFilter.render(filters.user, (user) => write(() => void store.setUser(user)))}</div>}
      <Field id="sessions-project" label={t("sessions.filter.project")}>
        <Select id="sessions-project" value={filters.project} data-testid="sessions-project-select"
          onChange={(event) => write(() => void store.setProject(event.target.value))}>
          <option value="">{t("sessions.filter.anyProject")}</option>
          {projects.map((project) => <option key={project.id} value={project.id}>{project.name}</option>)}
        </Select>
      </Field>
      <Field id="sessions-harness" label={t("sessions.filter.harness")} error={store.harnessInvalid ? t("sessions.filter.harnessInvalid") : undefined}>
        <Input id="sessions-harness" value={filters.harness} autoComplete="off" spellCheck={false} data-testid="sessions-harness-input"
          aria-invalid={store.harnessInvalid || undefined} aria-describedby={store.harnessInvalid ? "sessions-harness-error" : undefined}
          placeholder={t("sessions.filter.harnessPlaceholder")}
          onChange={(event) => write(() => store.setHarness(event.target.value), true)} />
      </Field>
      <Field id="sessions-machine" label={t("sessions.filter.machine")}>
        <Select id="sessions-machine" value={filters.machine} data-testid="sessions-machine-select"
          onChange={(event) => write(() => void store.setMachine(event.target.value))}>
          <option value="">{t("sessions.filter.anyMachine")}</option>
          {machines.map((machine) => <option key={machine.id} value={machine.id}>{machineLabel(machine)}</option>)}
          {filters.machine && !machines.some((machine) => machine.id === filters.machine) && <option value={filters.machine}>{filters.machine}</option>}
        </Select>
      </Field>
      <Field id="sessions-status" label={t("sessions.filter.status")}>
        <Select id="sessions-status" value={filters.status} data-testid="sessions-status-select"
          onChange={(event) => write(() => void store.setStatus(isSessionStatus(event.target.value) ? event.target.value : ""))}>
          <option value="">{t("sessions.filter.anyStatus")}</option>
          {SESSION_STATUSES.map((status) => {
            const meta = sessionStatusMeta(status);
            return <option key={status} value={status}>{meta ? t(meta.key) : status}</option>;
          })}
        </Select>
      </Field>
      <Field id="sessions-outcome" label={t("sessions.filter.outcome")} hint={t("sessions.filter.outcomeHint")}>
        <Select id="sessions-outcome" value={filters.outcome} data-testid="sessions-outcome-select"
          onChange={(event) => write(() => void store.setOutcome(isSessionOutcome(event.target.value) ? event.target.value : ""))}>
          <option value="">{t("sessions.filter.anyOutcome")}</option>
          {SESSION_OUTCOMES.map((outcome) => {
            const meta = sessionOutcomeMeta(outcome);
            return <option key={outcome} value={outcome}>{meta ? t(meta.key) : outcome}</option>;
          })}
        </Select>
      </Field>
      <Field id="sessions-since" label={t("sessions.filter.since")} error={store.sinceInvalid ? t("sessions.filter.dayInvalid") : undefined}>
        <Input id="sessions-since" type="date" value={filters.since} max={filters.until || undefined} data-testid="sessions-since-input"
          aria-invalid={store.sinceInvalid || undefined} aria-describedby={store.sinceInvalid ? "sessions-since-error" : undefined}
          onChange={(event) => write(() => void store.setSince(event.target.value))} />
      </Field>
      <Field id="sessions-until" label={t("sessions.filter.until")} error={untilError}>
        <Input id="sessions-until" type="date" value={filters.until} min={filters.since || undefined} data-testid="sessions-until-input"
          aria-invalid={untilError ? true : undefined} aria-describedby={untilError ? "sessions-until-error" : undefined}
          onChange={(event) => write(() => void store.setUntil(event.target.value))} />
      </Field>
    </form>
  );
});

const SessionResults = observer(function SessionResults({ store, userName }: { store: SessionsListStore; userName?: (userId: string) => string }) {
  const { t } = useI18n();
  const { list } = store;
  const settled = list.view === "filled" || list.view === "empty";
  const filtered = Object.keys(queryFromSessionFilters(store.filters)).some((key) => key !== "user");
  return (
    <section className="sessions-results" aria-busy={list.view === "loading"}>
      <p className="sr-only" role="status" data-testid="sessions-result-count">
        {settled ? t("sessions.count", { count: list.items.length }) : ""}
      </p>
      {list.view === "loading" && <Loading label={t("common.loading")} data-testid="sessions-list-loading" />}
      {list.view === "error" && <ErrorState error={list.error} onRetry={store.reloadList} data-testid="sessions-list-error" />}
      {list.view === "empty" && (filtered
        ? <EmptyState title={t("sessions.emptyFiltered")} hint={t("sessions.emptyFilteredHint")} data-testid="sessions-empty-filtered" />
        : <EmptyState title={t(store.userFilter ? "sessions.emptyAll" : "sessions.empty")} hint={t("sessions.emptyHint")} data-testid="sessions-empty" />)}
      {list.view === "filled" && (
        <>
          <SessionsTable store={store} rows={list.items} userName={userName} />
          <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
            onLoadMore={list.loadMore} testId="sessions-load-more" />
        </>
      )}
    </section>
  );
});

const SessionsTable = observer(function SessionsTable({ store, rows, userName }: {
  store: SessionsListStore; rows: readonly WorkSession[]; userName?: (userId: string) => string;
}) {
  const { t, locale } = useI18n();
  const location = useLocation();
  // The detail's back link returns here, filters included.
  const kept = store.auditGate && store.confirmed === store.target ? { target: store.target, search: location.search } : undefined;
  const linkState: SessionsListLinkState = { back: `${location.pathname}${location.search}`, ...(kept ? { audit: kept } : {}) };
  const title = (row: WorkSession) => (
    <Link to={`/sessions/${encodeURIComponent(row.id)}`} state={linkState} data-testid="sessions-row-link">
      {t("sessions.row.title", { harness: row.harness || t("sessions.unknownHarness"), started: formatDateTime(row.startedAt, locale) })}
    </Link>
  );
  const duration = (row: WorkSession) => {
    const ms = sessionDurationMs(row);
    return ms === null ? "—" : formatDuration(ms, locale);
  };
  const columns: TableColumn<WorkSession>[] = [
    { id: "session", header: t("sessions.column.session"), cell: title, hideInCard: true },
    { id: "started", header: t("sessions.column.started"), cell: (row) => <time dateTime={row.startedAt} title={formatDateTime(row.startedAt, locale)}>{formatRelativeTime(row.startedAt, locale)}</time> },
    { id: "project", header: t("sessions.column.project"), cell: (row) => row.projectId ? <bdi>{store.projectName(row.projectId)}</bdi> : <span className="muted">{t("sessions.noProject")}</span> },
    { id: "machine", header: t("sessions.column.machine"), cell: (row) => <bdi>{store.machineName(row)}</bdi> },
    { id: "status", header: t("sessions.column.status"), cell: (row) => <SessionStatusBadge status={row.status} /> },
    { id: "outcome", header: t("sessions.column.outcome"), cell: (row) => <SessionOutcomeBadge outcome={row.outcome} /> },
    { id: "duration", header: t("sessions.column.duration"), cell: duration },
    { id: "tools", header: t("sessions.column.toolCalls"), cell: (row) => formatNumber(row.counters.toolCalls, locale) },
    { id: "visibility", header: t("sessions.column.visibility"), cell: (row) => <SessionVisibilityBadge visibility={row.visibility} /> },
    ...(store.userFilter ? [{ id: "user", header: t("sessions.column.user"), cell: (row: WorkSession) => row.userId ? <bdi>{userName?.(row.userId) || row.userId}</bdi> : "—" }] : []),
  ];
  return <Table caption={t("sessions.caption")} columns={columns} rows={rows} rowKey={(row) => row.id} cardTitle={title} data-testid="sessions-table" />;
});
