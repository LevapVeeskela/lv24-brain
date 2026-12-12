import { useEffect } from "react";
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { ApiError, useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatNumber, formatRelativeTime, saveBlob, usePageStore } from "@/shared/lib";
import {
  Button, EmptyState, ErrorState, Field, Input, KeyValue, LoadMore, Loading, Notice, PageHeader, Table, type TableColumn,
} from "@/shared/ui";
import { AUDIT_EXPORT_LIMIT, AuditStore, type AuditEntry } from "../model/AuditStore";
import { auditFiltersFromQuery, queryFromAuditFilters, type AuditFilters, type AuditTextFilter } from "../model/filters";
import "./admin-audit.css";

const ROOT = routeById("admin-audit").testId;
const INVALID_ADDRESS = new ApiError(404, "not_found", "the address holds a filter the audit log cannot read");

const TEXT_FIELDS: ReadonlyArray<{ key: AuditTextFilter; label: MessageKey; testId: string }> = [
  { key: "actor", label: "adminAudit.filter.actor", testId: "admin-audit-actor-input" },
  { key: "action", label: "adminAudit.filter.action", testId: "admin-audit-action-input" },
  { key: "entityKind", label: "adminAudit.filter.entityKind", testId: "admin-audit-entity-kind-input" },
  { key: "entityId", label: "adminAudit.filter.entityId", testId: "admin-audit-entity-id-input" },
];

/** `brain-audit-<YYYYMMDD-HHMM>.csv` in local time. */
function csvFileName(now = new Date()): string {
  const pad = (value: number) => String(value).padStart(2, "0");
  return `brain-audit-${now.getFullYear()}${pad(now.getMonth() + 1)}${pad(now.getDate())}-${pad(now.getHours())}${pad(now.getMinutes())}.csv`;
}

/** Route `admin-audit`: the server's audit log (entity changes and security events), filtered, paged, exportable as CSV. */
export const AdminAuditPage = observer(function AdminAuditPage() {
  const [params] = useSearchParams();
  const filters = auditFiltersFromQuery(params);
  const { t } = useI18n();
  return (
    <div className="page admin-audit-page" data-testid={ROOT}>
      <PageHeader title={t("adminAudit.title")} description={t("adminAudit.description")} />
      {filters ? <AuditBrowser initial={filters} /> : <ErrorState error={INVALID_ADDRESS} data-testid="admin-audit-invalid-address" />}
    </div>
  );
});

const AuditBrowser = observer(function AuditBrowser({ initial }: { initial: AuditFilters }) {
  const api = useApi();
  const store = usePageStore(() => new AuditStore(api, initial), []);
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  useEffect(() => {
    const next = auditFiltersFromQuery(new URLSearchParams(query));
    if (next) void store.syncFrom(next);
  }, [store, query]);
  const write = (apply: () => void, replace = false) => {
    apply();
    if (store.sendable) setParams(queryFromAuditFilters(store.filters), { replace });
  };
  return (
    <>
      <AuditFilterBar store={store} write={write} />
      <ExportBar store={store} />
      <AuditResults store={store} />
    </>
  );
});

const AuditFilterBar = observer(function AuditFilterBar({ store, write }: { store: AuditStore; write: (apply: () => void, replace?: boolean) => void }) {
  const { t } = useI18n();
  const { filters } = store;
  const untilError = store.untilInvalid ? t("adminAudit.filter.dayInvalid") : store.rangeInverted ? t("adminAudit.filter.rangeInverted") : undefined;
  return (
    <form className="admin-audit-filters" role="search" aria-label={t("adminAudit.filters")} data-testid="admin-audit-filters"
      onSubmit={(event) => event.preventDefault()}>
      {TEXT_FIELDS.map(({ key, label, testId }) => {
        const id = `admin-audit-${key}`;
        const invalid = store.textInvalid(key);
        return (
          <Field key={key} id={id} label={t(label)} error={invalid ? t("adminAudit.filter.textInvalid") : undefined}>
            <Input id={id} value={filters[key]} autoComplete="off" spellCheck={false} maxLength={256} data-testid={testId}
              aria-invalid={invalid || undefined} aria-describedby={invalid ? `${id}-error` : undefined}
              onChange={(event) => write(() => store.setText(key, event.target.value), true)} />
          </Field>
        );
      })}
      <Field id="admin-audit-since" label={t("adminAudit.filter.since")} error={store.sinceInvalid ? t("adminAudit.filter.dayInvalid") : undefined}>
        <Input id="admin-audit-since" type="date" value={filters.since} max={filters.until || undefined} data-testid="admin-audit-since-input"
          aria-invalid={store.sinceInvalid || undefined} aria-describedby={store.sinceInvalid ? "admin-audit-since-error" : undefined}
          onChange={(event) => write(() => void store.setDay("since", event.target.value))} />
      </Field>
      <Field id="admin-audit-until" label={t("adminAudit.filter.until")} error={untilError}>
        <Input id="admin-audit-until" type="date" value={filters.until} min={filters.since || undefined} data-testid="admin-audit-until-input"
          aria-invalid={untilError ? true : undefined} aria-describedby={untilError ? "admin-audit-until-error" : undefined}
          onChange={(event) => write(() => void store.setDay("until", event.target.value))} />
      </Field>
      <div className="admin-audit-filter-actions">
        <Button type="button" variant="secondary" disabled={!store.filtered} data-testid="admin-audit-clear-btn"
          onClick={() => write(() => void store.clear())}>{t("adminAudit.filter.clear")}</Button>
      </div>
    </form>
  );
});

