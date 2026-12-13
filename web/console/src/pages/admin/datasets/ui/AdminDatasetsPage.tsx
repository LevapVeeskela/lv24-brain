import { useId, useState } from "react";
import { observer } from "mobx-react-lite";
import { useApi } from "@/shared/api";
import { useSession } from "@/entities/session";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { downloadPath, formatBytes, formatDateTime, formatNumber, formatRelativeTime, ownValue, usePageStore } from "@/shared/lib";
import {
  Badge, Button, ConfirmDialog, EmptyState, ErrorState, Field, Input, Loading, Notice, PageHeader, ReasonDialog, Select, Table,
  type BadgeTone, type TableColumn,
} from "@/shared/ui";
import {
  DATASET_CONSENTS, DATASET_FORMATS, DatasetsStore, isDatasetConsent, isDatasetFormat, isOpenJob, validPercent,
  type DatasetJob,
} from "../model/DatasetsStore";
import "./admin-datasets.css";

const ROOT = routeById("admin-datasets").testId;

const STATUS: Record<string, { key: MessageKey; tone: BadgeTone }> = {
  queued: { key: "adminDatasets.status.queued", tone: "neutral" },
  running: { key: "adminDatasets.status.running", tone: "info" },
  succeeded: { key: "adminDatasets.status.succeeded", tone: "success" },
  failed: { key: "adminDatasets.status.failed", tone: "danger" },
  cancelled: { key: "adminDatasets.status.cancelled", tone: "warning" },
};
const CONSENT_LABEL: Record<(typeof DATASET_CONSENTS)[number], MessageKey> = {
  none: "adminDatasets.consent.none", own: "adminDatasets.consent.own", org: "adminDatasets.consent.org",
};

/**
 * Route `admin-datasets` (S6 §8): the caller's dataset consent, new jobs,
 * and the jobs list with cancel, delete and download. A download uses the
 * server's single-use link as a plain browser download (no Blob in memory).
 */
export const AdminDatasetsPage = observer(function AdminDatasetsPage() {
  const api = useApi();
  const selfId = useSession().principal?.id ?? "";
  // Always own jobs first: every user's jobs is an audited read (dataset.list_all), made only from the control, never from the address.
  const store = usePageStore(() => new DatasetsStore(api, selfId), [selfId]);
  const { t } = useI18n();
  const showAll = (value: boolean) => void store.setAll(value);
  return (
    <div className="page admin-datasets-page" data-testid={ROOT}>
      <PageHeader title={t("adminDatasets.title")} description={t("adminDatasets.description")} />
      <ConsentCard store={store} />
      <NewJobForm store={store} />
      <section className="admin-datasets-jobs" aria-labelledby="admin-datasets-jobs-title">
        <div className="admin-datasets-jobs-head">
          <h2 id="admin-datasets-jobs-title">{t("adminDatasets.jobs")}</h2>
          <Select id="admin-datasets-owner" aria-label={t("adminDatasets.owner")} value={store.all ? "all" : "mine"} data-testid="admin-datasets-owner-select"
            onChange={(event) => showAll(event.target.value === "all")}>
            <option value="mine">{t("adminDatasets.owner.mine")}</option>
            <option value="all">{t("adminDatasets.owner.all")}</option>
          </Select>
          <Button type="button" variant="secondary" disabled={store.jobs.view === "loading"} data-testid="admin-datasets-refresh-btn"
            onClick={() => void store.jobs.reload()}>{t("adminDatasets.refresh")}</Button>
        </div>
        {store.all && <Notice variant="info" data-testid="admin-datasets-all-audited">{t("adminDatasets.allAudited")}</Notice>}
        <Jobs store={store} />
      </section>
    </div>
  );
});

