import { useId, useState } from "react";
import { observer } from "mobx-react-lite";
import { ApiError, useApi } from "@/shared/api";
import { useSession } from "@/entities/session";
import { UserSelect } from "@/entities/user";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { dayStartInstant, downloadPath, formatBytes, formatDateTime, formatNumber, ownValue, usePageStore } from "@/shared/lib";
import {
  Button, ConfirmDialog, ErrorState, Field, Input, KeyValue, Notice, PageHeader, ReasonDialog, Select, Table, type TableColumn,
} from "@/shared/ui";
import {
  ExchangeStore, IMPORT_VISIBILITIES, MAX_IMPORT_BYTES, type ImportCounts, type ImportItem, type ImportSummary, type ImportVisibility,
} from "../model/ExchangeStore";
import "./admin-exchange.css";

const ROOT = routeById("admin-exchange").testId;

const VISIBILITY_LABEL: Record<ImportVisibility, MessageKey> = {
  private: "adminExchange.visibility.private", project: "adminExchange.visibility.project", org: "adminExchange.visibility.org",
};
type NotableItem = ImportItem & { key: string };

/** Mint refusals the page words itself; others show the server's error. */
const EXPORT_REFUSAL: Record<string, MessageKey> = {
  export_too_large: "adminExchange.export.tooLarge",
  audit_unavailable: "adminExchange.export.auditUnavailable",
};
const exportRefusal = (error: unknown): MessageKey | undefined =>
  error instanceof ApiError ? ownValue(EXPORT_REFUSAL, error.code) : undefined;
const startDownload = (path: string, name: string) => downloadPath(path, name);

const ACTION_LABEL: Record<string, MessageKey> = {
  create: "adminExchange.action.create", unchanged: "adminExchange.action.unchanged",
  conflict: "adminExchange.action.conflict", refused: "adminExchange.action.refused",
};

/**
 * Route `admin-exchange`: LvEF export (prepared in the browser, then saved)
 * and import (dry run, explicit confirmation, result report).
 */
export const AdminExchangePage = observer(function AdminExchangePage() {
  const api = useApi();
  const capabilities = useSession().principal?.capabilities ?? [];
  const store = usePageStore(() => new ExchangeStore(api, dayStartInstant), []);
  const { t } = useI18n();
  return (
    <div className="page admin-exchange-page" data-testid={ROOT}>
      <PageHeader title={t("adminExchange.title")} description={t("adminExchange.description")} />
      <ExportSection store={store} />
      {capabilities.includes("exchange.import")
        ? <ImportSection store={store} />
        : <Notice variant="info" data-testid="admin-exchange-import-forbidden">{t("adminExchange.import.forbidden")}</Notice>}
    </div>
  );
});

