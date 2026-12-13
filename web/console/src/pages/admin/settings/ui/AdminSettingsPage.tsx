import { observer } from "mobx-react-lite";
import { useApi } from "@/shared/api";
import { useSession } from "@/entities/session";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatRelativeTime, ownValue, usePageStore } from "@/shared/lib";
import { Badge, Button, ConfirmDialog, ErrorState, Field, Input, Loading, Notice, PageHeader, Select } from "@/shared/ui";
import {
  SETTING_GROUPS, SettingsStore, groupOf, parseDraft, weakenedProtection, type ProtectionKey, type Setting, type SettingGroup, type SettingValue,
} from "../model/SettingsStore";
import "./admin-settings.css";

const ROOT = routeById("admin-settings").testId;

const GROUP_TITLE: Record<SettingGroup, MessageKey> = {
  visibility: "adminSettings.group.visibility", capture: "adminSettings.group.capture", reflection: "adminSettings.group.reflection",
  retention: "adminSettings.group.retention", datasets: "adminSettings.group.datasets", access: "adminSettings.group.access",
  other: "adminSettings.group.other",
};

/** Labels and help of the keys this console knows; another key shows its name and the server's description. */
const KEY_TEXT: Record<string, { label: MessageKey; help: MessageKey }> = {
  "visibility.sessions": { label: "adminSettings.key.visibilitySessions", help: "adminSettings.help.visibilitySessions" },
  "visibility.takeaways": { label: "adminSettings.key.visibilityTakeaways", help: "adminSettings.help.visibilityTakeaways" },
  "visibility.knowledge": { label: "adminSettings.key.visibilityKnowledge", help: "adminSettings.help.visibilityKnowledge" },
  "capture.level": { label: "adminSettings.key.captureLevel", help: "adminSettings.help.captureLevel" },
  "capture.enforce": { label: "adminSettings.key.captureEnforce", help: "adminSettings.help.captureEnforce" },
  "capture.transcript_upload": { label: "adminSettings.key.captureTranscript", help: "adminSettings.help.captureTranscript" },
  "reflection.mode": { label: "adminSettings.key.reflectionMode", help: "adminSettings.help.reflectionMode" },
  "reflection.worker": { label: "adminSettings.key.reflectionWorker", help: "adminSettings.help.reflectionWorker" },
  "retention.audit_days": { label: "adminSettings.key.retentionAudit", help: "adminSettings.help.retentionAudit" },
  "retention.revisions_days": { label: "adminSettings.key.retentionRevisions", help: "adminSettings.help.retentionRevisions" },
  "retention.session_events_days": { label: "adminSettings.key.retentionEvents", help: "adminSettings.help.retentionEvents" },
  "retention.transcripts_days": { label: "adminSettings.key.retentionTranscripts", help: "adminSettings.help.retentionTranscripts" },
  "datasets.enabled": { label: "adminSettings.key.datasetsEnabled", help: "adminSettings.help.datasetsEnabled" },
  "datasets.require_user_consent": { label: "adminSettings.key.datasetsConsent", help: "adminSettings.help.datasetsConsent" },
  "datasets.retention_days": { label: "adminSettings.key.datasetsRetention", help: "adminSettings.help.datasetsRetention" },
  "access.audit_admin_reads": { label: "adminSettings.key.auditAdminReads", help: "adminSettings.help.auditAdminReads" },
  "access.require_reason": { label: "adminSettings.key.requireReason", help: "adminSettings.help.requireReason" },
};

/** Labels of enum values the server sends; an unknown value is shown as sent. */
const VALUE_LABEL: Record<string, MessageKey> = {
  private: "adminSettings.value.private", project: "adminSettings.value.project", org: "adminSettings.value.org",
  off: "adminSettings.value.off", metadata: "adminSettings.value.metadata", prompts: "adminSettings.value.prompts",
  excerpt: "adminSettings.value.excerpt", full: "adminSettings.value.full", agent: "adminSettings.value.agent",
  worker: "adminSettings.value.worker", both: "adminSettings.value.both",
};

const PROTECTION_WARNING: Record<ProtectionKey, MessageKey> = {
  "access.audit_admin_reads": "adminSettings.warn.auditAdminReads",
  "access.require_reason": "adminSettings.warn.requireReason",
  "capture.enforce": "adminSettings.warn.captureEnforce",
  "datasets.require_user_consent": "adminSettings.warn.datasetsConsent",
  "retention.audit_days": "adminSettings.warn.retentionAudit",
};

