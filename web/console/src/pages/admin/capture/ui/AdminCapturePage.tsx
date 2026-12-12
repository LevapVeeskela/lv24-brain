import { useEffect } from "react";
import { observer } from "mobx-react-lite";
import { Link, useSearchParams } from "react-router";
import { ApiError, useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatRelativeTime, usePageStore } from "@/shared/lib";
import {
  Badge, Button, EmptyState, ErrorState, Field, Loading, Notice, PageHeader, ReasonDialog, Select, Table, type TableColumn,
} from "@/shared/ui";
import { MachineStatusBadge } from "@/entities/machine";
import { UserSelect } from "@/entities/user";
import {
  CaptureStore, STALE_AFTER_CHOICES, captureFiltersFromQuery, isStaleAfter, queryFromCaptureFilters, type CaptureFilters, type MachineHealth,
} from "../model/CaptureStore";
import "./admin-capture.css";

const ROOT = routeById("admin-capture").testId;
const INVALID_ADDRESS = new ApiError(404, "not_found", "the address holds a filter capture health cannot read");

const STALE_LABEL: Record<(typeof STALE_AFTER_CHOICES)[number], MessageKey> = {
  "1h": "adminCapture.stale.1h", "6h": "adminCapture.stale.6h", "24h": "adminCapture.stale.24h",
  "72h": "adminCapture.stale.72h", "168h": "adminCapture.stale.168h",
};

/**
 * Route `admin-capture`: per machine, the newest session report, the engine
 * version and the reporting harnesses. Reading other users' machines is an
 * audited read, so the page reads only when the admin presses the button.
 */
export const AdminCapturePage = observer(function AdminCapturePage() {
  const [params] = useSearchParams();
  const filters = captureFiltersFromQuery(params);
  const { t } = useI18n();
  return (
    <div className="page admin-capture-page" data-testid={ROOT}>
      <PageHeader title={t("adminCapture.title")} description={t("adminCapture.description")} />
      {filters ? <CaptureView initial={filters} /> : <ErrorState error={INVALID_ADDRESS} data-testid="admin-capture-invalid-address" />}
    </div>
  );
});

const CaptureView = observer(function CaptureView({ initial }: { initial: CaptureFilters }) {
  const api = useApi();
  const { t } = useI18n();
  const store = usePageStore(() => new CaptureStore(api, initial), []);
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  useEffect(() => {
    const next = captureFiltersFromQuery(new URLSearchParams(query));
    if (next) void store.syncFrom(next);
  }, [store, query]);
  const apply = (change: Partial<CaptureFilters>) => {
    void store.set(change);
    setParams(queryFromCaptureFilters(store.filters), { replace: true });
  };
  const users = store.users.value ?? [];
  return (
    <>
      <Notice variant="info" data-testid="admin-capture-explainer">
        <p>{t("adminCapture.explainer", { threshold: t(STALE_LABEL[store.filters.staleAfter]) })}</p>
        <p>{t("adminCapture.notReported")}</p>
      </Notice>
      <form className="admin-capture-filters" aria-label={t("adminCapture.filters")} data-testid="admin-capture-filters"
        onSubmit={(event) => event.preventDefault()}>
        <Field id="admin-capture-user" label={t("adminCapture.filter.user")}>
          <UserSelect id="admin-capture-user" users={users} value={store.filters.userId} emptyLabel={t("adminCapture.filter.everyone")}
            data-testid="admin-capture-user-select" onChange={(userId) => apply({ userId })} />
        </Field>
        <Field id="admin-capture-stale" label={t("adminCapture.filter.staleAfter")}>
          <Select id="admin-capture-stale" value={store.filters.staleAfter} data-testid="admin-capture-stale-select"
            onChange={(event) => { if (isStaleAfter(event.target.value)) apply({ staleAfter: event.target.value }); }}>
            {STALE_AFTER_CHOICES.map((choice) => <option key={choice} value={choice}>{t(STALE_LABEL[choice])}</option>)}
          </Select>
        </Field>
        <div className="admin-capture-actions">
          {store.shown
            ? <Button type="button" variant="secondary" disabled={store.status === "loading"} data-testid="admin-capture-refresh-btn"
                onClick={() => void store.refresh()}>{t("adminCapture.refresh")}</Button>
            : <Button type="button" variant="primary" data-testid="admin-capture-show-btn" onClick={() => void store.show()}>
                {t("adminCapture.show")}</Button>}
        </div>
      </form>
      {!store.shown && <Notice variant="warning" data-testid="admin-capture-audit-gate">{t("adminCapture.auditGate")}</Notice>}
      <Results store={store} />
      <ReasonDialog open={store.reasonRequired} testId="admin-capture-reason-dialog" busy={store.status === "loading"}
        onCancel={store.dismissReason} onConfirm={(reason) => void store.showWithReason(reason)} />
    </>
  );
});

