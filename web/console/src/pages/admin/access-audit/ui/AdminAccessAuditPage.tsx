import { useEffect } from "react";
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { ApiError, useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatRelativeTime, ownValue, usePageStore } from "@/shared/lib";
import {
  Badge, Button, EmptyState, ErrorState, Field, Input, Isolated, LoadMore, Loading, Notice, PageHeader, Select, Table, slot,
  type BadgeTone, type TableColumn,
} from "@/shared/ui";
import { UserSelect } from "@/entities/user";
import {
  ACCESS_AUDIT_KINDS, AccessAuditStore, accessAuditFiltersFromQuery, queryFromAccessAuditFilters, type AccessAuditFilters, type AccessAuditRow,
} from "../model/AccessAuditStore";
import "./admin-access-audit.css";

const ROOT = routeById("admin-access-audit").testId;
const INVALID_ADDRESS = new ApiError(404, "not_found", "the address holds a filter the audit of reads cannot read");

/** The action and kind labels are the ones of the user's own "Who looked at my data" page. */
const ACTION: Record<string, { key: MessageKey; tone: BadgeTone }> = {
  read: { key: "access.action.read", tone: "warning" },
  list: { key: "access.action.list", tone: "info" },
  stream: { key: "access.action.stream", tone: "info" },
  write: { key: "access.action.write", tone: "danger" },
};
const KIND: Record<string, MessageKey> = {
  note: "access.kind.note", decision: "access.kind.decision", attempt: "access.kind.attempt", handoff: "access.kind.handoff",
  session: "access.kind.session", hook_health: "access.kind.hookHealth", graph: "access.kind.graph", takeaway: "access.kind.takeaway",
  proposal: "access.kind.proposal",
};

/**
 * Route `admin-access-audit`: every admin read of another user's private
 * data. Opening it writes no row: the server does not audit this route, and
 * the page opens none of the entities it lists (no links: a click would be a
 * new audited read).
 */
export const AdminAccessAuditPage = observer(function AdminAccessAuditPage() {
  const [params] = useSearchParams();
  const filters = accessAuditFiltersFromQuery(params);
  const { t } = useI18n();
  return (
    <div className="page admin-access-audit-page" data-testid={ROOT}>
      <PageHeader title={t("adminAccessAudit.title")} description={t("adminAccessAudit.description")} />
      <Notice variant="info" data-testid="admin-access-audit-explainer">{t("adminAccessAudit.explainer")}</Notice>
      {filters ? <Browser initial={filters} /> : <ErrorState error={INVALID_ADDRESS} data-testid="admin-access-audit-invalid-address" />}
    </div>
  );
});

const Browser = observer(function Browser({ initial }: { initial: AccessAuditFilters }) {
  const api = useApi();
  const store = usePageStore(() => new AccessAuditStore(api, initial), []);
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  useEffect(() => {
    const next = accessAuditFiltersFromQuery(new URLSearchParams(query));
    if (next) void store.syncFrom(next);
  }, [store, query]);
  const apply = (change: Partial<AccessAuditFilters>) => {
    void store.set(change);
    if (store.sendable) setParams(queryFromAccessAuditFilters(store.filters), { replace: false });
  };
  return (
    <>
      <Filters store={store} apply={apply} />
      <Results store={store} />
    </>
  );
});

const Filters = observer(function Filters({ store, apply }: { store: AccessAuditStore; apply: (change: Partial<AccessAuditFilters>) => void }) {
  const { t } = useI18n();
  const { filters } = store;
  const users = store.users.value ?? [];
  const untilError = store.untilInvalid ? t("adminAudit.filter.dayInvalid") : store.rangeInverted ? t("adminAudit.filter.rangeInverted") : undefined;
  return (
    <form className="admin-access-audit-filters" role="search" aria-label={t("adminAccessAudit.filters")} data-testid="admin-access-audit-filters"
      onSubmit={(event) => event.preventDefault()}>
      <Field id="admin-access-audit-actor" label={t("adminAccessAudit.filter.reader")}>
        <UserSelect id="admin-access-audit-actor" users={users} value={filters.actor} emptyLabel={t("adminAccessAudit.filter.anyone")}
          data-testid="admin-access-audit-actor-select" onChange={(actor) => apply({ actor })} />
      </Field>
      <Field id="admin-access-audit-subject" label={t("adminAccessAudit.filter.owner")}>
        <UserSelect id="admin-access-audit-subject" users={users} value={filters.subject} emptyLabel={t("adminAccessAudit.filter.anyone")}
          data-testid="admin-access-audit-subject-select" onChange={(subject) => apply({ subject })} />
      </Field>
      <Field id="admin-access-audit-kind" label={t("adminAccessAudit.filter.kind")}>
        <Select id="admin-access-audit-kind" value={filters.entityKind} data-testid="admin-access-audit-kind-select"
          onChange={(event) => apply({ entityKind: event.target.value })}>
          <option value="">{t("adminAccessAudit.filter.anyKind")}</option>
          {ACCESS_AUDIT_KINDS.map((kind) => {
            const key = ownValue(KIND, kind);
            return <option key={kind} value={kind}>{key ? t(key) : kind}</option>;
          })}
          {filters.entityKind && !(ACCESS_AUDIT_KINDS as readonly string[]).includes(filters.entityKind)
            && <option value={filters.entityKind}>{filters.entityKind}</option>}
        </Select>
      </Field>
      <Field id="admin-access-audit-since" label={t("adminAudit.filter.since")} error={store.sinceInvalid ? t("adminAudit.filter.dayInvalid") : undefined}>
        <Input id="admin-access-audit-since" type="date" value={filters.since} max={filters.until || undefined} data-testid="admin-access-audit-since-input"
          aria-invalid={store.sinceInvalid || undefined} aria-describedby={store.sinceInvalid ? "admin-access-audit-since-error" : undefined}
          onChange={(event) => apply({ since: event.target.value })} />
      </Field>
      <Field id="admin-access-audit-until" label={t("adminAudit.filter.until")} error={untilError}>
        <Input id="admin-access-audit-until" type="date" value={filters.until} min={filters.since || undefined} data-testid="admin-access-audit-until-input"
          aria-invalid={untilError ? true : undefined} aria-describedby={untilError ? "admin-access-audit-until-error" : undefined}
          onChange={(event) => apply({ until: event.target.value })} />
      </Field>
      <div className="admin-access-audit-filter-actions">
        <Button type="button" variant="secondary" disabled={!store.filtered} data-testid="admin-access-audit-clear-btn"
          onClick={() => apply({ actor: "", subject: "", entityKind: "", since: "", until: "" })}>{t("adminAudit.filter.clear")}</Button>
      </div>
      {store.users.view === "error" && (
        <Notice variant="warning" data-testid="admin-access-audit-users-error">{t("adminAccessAudit.usersUnavailable")}</Notice>
      )}
    </form>
  );
});