const ConsentCard = observer(function ConsentCard({ store }: { store: DatasetsStore }) {
  const { t } = useI18n();
  const state = store.consent.value;
  const [draft, setDraft] = useState("");
  if (store.consent.view === "loading") return <Loading label={t("common.loading")} data-testid="admin-datasets-consent-loading" />;
  if (store.consent.view === "error" || !state) return <ErrorState error={store.consent.error} onRetry={() => void store.consent.load()} data-testid="admin-datasets-consent-error" />;
  const value = draft || state.consent;
  return (
    <section className="admin-datasets-card" aria-labelledby="admin-datasets-consent-title" data-testid="admin-datasets-consent">
      <h2 id="admin-datasets-consent-title">{t("adminDatasets.consent.title")}</h2>
      <p className="small muted">{t(state.requireUserConsent ? "adminDatasets.consent.required" : "adminDatasets.consent.notRequired")}</p>
      <div className="admin-datasets-inline">
        <Field id="admin-datasets-consent" label={t("adminDatasets.consent.mine")}>
          <Select id="admin-datasets-consent" value={value} disabled={store.consentSaving} data-testid="admin-datasets-consent-select"
            onChange={(event) => setDraft(event.target.value)}>
            {DATASET_CONSENTS.map((consent) => <option key={consent} value={consent}>{t(CONSENT_LABEL[consent])}</option>)}
          </Select>
        </Field>
        <Button type="button" variant="secondary" disabled={store.consentSaving || value === state.consent || !isDatasetConsent(value)}
          data-testid="admin-datasets-consent-save-btn"
          onClick={() => { if (isDatasetConsent(value)) void store.setConsent(value).then(() => setDraft("")); }}>{t("adminDatasets.consent.save")}</Button>
      </div>
      {store.consentError !== null && <ErrorState error={store.consentError} data-testid="admin-datasets-consent-save-error" />}
    </section>
  );
});

const NewJobForm = observer(function NewJobForm({ store }: { store: DatasetsStore }) {
  const { t } = useI18n();
  const id = useId();
  const { draft } = store;
  const recipes = store.recipes;
  const chosen = store.recipe(draft.recipe);
  const formats = chosen ? chosen.formats : DATASET_FORMATS;
  const allowed = recipes.value?.allowed;
  const percentError = validPercent(draft.validationPercent) ? undefined : t("adminDatasets.new.percentInvalid");
  return (
    <section className="admin-datasets-card" aria-labelledby="admin-datasets-new-title">
      <h2 id="admin-datasets-new-title">{t("adminDatasets.new.title")}</h2>
      <form className="admin-datasets-form" data-testid="admin-datasets-new-form" onSubmit={(event) => { event.preventDefault(); void store.create(); }}>
        <Field id={`${id}-scope`} label={t("adminDatasets.new.scope")}
          hint={draft.scope === "org" ? t("adminDatasets.new.orgHint") : t("adminDatasets.new.meHint")}>
          <Select id={`${id}-scope`} value={draft.scope} data-testid="admin-datasets-scope-select" aria-describedby={`${id}-scope-hint`}
            onChange={(event) => store.editDraft({ scope: event.target.value === "org" ? "org" : "me" })}>
            <option value="me" disabled={allowed !== undefined && !allowed.me}>{t("adminDatasets.new.scopeMe")}</option>
            <option value="org" disabled={allowed !== undefined && !allowed.org}>{t("adminDatasets.new.scopeOrg")}</option>
          </Select>
        </Field>
        <Field id={`${id}-recipe`} label={t("adminDatasets.new.recipe")} required
          hint={chosen?.summary || undefined}>
          <Select id={`${id}-recipe`} value={draft.recipe} required disabled={recipes.view !== "ready"} data-testid="admin-datasets-recipe-select"
            aria-describedby={chosen?.summary ? `${id}-recipe-hint` : undefined}
            onChange={(event) => store.editDraft({ recipe: event.target.value })}>
            <option value="">{recipes.view === "loading" ? t("common.loading") : t("adminDatasets.new.pickRecipe")}</option>
            {(recipes.value?.items ?? []).map((recipe) => <option key={recipe.name} value={recipe.name}>{recipe.name}</option>)}
          </Select>
        </Field>
        <Field id={`${id}-format`} label={t("adminDatasets.new.format")}>
          <Select id={`${id}-format`} value={draft.format} data-testid="admin-datasets-format-select"
            onChange={(event) => store.editDraft({ format: isDatasetFormat(event.target.value) ? event.target.value : "" })}>
            <option value="">{chosen?.defaultFormat ? t("adminDatasets.new.formatDefaultNamed", { format: chosen.defaultFormat }) : t("adminDatasets.new.formatDefault")}</option>
            {formats.map((format) => <option key={format} value={format}>{format}</option>)}
          </Select>
        </Field>
        <Field id={`${id}-percent`} label={t("adminDatasets.new.validation")} error={percentError}>
          <Input id={`${id}-percent`} type="number" min={0} max={100} step={1} value={String(draft.validationPercent)}
            data-testid="admin-datasets-validation-input" aria-invalid={percentError ? true : undefined}
            aria-describedby={percentError ? `${id}-percent-error` : undefined}
            onChange={(event) => store.editDraft({ validationPercent: event.target.value === "" ? -1 : Number(event.target.value) })} />
        </Field>
        <label className="admin-datasets-check">
          <input type="checkbox" checked={draft.dryRun} data-testid="admin-datasets-dry-run-checkbox"
            onChange={(event) => store.editDraft({ dryRun: event.target.checked })} />
          {t("adminDatasets.new.dryRun")}
        </label>
        <div className="admin-datasets-inline">
          <Button type="submit" variant="primary" disabled={!store.draftValid || store.creating} data-testid="admin-datasets-create-btn">
            {t("adminDatasets.new.create")}</Button>
        </div>
      </form>
      {store.noScopeAllowed && <Notice variant="info" data-testid="admin-datasets-no-scope">{t("adminDatasets.new.noScope")}</Notice>}
      {recipes.view === "error" && <ErrorState error={recipes.error} onRetry={() => void recipes.load()} data-testid="admin-datasets-recipes-error" />}
      {store.createError !== null && <ErrorState error={store.createError} data-testid="admin-datasets-create-error" />}
      <ReasonDialog open={store.reasonRequired} testId="admin-datasets-reason-dialog" busy={store.creating}
        onCancel={store.dismissReason} onConfirm={(reason) => void store.create(reason)} />
    </section>
  );
});