function When({ at, empty }: { at: string; empty: string }) {
  const { locale } = useI18n();
  if (!at) return <span className="muted">{empty}</span>;
  return <time dateTime={at} title={formatDateTime(at, locale)}>{formatRelativeTime(at, locale)}</time>;
}

const Results = observer(function Results({ store }: { store: CaptureStore }) {
  const { t, locale } = useI18n();
  if (store.status === "idle") return null;
  if (store.status === "loading" && !store.answer) return <Loading label={t("common.loading")} data-testid="admin-capture-loading" />;
  if (store.status === "error") return <ErrorState error={store.error} onRetry={() => void store.refresh()} data-testid="admin-capture-error" />;
  const answer = store.answer;
  if (!answer) return null;
  const machineLink = (row: MachineHealth) => (
    <Link to={`/admin/machines?user=${encodeURIComponent(row.userId)}`} data-testid="admin-capture-machine-link"><bdi>{row.name || row.machineId}</bdi></Link>
  );
  const columns: TableColumn<MachineHealth>[] = [
    { id: "machine", header: t("adminCapture.column.machine"), cell: machineLink, hideInCard: true },
    { id: "user", header: t("adminCapture.column.user"), cell: (row) => (
      <Link to={`/admin/users/${encodeURIComponent(row.userId)}`} data-testid="admin-capture-user-link"><bdi>{store.userName(row.userId)}</bdi></Link>
    ) },
    { id: "status", header: t("adminCapture.column.status"), cell: (row) => (
      <span className="admin-capture-badges">
        <MachineStatusBadge status={row.status} />
        {row.stale && <Badge tone="warning" data-testid="admin-capture-row-stale">{t("adminCapture.staleBadge")}</Badge>}
      </span>
    ) },
    { id: "lastEvent", header: t("adminCapture.column.lastEvent"), cell: (row) => <When at={row.lastEventAt} empty={t("adminCapture.noReport")} /> },
    { id: "lastSeen", header: t("adminCapture.column.lastSeen"), cell: (row) => <When at={row.lastSeen} empty="—" /> },
    { id: "engine", header: t("adminCapture.column.engine"), cell: (row) => (row.engineVersion ? <code>{row.engineVersion}</code> : <span className="muted">—</span>) },
    { id: "harnesses", header: t("adminCapture.column.harnesses"), cell: (row) => (row.harnesses.length === 0 ? <span className="muted">—</span> : (
      <ul className="admin-capture-harnesses">
        {row.harnesses.map((report) => (
          <li key={report.harness}>
            <code>{report.harness}</code> {t("adminCapture.harnessSessions", { count: report.sessions })}{" "}
            <When at={report.lastEventAt} empty="" />
          </li>
        ))}
      </ul>
    )) },
  ];
  return (
    <section className="admin-capture-results" aria-busy={store.status === "loading"}>
      <p className="small muted" role="status" data-testid="admin-capture-summary">
        {t("adminCapture.summary", { count: answer.items.length, stale: store.staleCount, at: formatDateTime(answer.generatedAt, locale) })}
      </p>
      <Notice variant="info" data-testid="admin-capture-audit-recorded">{t("adminCapture.auditRecorded")}</Notice>
      {answer.truncated && <Notice variant="warning" data-testid="admin-capture-truncated">{t("adminCapture.truncated")}</Notice>}
      {answer.limitedToProjects && <Notice variant="warning" data-testid="admin-capture-limited">{t("adminCapture.limited")}</Notice>}
      {answer.items.length === 0
        ? <EmptyState title={t("adminCapture.empty")} data-testid="admin-capture-empty" />
        : <Table caption={t("adminCapture.caption")} columns={columns} rows={answer.items} rowKey={(row) => row.machineId}
            cardTitle={machineLink} data-testid="admin-capture-table" />}
    </section>
  );
});