const ExportSection = observer(function ExportSection({ store }: { store: ExchangeStore }) {
  const { t, locale } = useI18n();
  const id = useId();
  const { users } = store;
  const options = store.exportOptions;
  const problem = store.exportProblem;
  const state = store.exportState;
  const pickScope = (value: string) => {
    if (value !== "me" && value !== "org" && value !== "user") return;
    if (value === "user" && users.status === "idle") void users.load();
    store.editExport({ scope: value });
  };
  return (
    <section className="admin-exchange-card" aria-labelledby="admin-exchange-export-title" data-testid="admin-exchange-export">
      <h2 id="admin-exchange-export-title">{t("adminExchange.export.title")}</h2>
      <p className="small muted">{t("adminExchange.export.about")}</p>
      <form className="admin-exchange-form" onSubmit={(event) => { event.preventDefault(); void store.runExport(startDownload); }}>
        <Field id={`${id}-scope`} label={t("adminExchange.export.scope")}>
          <Select id={`${id}-scope`} value={options.scope} data-testid="admin-exchange-scope-select" onChange={(event) => pickScope(event.target.value)}>
            <option value="me">{t("adminExchange.export.scopeMe")}</option>
            <option value="org">{t("adminExchange.export.scopeOrg")}</option>
            <option value="user">{t("adminExchange.export.scopeUser")}</option>
          </Select>
        </Field>
        {options.scope === "user" && (
          <Field id={`${id}-user`} label={t("adminExchange.export.user")} error={problem === "user" && options.userId ? t("adminExchange.export.userInvalid") : undefined}>
            <UserSelect id={`${id}-user`} users={users.value ?? []} value={options.userId} emptyLabel={t("adminExchange.export.pickUser")}
              disabled={users.view === "loading"} data-testid="admin-exchange-user-select" onChange={(userId) => store.editExport({ userId })} />
          </Field>
        )}
        <Field id={`${id}-project`} label={t("adminExchange.export.project")} hint={t("adminExchange.export.projectHint")}
          error={problem === "project" ? t("adminExchange.export.projectInvalid") : undefined}>
          <Input id={`${id}-project`} value={options.project} spellCheck={false} autoComplete="off" data-testid="admin-exchange-project-input"
            aria-describedby={`${id}-project-hint`} onChange={(event) => store.editExport({ project: event.target.value.trim() })} />
        </Field>
        <Field id={`${id}-since`} label={t("adminExchange.export.since")}>
          <Input id={`${id}-since`} type="date" value={options.since} data-testid="admin-exchange-since-input"
            onChange={(event) => store.editExport({ since: event.target.value })} />
        </Field>
        <label className="admin-exchange-check">
          <input type="checkbox" checked={options.includeSessions} data-testid="admin-exchange-sessions-checkbox"
            onChange={(event) => store.editExport({ includeSessions: event.target.checked })} />
          {t("adminExchange.export.includeSessions")}
        </label>
        <div className="admin-exchange-actions">
          <Button type="submit" variant="primary" disabled={problem !== null || store.busy} data-testid="admin-exchange-export-btn">
            {state.kind === "running" ? t("adminExchange.export.running") : state.kind === "done" ? t("adminExchange.export.again") : t("adminExchange.export.run")}</Button>
        </div>
      </form>
      {users.view === "error" && options.scope === "user" && <ErrorState error={users.error} onRetry={() => void users.load()} data-testid="admin-exchange-users-error" />}
      <p className="small muted" role="status" data-testid="admin-exchange-export-status">
        {state.kind === "running" ? t("adminExchange.export.preparing")
          : state.kind === "done" ? t("adminExchange.export.done", { name: state.name, until: formatDateTime(state.expiresAt, locale) }) : ""}
      </p>
      <p className="small muted" data-testid="admin-exchange-export-link-note">{t("adminExchange.export.linkNote", { limit: formatBytes(MAX_IMPORT_BYTES, locale) })}</p>
      {state.kind === "error" && (() => {
        const refusal = exportRefusal(state.error);
        return refusal
          ? <Notice variant="error" data-testid="admin-exchange-export-error" data-code={state.error instanceof ApiError ? state.error.code : undefined}>{t(refusal)}</Notice>
          : <ErrorState error={state.error} data-testid="admin-exchange-export-error" />;
      })()}
      <ReasonDialog open={store.exportReasonRequired} testId="admin-exchange-reason-dialog" busy={state.kind === "running"}
        onCancel={store.dismissExportReason} onConfirm={(reason) => void store.runExport(startDownload, reason)} />
    </section>
  );
});

function Counts({ counts }: { counts: ImportCounts }) {
  const { t, locale } = useI18n();
  return (
    <span>{t("adminExchange.counts", {
      created: formatNumber(counts.created, locale), unchanged: formatNumber(counts.unchanged, locale),
      conflicts: formatNumber(counts.conflicts, locale), refused: formatNumber(counts.refused, locale),
    })}</span>
  );
}