/** A person: display name with login, the login alone, or the id of a removed account. */
function Person({ login, name, id, testId }: { login: string; name: string; id: string; testId: string }) {
  const { t } = useI18n();
  if (!login && !name) return <span data-testid={testId}>{t("adminAccessAudit.removed", { id: id || "—" })}</span>;
  return (
    <span data-testid={testId}>
      {name && login && name !== login
        ? <Isolated text={t("access.actorNamed", { name: slot(0), login: slot(1) })} values={[name, login]} />
        : <bdi>{name || login}</bdi>}
    </span>
  );
}

const Results = observer(function Results({ store }: { store: AccessAuditStore }) {
  const { t, locale } = useI18n();
  const { list } = store;
  const what = (row: AccessAuditRow) => {
    const key = ownValue(KIND, row.entityKind);
    const kind = key ? t(key) : row.entityKind;
    return row.entityId
      ? <span className="admin-access-audit-value">{t("access.what.one", { kind, id: row.entityId })}</span>
      : <span>{t("access.what.many", { kind, count: row.count })}</span>;
  };
  const columns: TableColumn<AccessAuditRow>[] = [
    { id: "when", header: t("adminAudit.column.when"), cell: (row) => (
      <time dateTime={row.at} title={formatDateTime(row.at, locale)}>{formatRelativeTime(row.at, locale)}</time>
    ) },
    { id: "reader", header: t("adminAccessAudit.column.reader"), cell: (row) => (
      <Person login={row.actorLogin} name={row.actorDisplayName} id={row.actorId} testId="admin-access-audit-row-reader" />
    ) },
    { id: "owner", header: t("adminAccessAudit.column.owner"), cell: (row) => (
      <Person login={row.subjectLogin} name={row.subjectDisplayName} id={row.subjectUserId} testId="admin-access-audit-row-owner" />
    ) },
    { id: "action", header: t("access.column.action"), cell: (row) => {
      const meta = ownValue(ACTION, row.action);
      return <Badge tone={meta?.tone ?? "neutral"} data-testid="admin-access-audit-row-action">{meta ? t(meta.key) : row.action}</Badge>;
    } },
    { id: "what", header: t("access.column.what"), cell: what },
    { id: "reason", header: t("access.column.reason"), cell: (row) => (row.reason
      ? <bdi className="admin-access-audit-value" data-testid="admin-access-audit-row-reason">{row.reason}</bdi>
      : <span className="muted">{t(row.action === "read" ? "access.noReason" : "access.reasonNotAsked")}</span>) },
    { id: "route", header: t("access.column.route"), cell: (row) => <code className="small admin-access-audit-value">{row.route}</code> },
  ];
  return (
    <section className="admin-access-audit-results" aria-busy={list.view === "loading"}>
      {list.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-access-audit-loading" />}
      {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="admin-access-audit-error" />}
      {list.view === "empty" && (
        <EmptyState title={t(store.filtered ? "adminAccessAudit.emptyFiltered" : "adminAccessAudit.empty")} data-testid="admin-access-audit-empty" />
      )}
      {list.view === "filled" && (
        <>
          <Table caption={t("adminAccessAudit.caption")} columns={columns} rows={list.items} rowKey={(row) => row.id} cardTitle={what}
            data-testid="admin-access-audit-table" />
          <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
            onLoadMore={list.loadMore} testId="admin-access-audit-load-more" />
        </>
      )}
    </section>
  );
});
