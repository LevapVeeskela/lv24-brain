import { observer } from "mobx-react-lite";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatDuration, formatNumber, formatRelativeTime, usePageStore } from "@/shared/lib";
import { Badge, Button, ErrorState, KeyValue, Loading, Notice, PageHeader, type KeyValueItem } from "@/shared/ui";
import { HealthStore, type RetentionStatus, type TableCount, type TableCounts } from "../model/HealthStore";
import "./admin-health.css";

const ROOT = routeById("admin-health").testId;

/** Route `admin-health`: build, readiness and schema of the server, read once and on "Refresh" (no polling). */
export const AdminHealthPage = observer(function AdminHealthPage() {
  const api = useApi();
  const store = usePageStore(() => new HealthStore(api), []);
  const { t, locale } = useI18n();
  const { server, readiness } = store;
  const loading = store.status === "loading";
  const items: KeyValueItem[] = server ? [
    { label: t("adminHealth.version"), value: <code>{server.version || "—"}</code>, testId: "admin-health-version" },
    { label: t("adminHealth.commit"), value: <code>{server.commit || "—"}</code> },
    { label: t("adminHealth.built"), value: server.date || "—" },
    { label: t("adminHealth.go"), value: <code>{server.go || "—"}</code> },
    { label: t("adminHealth.database"), value: server.ready
      ? <Badge tone="success" data-testid="admin-health-database">{t("adminHealth.answers")}</Badge>
      : <Badge tone="danger" data-testid="admin-health-database">{t("adminHealth.notAnswering")}</Badge> },
    { label: t("adminHealth.schema"), testId: "admin-health-schema", value: server.schemaVersion > 0
      ? t("adminHealth.schemaValue", { version: server.schemaVersion, supported: server.supportedSchemaVersion || "—" })
      : <span className="muted">{t("adminHealth.schemaUnknown")}</span> },
    { label: t("adminHealth.ready"), testId: "admin-health-ready", value: readiness === null ? "—"
      : readiness.ready === true ? <Badge tone="success">{t("adminHealth.readyYes")}</Badge>
      : readiness.ready === false ? <span><Badge tone="danger">{t("adminHealth.readyNo")}</Badge> {readiness.reason}</span>
      : <span className="muted">{t("adminHealth.readyUnknown")}</span> },
  ] : [];
  return (
    <div className="page admin-health-page" data-testid={ROOT}>
      <PageHeader title={t("adminHealth.title")} description={t("adminHealth.description")}
        actions={<Button type="button" variant="secondary" disabled={loading} data-testid="admin-health-refresh-btn"
          onClick={() => void store.load()}>{t("adminHealth.refresh")}</Button>} />
      {store.status === "error" && <ErrorState error={store.error} onRetry={() => void store.load()} data-testid="admin-health-error" />}
      {loading && !server && <Loading label={t("common.loading")} data-testid="admin-health-loading" />}
      {server && (
        <section className="admin-health-card" aria-busy={loading} data-testid="admin-health-status">
          <KeyValue items={items} />
          <p className="small muted" role="status">{store.checkedAt ? t("adminHealth.checkedAt", { at: formatDateTime(store.checkedAt, locale) }) : ""}</p>
          {store.schemaMismatch && <Notice variant="warning" data-testid="admin-health-schema-mismatch">{t("adminHealth.schemaMismatch")}</Notice>}
        </section>
      )}
      {server && <RetentionCard retention={server.retention} />}
      {server && <CountsCard counts={server.counts} />}
    </div>
  );
});

function RetentionCard({ retention }: { retention: RetentionStatus | null }) {
  const { t, locale } = useI18n();
  const run = retention?.lastRun ?? null;
  return (
    <section className="admin-health-card" aria-labelledby="admin-health-retention-title" data-testid="admin-health-retention"
      data-state={!retention ? "absent" : !run ? "never" : run.outcome}>
      <h2 id="admin-health-retention-title" className="admin-health-heading">{t("adminHealth.retention.title")}</h2>
      {!retention && <p className="muted" data-testid="admin-health-retention-absent">{t("adminHealth.retention.absent")}</p>}
      {retention && (
        <>
          <p data-testid="admin-health-retention-schedule">
            {retention.enabled
              ? t("adminHealth.retention.enabled", { every: formatDuration(retention.intervalSeconds * 1000, locale) })
              : t("adminHealth.retention.disabled")}
            {retention.nextRunAt && <> {t("adminHealth.retention.next", { at: formatDateTime(retention.nextRunAt, locale) })}</>}
          </p>
          {!run && <p className="muted" data-testid="admin-health-retention-never">{t("adminHealth.retention.never")}</p>}
          {run && (
            <>
              <p data-testid="admin-health-retention-last">
                {run.outcome === "completed"
                  ? <Badge tone="success">{t("adminHealth.retention.ok")}</Badge>
                  : <Badge tone="danger">{t("adminHealth.retention.failed")}</Badge>}{" "}
                {t("adminHealth.retention.finished", { ago: formatRelativeTime(run.finishedAt, locale) })}{" "}
                <time dateTime={run.finishedAt} className="muted small">({formatDateTime(run.finishedAt, locale)})</time>
              </p>
              {run.outcome === "failed" && (
                <Notice variant="error" data-testid="admin-health-retention-error">
                  {run.error || t("adminHealth.retention.noMessage")}
                </Notice>
              )}
              <KeyValue items={run.removed.map(([table, removed]) => ({
                label: table, value: formatNumber(removed, locale), testId: `admin-health-retention-removed-${table}`,
              }))} />
              <p className="small muted">{run.outcome === "failed" ? t("adminHealth.retention.removedBeforeError") : t("adminHealth.retention.removed")}</p>
            </>
          )}
        </>
      )}
    </section>
  );
}

function CountsCard({ counts }: { counts: TableCounts | null }) {
  const { t, locale } = useI18n();
  const rows = (table: TableCount) => (table.atLeast ? `${formatNumber(table.rows, locale)}+` : formatNumber(table.rows, locale));
  const ageText = (seconds: number) => (seconds < 1
    ? t("adminHealth.counts.ageNow")
    : t("adminHealth.counts.ageAgo", { age: formatDuration(seconds * 1000, locale) }));
  return (
    <section className="admin-health-card" aria-labelledby="admin-health-counts-title" data-testid="admin-health-counts">
      <h2 id="admin-health-counts-title" className="admin-health-heading">{t("adminHealth.counts.title")}</h2>
      {!counts
        ? <p className="muted" data-testid="admin-health-counts-absent">{t("adminHealth.counts.absent")}</p>
        : (
          <>
            <p className="small muted" data-testid="admin-health-counts-age">
              {ageText(counts.ageSeconds)}{" "}
              <time dateTime={counts.countedAt}>({formatDateTime(counts.countedAt, locale)})</time>
            </p>
            <KeyValue items={counts.tables.map((table) => ({
              label: table.table, testId: `admin-health-count-${table.table}`,
              value: table.unknown
                ? <span className="muted">{t("adminHealth.counts.unknown")}</span>
                : table.stale
                  ? (
                    <span className="admin-health-stale" data-stale="true">
                      {rows(table)} <Badge tone="warning">{t("adminHealth.counts.earlier")}</Badge>{" "}
                      <span className="small muted">{ageText(table.ageSeconds)}</span>
                    </span>
                  )
                  : rows(table),
            }))} />
            <p className="small muted">{t("adminHealth.counts.capped", { limit: formatNumber(counts.limit, locale) })}</p>
          </>
        )}
    </section>
  );
}