const Summary = observer(function Summary({ summary, testId }: { summary: ImportSummary; testId: string }) {
  const { t, locale } = useI18n();
  const columns: TableColumn<NotableItem>[] = [
    { id: "kind", header: t("adminExchange.item.kind"), cell: (item) => <code>{item.kind}</code> },
    { id: "id", header: t("adminExchange.item.id"), cell: (item) => <code className="admin-exchange-id">{item.id}</code> },
    { id: "project", header: t("adminExchange.item.project"), cell: (item) => <code>{item.projectId || "—"}</code> },
    { id: "action", header: t("adminExchange.item.action"), cell: (item) => {
      const key = ownValue(ACTION_LABEL, item.action);
      return <span data-testid={`${testId}-item-action`}>{key ? t(key) : item.action}</span>;
    } },
    { id: "reason", header: t("adminExchange.item.reason"), cell: (item) => (item.reason ? <code>{item.reason}</code> : "—") },
  ];
  // An archive may repeat an id, so the row key is the line's position.
  const notable: NotableItem[] = summary.items
    .map((item, index) => ({ ...item, key: String(index) }))
    .filter((item) => item.action !== "create" && item.action !== "unchanged");
  return (
    <div className="admin-exchange-summary" data-testid={testId}>
      <KeyValue items={[
        { label: t("adminExchange.summary.totals"), value: <Counts counts={summary.totals} />, testId: `${testId}-totals` },
        { label: t("adminExchange.summary.projects"), value: t("adminExchange.summary.projectCounts", {
          created: formatNumber(summary.projects.created, locale), existing: formatNumber(summary.projects.existing, locale), refused: formatNumber(summary.projects.refused, locale),
        }) },
        ...summary.kinds.map(([kind, counts]) => ({ label: kind, value: <Counts counts={counts} /> })),
      ]} />
      {summary.droppedFields.length > 0 && (
        <Notice variant="info" data-testid={`${testId}-dropped`}>
          {t("adminExchange.summary.dropped")}{" "}
          {summary.droppedFields.map(([kind, fields]) => `${kind}: ${fields.join(", ")}`).join("; ")}
        </Notice>
      )}
      {notable.length > 0 && (
        <Table caption={t("adminExchange.summary.notable")} columns={columns} rows={notable} rowKey={(item) => item.key}
          cardTitle={(item) => <code>{item.kind} {item.id}</code>} data-testid={`${testId}-items`} />
      )}
      {summary.itemsTruncated && <p className="small muted">{t("adminExchange.summary.truncated")}</p>}
    </div>
  );
});