const ExportBar = observer(function ExportBar({ store }: { store: AuditStore }) {
  const { t, locale } = useI18n();
  const state = store.exportState;
  const run = async () => {
    const csv = await store.exportCsv();
    if (csv !== null) saveBlob(new Blob([csv], { type: "text/csv;charset=utf-8" }), csvFileName());
  };
  return (
    <div className="admin-audit-export" data-testid="admin-audit-export">
      <Button type="button" variant="secondary" disabled={!store.sendable || state.status === "running"} data-testid="admin-audit-export-btn"
        onClick={() => void run()}>{t("adminAudit.export.button")}</Button>
      <p className="muted small">{t("adminAudit.export.limit", { limit: formatNumber(AUDIT_EXPORT_LIMIT, locale) })}</p>
      <p className="small" role="status" data-testid="admin-audit-export-status">
        {state.status === "running" && t("adminAudit.export.running", { count: state.rows })}
        {state.status === "done" && t(state.truncated ? "adminAudit.export.truncated" : "adminAudit.export.done", { count: state.rows })}
      </p>
      {state.status === "error" && <ErrorState error={state.error} onRetry={() => void run()} data-testid="admin-audit-export-error" />}
    </div>
  );
});

function Detail({ row }: { row: AuditEntry }) {
  const { t } = useI18n();
  if (row.detail.length === 0) return <span className="muted">—</span>;
  return (
    <details className="admin-audit-detail" data-testid="admin-audit-row-detail">
      <summary>{t("adminAudit.detail.summary", { count: row.detail.length })}</summary>
      <KeyValue items={row.detail.map(([key, value]) => ({ label: key, value: <span className="admin-audit-value">{value}</span> }))} />
    </details>
  );
}

const AuditResults = observer(function AuditResults({ store }: { store: AuditStore }) {
  const { t, locale } = useI18n();
  const { list } = store;
  const columns: TableColumn<AuditEntry>[] = [
    { id: "when", header: t("adminAudit.column.when"), cell: (row) => (
      <time dateTime={row.createdAt} title={formatDateTime(row.createdAt, locale)}>{formatRelativeTime(row.createdAt, locale)}</time>
    ) },
    { id: "actor", header: t("adminAudit.column.actor"), cell: (row) => (row.actor
      ? <bdi data-testid="admin-audit-row-actor">{row.actor}</bdi> : <span className="muted">{t("adminAudit.system")}</span>) },
    { id: "action", header: t("adminAudit.column.action"), cell: (row) => <code data-testid="admin-audit-row-action">{row.action}</code> },
    { id: "entity", header: t("adminAudit.column.entity"), cell: (row) => (row.entityKind || row.entityId
      ? <span className="admin-audit-value"><code>{row.entityKind}</code> <bdi>{row.entityId}</bdi></span> : <span className="muted">—</span>) },
    { id: "detail", header: t("adminAudit.column.detail"), cell: (row) => <Detail row={row} /> },
  ];
  return (
    <section className="admin-audit-results" aria-busy={list.view === "loading"}>
      {list.refreshError !== null && <Notice variant="error">{t("adminAudit.refreshFailed")}</Notice>}
      {list.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-audit-loading" />}
      {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="admin-audit-error" />}
      {list.view === "empty" && (
        <EmptyState title={t(store.filtered ? "adminAudit.emptyFiltered" : "adminAudit.empty")} data-testid="admin-audit-empty" />
      )}
      {list.view === "filled" && (
        <>
          <Table caption={t("adminAudit.caption")} columns={columns} rows={list.items} rowKey={(row) => row.id}
            cardTitle={(row) => <code>{row.action}</code>} data-testid="admin-audit-table" />
          <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
            onLoadMore={list.loadMore} testId="admin-audit-load-more" />
        </>
      )}
    </section>
  );
});