const Jobs = observer(function Jobs({ store }: { store: DatasetsStore }) {
  const { t, locale } = useI18n();
  const [deleting, setDeleting] = useState<DatasetJob | null>(null);
  const [cancelling, setCancelling] = useState<DatasetJob | null>(null);
  const { jobs } = store;
  if (jobs.view === "loading") return <Loading label={t("common.loading")} data-testid="admin-datasets-loading" />;
  if (jobs.view === "error") return <ErrorState error={jobs.error} onRetry={() => void jobs.load()} data-testid="admin-datasets-error" />;
  const rows = jobs.value ?? [];
  const title = (job: DatasetJob) => <span><code>{job.recipe || "—"}</code> <span className="muted small">{job.id}</span></span>;
  const columns: TableColumn<DatasetJob>[] = [
    { id: "recipe", header: t("adminDatasets.column.recipe"), cell: title, hideInCard: true },
    { id: "status", header: t("adminDatasets.column.status"), cell: (job) => {
      const meta = ownValue(STATUS, job.status);
      return (
        <span className="admin-datasets-status">
          <Badge tone={meta?.tone ?? "neutral"} data-testid="admin-datasets-row-status" data-status={job.status}>{meta ? t(meta.key) : job.status}</Badge>
          {job.dryRun && <Badge>{t("adminDatasets.dryRunBadge")}</Badge>}
          {job.errorCode && <code className="small">{job.errorCode}</code>}
        </span>
      );
    } },
    { id: "scope", header: t("adminDatasets.column.scope"), cell: (job) => t(job.scope === "org" ? "adminDatasets.new.scopeOrg" : "adminDatasets.new.scopeMe") },
    { id: "user", header: t("adminDatasets.column.user"), cell: (job) => <bdi>{store.userName(job.userId)}</bdi> },
    { id: "counts", header: t("adminDatasets.column.counts"), cell: (job) => (job.status === "succeeded"
      ? t("adminDatasets.counts", { examples: formatNumber(job.examples, locale), train: formatNumber(job.train, locale), validation: formatNumber(job.validation, locale), rejected: formatNumber(job.rejected, locale) })
      : <span className="muted">—</span>) },
    { id: "size", header: t("adminDatasets.column.size"), cell: (job) => (job.bytes > 0 ? formatBytes(job.bytes, locale) : <span className="muted">—</span>) },
    { id: "created", header: t("adminDatasets.column.created"), cell: (job) => (
      <time dateTime={job.createdAt} title={formatDateTime(job.createdAt, locale)}>{formatRelativeTime(job.createdAt, locale)}</time>
    ) },
    { id: "expires", header: t("adminDatasets.column.expires"), cell: (job) => (job.expiresAt ? formatDateTime(job.expiresAt, locale) : "—") },
  ];
  const actions = (job: DatasetJob) => {
    const busy = store.busyJob === job.id;
    return (
      <span className="admin-datasets-actions">
        {job.status === "succeeded" && !job.dryRun && store.ownJob(job) && (
          <Button type="button" variant="primary" disabled={busy} data-testid="admin-datasets-download-btn"
            onClick={() => void store.download(job, (path, name) => downloadPath(path, name))}>{t("adminDatasets.download")}</Button>
        )}
        {isOpenJob(job) && (
          <Button type="button" variant="secondary" disabled={busy} data-testid="admin-datasets-cancel-btn" onClick={() => setCancelling(job)}>
            {t("adminDatasets.cancel")}</Button>
        )}
        <Button type="button" variant="danger" disabled={busy} data-testid="admin-datasets-delete-btn" onClick={() => setDeleting(job)}>
          {t("adminDatasets.delete")}</Button>
      </span>
    );
  };
  return (
    <>
      <p className="small muted">{t("adminDatasets.downloadNote")}</p>
      {store.actionError !== null && <ErrorState error={store.actionError} data-testid="admin-datasets-action-error" />}
      {rows.length === 0
        ? <EmptyState title={t("adminDatasets.empty")} data-testid="admin-datasets-empty" />
        : <Table caption={t("adminDatasets.jobs")} columns={columns} rows={rows} rowKey={(job) => job.id} actions={actions} cardTitle={title}
            data-testid="admin-datasets-table" />}
      <ConfirmDialog open={cancelling !== null} title={t("adminDatasets.cancelTitle")} confirmLabel={t("adminDatasets.cancel")}
        cancelLabel={t("adminDatasets.keepRunning")} busy={store.busyJob !== ""} confirmTestId="admin-datasets-cancel-confirm-btn"
        data-testid="admin-datasets-cancel-dialog" onCancel={() => setCancelling(null)}
        onConfirm={() => { if (cancelling) void store.cancel(cancelling).then(() => setCancelling(null)); }}>
        <p>{cancelling ? t("adminDatasets.cancelBody", { recipe: cancelling.recipe || cancelling.id }) : ""}</p>
      </ConfirmDialog>
      <ConfirmDialog open={deleting !== null} danger title={t("adminDatasets.deleteTitle")} confirmLabel={t("adminDatasets.delete")}
        cancelLabel={t("common.cancel")} busy={store.busyJob !== ""} confirmTestId="admin-datasets-delete-confirm-btn"
        data-testid="admin-datasets-delete-dialog" onCancel={() => setDeleting(null)}
        onConfirm={() => { if (deleting) void store.remove(deleting).then(() => setDeleting(null)); }}>
        <p>{deleting ? t("adminDatasets.deleteBody", { recipe: deleting.recipe || deleting.id }) : ""}</p>
      </ConfirmDialog>
    </>
  );
});