const ImportSection = observer(function ImportSection({ store }: { store: ExchangeStore }) {
  const { t, locale } = useI18n();
  const id = useId();
  const [confirming, setConfirming] = useState(false);
  const state = store.importState;
  const options = store.importOptions;
  const file = store.file;
  const plan = state.kind === "planned" || state.kind === "writing" ? state.plan : null;
  const source = state.kind === "planned" || state.kind === "writing" ? state.source : null;
  const willWrite = plan ? plan.totals.created : 0;
  return (
    <section className="admin-exchange-card" aria-labelledby="admin-exchange-import-title" data-testid="admin-exchange-import">
      <h2 id="admin-exchange-import-title">{t("adminExchange.import.title")}</h2>
      <p className="small muted">{t("adminExchange.import.about", { limit: formatBytes(MAX_IMPORT_BYTES, locale) })}</p>
      <Notice variant="info" data-testid="admin-exchange-unreviewed">{t("adminExchange.import.unreviewed")}</Notice>
      <form className="admin-exchange-form" onSubmit={(event) => { event.preventDefault(); void store.plan(); }}>
        <Field id={`${id}-file`} label={t("adminExchange.import.file")}
          error={store.fileTooLarge ? t("adminExchange.import.tooLarge", { limit: formatBytes(MAX_IMPORT_BYTES, locale) }) : undefined}>
          <input id={`${id}-file`} type="file" accept=".zip,application/zip" className="input" data-testid="admin-exchange-file-input" disabled={store.busy}
            aria-invalid={store.fileTooLarge ? true : undefined} aria-describedby={store.fileTooLarge ? `${id}-file-error` : undefined}
            onChange={(event) => store.chooseFile(event.target.files?.[0] ?? null)} />
        </Field>
        <Field id={`${id}-visibility`} label={t("adminExchange.import.visibility")} hint={t("adminExchange.import.visibilityHint")}>
          <Select id={`${id}-visibility`} value={options.visibility} disabled={store.busy} data-testid="admin-exchange-visibility-select" aria-describedby={`${id}-visibility-hint`}
            onChange={(event) => { const value = IMPORT_VISIBILITIES.find((item) => item === event.target.value); if (value) store.editImport({ visibility: value }); }}>
            {IMPORT_VISIBILITIES.map((value) => <option key={value} value={value}>{t(VISIBILITY_LABEL[value])}</option>)}
          </Select>
        </Field>
        <label className="admin-exchange-check">
          <input type="checkbox" checked={options.createProjects} disabled={store.busy} data-testid="admin-exchange-create-projects-checkbox"
            onChange={(event) => store.editImport({ createProjects: event.target.checked })} />
          {t("adminExchange.import.createProjects")}
        </label>
        <div className="admin-exchange-actions">
          <Button type="submit" variant="secondary" disabled={!file || store.fileTooLarge || store.busy} data-testid="admin-exchange-plan-btn">
            {state.kind === "planning" ? t("adminExchange.import.planning") : t("adminExchange.import.plan")}</Button>
        </div>
      </form>
      <p className="sr-only" role="status" data-testid="admin-exchange-import-status">
        {state.kind === "planned" ? t("adminExchange.import.planReady") : state.kind === "written" ? t("adminExchange.import.writtenTitle") : ""}
      </p>
      {state.kind === "error" && <ErrorState error={state.error} data-testid="admin-exchange-import-error" />}
      {((state.kind === "planning" && state.replanning) || (state.kind === "planned" && state.changedSincePreview)) && (
        <Notice variant="warning" data-testid="admin-exchange-plan-changed">
          {state.kind === "planning" ? t("adminExchange.import.replanning") : t("adminExchange.import.replanned")}
        </Notice>
      )}
      {state.kind === "planned" && !store.writable && (
        <Notice variant="error" data-testid="admin-exchange-no-plan-hash">{t("adminExchange.import.noPlanHash")}</Notice>
      )}
      {plan && (
        <section aria-labelledby="admin-exchange-plan-title" className="admin-exchange-result">
          <h3 id="admin-exchange-plan-title">{t("adminExchange.import.planTitle")}</h3>
          <Summary summary={plan} testId="admin-exchange-plan" />
          <div className="admin-exchange-actions">
            <Button type="button" variant="primary" disabled={willWrite === 0 || store.busy || !store.writable} data-testid="admin-exchange-write-btn"
              onClick={() => setConfirming(true)}>{t("adminExchange.import.write")}</Button>
            <Button type="button" variant="ghost" disabled={store.busy} onClick={store.resetImport}>{t("common.cancel")}</Button>
          </div>
          {willWrite === 0 && <p className="small muted" data-testid="admin-exchange-nothing">{t("adminExchange.import.nothing")}</p>}
        </section>
      )}
      {state.kind === "written" && (
        <section aria-labelledby="admin-exchange-written-title" className="admin-exchange-result">
          <h3 id="admin-exchange-written-title">{t("adminExchange.import.writtenTitle")}</h3>
          {state.result.planChanged && (
            <Notice variant="warning" data-testid="admin-exchange-applied-differs">{t("adminExchange.import.appliedDiffers")}</Notice>
          )}
          <Summary summary={state.result} testId="admin-exchange-result" />
        </section>
      )}
      {state.kind === "incomplete" && (
        <section className="admin-exchange-result" data-testid="admin-exchange-incomplete">
          <ErrorState error={state.error} />
          <p>{t("adminExchange.import.incomplete")}</p>
          {state.result && <Summary summary={state.result} testId="admin-exchange-partial" />}
        </section>
      )}
      {/* Open while asking and while writing; a plan made again after a refused write (plan_changed) needs a new click on Import. */}
      <ConfirmDialog open={(confirming && state.kind === "planned") || state.kind === "writing"} title={t("adminExchange.confirm.title")}
        confirmLabel={t("adminExchange.import.write")}
        cancelLabel={t("common.cancel")} busy={state.kind === "writing"} confirmTestId="admin-exchange-confirm-btn" data-testid="admin-exchange-confirm-dialog"
        onCancel={() => setConfirming(false)} onConfirm={() => { setConfirming(false); void store.write(); }}>
        {/* The file and options the plan was computed for, never the field's current value. */}
        <p data-testid="admin-exchange-confirm-body" data-file-size={source?.size}>{t("adminExchange.confirm.body", {
          count: willWrite, file: source ? `${source.name} (${formatBytes(source.size, locale)})` : "",
          visibility: source ? t(VISIBILITY_LABEL[source.options.visibility]) : "",
        })}</p>
        {source?.options.createProjects && plan && plan.projects.created > 0 && (
          <p>{t("adminExchange.confirm.projects", { count: plan.projects.created })}</p>
        )}
        <p data-testid="admin-exchange-confirm-snapshot">{t("adminExchange.confirm.snapshot")}</p>
        <p className="small muted">{t("adminExchange.confirm.unreviewed")}</p>
      </ConfirmDialog>
    </section>
  );
});
