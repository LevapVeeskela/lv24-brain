import { observer } from "mobx-react-lite";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, usePageStore } from "@/shared/lib";
import { Badge, Button, ErrorState, KeyValue, Loading, Notice, PageHeader, type KeyValueItem } from "@/shared/ui";
import { HealthStore } from "../model/HealthStore";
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
      <Notice variant="info" data-testid="admin-health-not-reported">{t("adminHealth.notReported")}</Notice>
    </div>
  );
});