const testIdOf = (key: string) => `admin-settings-${key.replace(/[^a-z0-9]+/gi, "-")}`;

function useValueText() {
  const { t } = useI18n();
  return (value: SettingValue | null, type: Setting["type"]): string => {
    if (value === null) return t("adminSettings.value.default");
    if (type === "bool") return t(value === true ? "adminSettings.value.on" : "adminSettings.value.offBool");
    if (type === "int") return t("adminSettings.value.days", { count: Number(value) });
    const key = typeof value === "string" ? ownValue(VALUE_LABEL, value) : undefined;
    return key ? t(key) : String(value);
  };
}

/**
 * Route `admin-settings`: the typed server settings grouped as in S5 §5.3.
 * A change is confirmed with its old and new value and audited by the
 * server (`settings.changed`). Without settings.manage the page is read-only.
 */
export const AdminSettingsPage = observer(function AdminSettingsPage() {
  const api = useApi();
  const canWrite = useSession().principal?.capabilities.includes("settings.manage") ?? false;
  const store = usePageStore(() => new SettingsStore(api, canWrite), [canWrite]);
  const { t } = useI18n();
  const items = store.list.value ?? [];
  const groups = [...SETTING_GROUPS, "other" as const]
    .map((group) => ({ group, items: items.filter((item) => groupOf(item.key) === group) }))
    .filter((entry) => entry.items.length > 0);
  return (
    <div className="page admin-settings-page" data-testid={ROOT}>
      <PageHeader title={t("adminSettings.title")} description={t("adminSettings.description")} />
      {!canWrite && <Notice variant="info" data-testid="admin-settings-read-only">{t("adminSettings.readOnly")}</Notice>}
      <p className="sr-only" role="status" data-testid="admin-settings-saved">{store.savedKey ? t("adminSettings.saved", { key: store.savedKey }) : ""}</p>
      {store.list.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-settings-loading" />}
      {store.list.view === "error" && <ErrorState error={store.list.error} onRetry={() => void store.list.load()} data-testid="admin-settings-error" />}
      {store.list.view === "ready" && groups.map(({ group, items: rows }) => (
        <section key={group} className="admin-settings-group" aria-labelledby={`admin-settings-group-${group}`} data-testid={`admin-settings-group-${group}`}>
          <h2 id={`admin-settings-group-${group}`}>{t(GROUP_TITLE[group])}</h2>
          <ul className="admin-settings-list">
            {rows.map((setting) => <SettingRow key={setting.key} store={store} setting={setting} />)}
          </ul>
        </section>
      ))}
      <ChangeDialog store={store} />
    </div>
  );
});

const SettingRow = observer(function SettingRow({ store, setting }: { store: SettingsStore; setting: Setting }) {
  const { t, locale } = useI18n();
  const valueText = useValueText();
  const text = ownValue(KEY_TEXT, setting.key);
  const id = testIdOf(setting.key);
  const draft = store.draft(setting);
  const parsed = parseDraft(setting, draft);
  const problem = "problem" in parsed
    ? parsed.problem === "range" ? t("adminSettings.range", { min: setting.min ?? "—", max: setting.max ?? "—" }) : t("adminSettings.invalid")
    : undefined;
  const hint = (
    <>
      {text ? t(text.help) : setting.description} <code className="small">{setting.key}</code>{" "}
      {t("adminSettings.defaultIs", { value: valueText(setting.default, setting.type) })}
      {setting.type === "int" && setting.min !== null && setting.max !== null && <> {t("adminSettings.range", { min: setting.min, max: setting.max })}</>}
    </>
  );
  const disabled = !store.canWrite || store.saving;
  return (
    <li className="admin-settings-row" data-testid={`${id}-row`}>
      <Field id={id} label={text ? t(text.label) : setting.key} hint={hint} error={problem}>
        {setting.type === "enum" ? (
          <Select id={id} value={draft} disabled={disabled} data-testid={`${id}-select`} aria-describedby={`${id}-hint`}
            onChange={(event) => store.edit(setting.key, event.target.value)}>
            {setting.allowed.map((value) => <option key={value} value={value}>{valueText(value, "enum")}</option>)}
          </Select>
        ) : setting.type === "bool" ? (
          <Select id={id} value={draft} disabled={disabled} data-testid={`${id}-select`} aria-describedby={`${id}-hint`}
            onChange={(event) => store.edit(setting.key, event.target.value)}>
            <option value="true">{valueText(true, "bool")}</option>
            <option value="false">{valueText(false, "bool")}</option>
          </Select>
        ) : (
          <Input id={id} type="number" inputMode="numeric" value={draft} disabled={disabled} min={setting.min ?? undefined} max={setting.max ?? undefined}
            step={1} data-testid={`${id}-input`} aria-invalid={problem ? true : undefined}
            aria-describedby={problem ? `${id}-hint ${id}-error` : `${id}-hint`}
            onChange={(event) => store.edit(setting.key, event.target.value)} />
        )}
      </Field>
      <div className="admin-settings-meta small muted">
        {setting.set
          ? <Badge tone="info">{t("adminSettings.setBadge")}</Badge>
          : <Badge>{t("adminSettings.defaultBadge")}</Badge>}
        {setting.set && setting.updatedAt && (
          <span data-testid={`${id}-updated`}>
            {t("adminSettings.changedBy", { name: store.userName(setting.updatedBy) || "—" })}{" "}
            <time dateTime={setting.updatedAt} title={formatDateTime(setting.updatedAt, locale)}>{formatRelativeTime(setting.updatedAt, locale)}</time>
          </span>
        )}
      </div>
      {store.canWrite && (
        <div className="admin-settings-actions">
          <Button type="button" variant="primary" disabled={!store.changed(setting) || store.saving} data-testid={`${id}-save-btn`}
            onClick={() => store.propose(setting.key)}>{t("adminSettings.save")}</Button>
          {setting.set && (
            <Button type="button" variant="secondary" disabled={store.saving} data-testid={`${id}-reset-btn`}
              onClick={() => store.proposeReset(setting.key)}>{t("adminSettings.reset")}</Button>
          )}
        </div>
      )}
    </li>
  );
});

const ChangeDialog = observer(function ChangeDialog({ store }: { store: SettingsStore }) {
  const { t } = useI18n();
  const valueText = useValueText();
  const pending = store.pending;
  const setting = pending ? store.setting(pending.key) : undefined;
  const type = setting?.type ?? "enum";
  const text = pending ? ownValue(KEY_TEXT, pending.key) : undefined;
  const label = text ? t(text.label) : pending?.key ?? "";
  return (
    <ConfirmDialog open={pending !== null} title={t("adminSettings.confirm.title", { name: label })}
      confirmLabel={pending?.changedMeanwhile ? t("adminSettings.confirm.overwrite") : t("adminSettings.confirm.apply")}
      cancelLabel={t("common.cancel")} busy={store.saving} onConfirm={() => void store.confirm()} onCancel={store.cancel}
      confirmTestId="admin-settings-confirm-btn" cancelTestId="admin-settings-cancel-btn" data-testid="admin-settings-confirm-dialog">
      {pending && (
        <>
          {setting && (() => {
            const weakened = weakenedProtection(setting, pending.to);
            return weakened && (
              <Notice variant="warning" data-testid="admin-settings-protection-warning">{t(PROTECTION_WARNING[weakened])}</Notice>
            );
          })()}
          {pending.changedMeanwhile && (
            <Notice variant="warning" data-testid="admin-settings-changed-meanwhile">
              <p>{t("adminSettings.confirm.changedMeanwhile", { name: store.userName(pending.changedMeanwhile.updatedBy) || "—" })}</p>
              <Button type="button" variant="secondary" disabled={store.saving} data-testid="admin-settings-conflict-reload-btn"
                onClick={store.reloadConflict}>{t("adminSettings.confirm.reload")}</Button>
            </Notice>
          )}
          <dl className="admin-settings-diff">
            <div><dt>{pending.changedMeanwhile ? t("adminSettings.confirm.serverNow") : t("adminSettings.confirm.from")}</dt><dd data-testid="admin-settings-confirm-from">{valueText(pending.from, type)}</dd></div>
            <div><dt>{pending.changedMeanwhile ? t("adminSettings.confirm.yours") : t("adminSettings.confirm.to")}</dt><dd data-testid="admin-settings-confirm-to">
              {pending.to === null && setting ? t("adminSettings.confirm.toDefault", { value: valueText(setting.default, type) }) : valueText(pending.to, type)}
            </dd></div>
          </dl>
          <p className="small muted">{t("adminSettings.confirm.audited")}</p>
          {store.saveError !== null && <ErrorState error={store.saveError} data-testid="admin-settings-save-error" />}
        </>
      )}
    </ConfirmDialog>
  );
});
