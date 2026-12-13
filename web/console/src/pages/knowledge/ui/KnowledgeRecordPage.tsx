import { useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatList, ownValue, safeExternalHref, usePageStore } from "@/shared/lib";
import {
  Badge, Button, Card, ConfirmDialog, ErrorState, Field, KeyValue, Loading, MarkdownBody, Notice, PageHeader, ReasonDialog, Select,
  type BadgeTone, type KeyValueItem,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import {
  KindBadge, RecordLink, VISIBILITY_META, VisibilityBadge, canShare, givableVisibilities, isAuditedRead, isOwnRecord, isRecordKind,
  isVisibility, narrows, recordReview, toRecordRef, type KnowledgeRecord, type RecordRelation, type RecordViewer, type Visibility,
} from "@/entities/record";
import { RecordStore } from "../model/RecordStore";
import { INVALID_ADDRESS } from "../model/address";
import "./knowledge.css";

const ROOT = routeById("knowledge-record").testId;

export const KnowledgeRecordPage = observer(function KnowledgeRecordPage() {
  const api = useApi();
  const { kind = "", id = "" } = useParams();
  const { t } = useI18n();
  const ref = toRecordRef(kind, id);
  if (!ref) {
    return (
      <div className="page knowledge-record-page" data-testid={ROOT}>
        <PageHeader title={t("knowledge.record.title")} />
        <ErrorState error={INVALID_ADDRESS} data-testid="knowledge-record-invalid-address" />
      </div>
    );
  }
  return <RecordView key={`${ref.kind}:${ref.id}`} api={api} kind={ref.kind} id={ref.id} />;
});

const RecordView = observer(function RecordView({ api, kind, id }: { api: ReturnType<typeof useApi>; kind: KnowledgeRecord["kind"]; id: string }) {
  const store = usePageStore(() => new RecordStore(api, kind, id), [kind, id]);
  const session = useSession();
  const { t } = useI18n();
  const viewer = session.principal;
  const { record } = store;
  const audits = viewer !== null && readsOthersPrivate(viewer);
  return (
    <div className="page knowledge-record-page" data-testid={ROOT}>
      <Link to={routeById("knowledge").path} className="knowledge-back" data-testid="knowledge-record-back-link">{t("knowledge.record.back")}</Link>
      {/* Shown from the first paint, before the read leaves: opening this page may be an audited read. */}
      {audits && record.view !== "ready" && (
        <Notice variant="warning" data-testid="knowledge-record-access-notice">{t("knowledge.record.accessNotice")}</Notice>
      )}
      {record.view === "loading" && <Loading label={t("common.loading")} data-testid="knowledge-record-loading" />}
      {record.view === "error" && (store.reasonRequired
        ? <ReasonGate store={store} />
        : <ErrorState error={record.error} onRetry={store.load} data-testid="knowledge-record-error" />)}
      {record.view === "ready" && record.value && viewer && <RecordContent store={store} value={record.value} viewer={viewer} audits={audits} />}
    </div>
  );
});

/** The server wants a reason before an admin reads another user's private record. */
const ReasonGate = observer(function ReasonGate({ store }: { store: RecordStore }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(true);
  const failure = store.reasonError;
  return (
    <>
      <Notice variant="warning" data-testid="knowledge-record-reason-required"
        action={<Button onClick={() => setOpen(true)} data-testid="knowledge-record-reason-btn">{t("knowledge.record.giveReason")}</Button>}>
        {t("knowledge.record.reasonRequired")}
      </Notice>
      <ReasonDialog open={open} busy={store.record.view === "loading"} testId="knowledge-record-reason-dialog"
        error={failure !== null ? <ErrorState error={failure} data-testid="knowledge-record-reason-error" /> : undefined}
        onCancel={() => setOpen(false)}
        onConfirm={(reason) => void store.readWithReason(reason)} />
    </>
  );
});

/** An admin who may read other users' private records: its reads of them can be audited. */
function readsOthersPrivate(viewer: RecordViewer): boolean {
  return viewer.capabilities.includes("records.read_others_private");
}

const RecordContent = observer(function RecordContent({ store, value, viewer, audits }: {
  store: RecordStore; value: KnowledgeRecord; viewer: RecordViewer; audits: boolean;
}) {
  const { t } = useI18n();
  return (
    <>
      <PageHeader title={value.title || value.id} description={
        <span className="knowledge-record-badges">
          <KindBadge kind={value.kind} data-testid="knowledge-record-kind" />
          <VisibilityBadge visibility={value.visibility} data-testid="knowledge-record-visibility" />
          {value.status && <Badge tone={statusTone(value.status)} data-testid="knowledge-record-status">{decisionStatusText(value.status, t)}</Badge>}
          {value.supersededBy && <Badge tone="warning" data-testid="knowledge-record-superseded">{t("knowledge.record.superseded")}</Badge>}
        </span>
      } />
      {isAuditedRead(value, viewer) && (
        <Notice variant="warning" data-testid="knowledge-record-audited-read">
          <p>{t("knowledge.record.audited")}</p>
          {store.reason && <p data-testid="knowledge-record-audit-reason">{t("knowledge.record.auditReason", { reason: store.reason })}</p>}
        </Notice>
      )}
      <ReviewNotice value={value} />
      <div className="knowledge-record-layout">
        <div className="knowledge-record-main">
          <Card className="knowledge-record-body" data-testid="knowledge-record-body">
            {value.body && <>
              {/* Gives the body's headings (h3 and lower) their parent level. */}
              <h2 className="sr-only">{t("knowledge.record.content")}</h2>
              <MarkdownBody body={value.body} />
            </>}
            {value.fields.map((field) => (
              <section key={field.labelKey} className="knowledge-record-field">
                <h2>{t(field.labelKey)}</h2>
                <p className="knowledge-record-text">{field.text}</p>
              </section>
            ))}
            {value.lists.map((list) => (
              <section key={list.labelKey} className="knowledge-record-field">
                <h2>{t(list.labelKey)}</h2>
                <ul>{list.items.map((item, index) => <li key={`${index}:${item}`}>{item}</li>)}</ul>
              </section>
            ))}
            {!value.body && value.fields.length === 0 && value.lists.length === 0 && <p className="muted">{t("knowledge.record.noBody")}</p>}
            {value.tags.length > 0 && (
              <p className="knowledge-record-tags" aria-label={t("knowledge.record.tags")}>
                {[...new Set(value.tags)].map((tag) => <Badge key={tag}>{tag}</Badge>)}
              </p>
            )}
          </Card>
          <RelationsCard store={store} audits={audits} />
        </div>
        <aside className="knowledge-record-side">
          <VisibilityCard store={store} value={value} viewer={viewer} />
          <ProvenanceCard value={value} viewer={viewer} />
        </aside>
      </div>
    </>
  );
});

function statusTone(status: string): BadgeTone {
  if (status === "accepted") return "success";
  if (status === "rejected" || status === "superseded") return "warning";
  return "info";
}

const DECISION_STATUS: Record<string, MessageKey> = {
  accepted: "knowledge.status.accepted",
  rejected: "knowledge.status.rejected",
  superseded: "knowledge.status.superseded",
  proposed: "knowledge.status.proposed",
};

/** A known status through its message; an unknown one as the server wrote it. */
function decisionStatusText(status: string, t: ReturnType<typeof useI18n>["t"]): string {
  const key = ownValue(DECISION_STATUS, status);
  return key ? t(key) : status;
}

const VisibilityCard = observer(function VisibilityCard({ store, value, viewer }: { store: RecordStore; value: KnowledgeRecord; viewer: RecordViewer }) {
  const { t } = useI18n();
  const choices = canShare(value, viewer) ? givableVisibilities(viewer, value).filter((choice) => choice !== value.visibility) : [];
  const [target, setTarget] = useState<Visibility | "">("");
  const [confirming, setConfirming] = useState(false);
  const chosen = target && choices.includes(target) ? target : (choices[0] ?? "");
  return (
    <Card className="knowledge-record-card" data-testid="knowledge-record-visibility-card">
      <h2>{t("knowledge.record.visibilityTitle")}</h2>
      <p><VisibilityBadge visibility={value.visibility} /></p>
      <p className="muted" data-testid="knowledge-record-visibility-meaning">{t(VISIBILITY_META[value.visibility].meaningKey)}</p>
      {choices.length > 0 && chosen && (
        <div className="knowledge-share">
          <Field id="knowledge-share-target" label={t("knowledge.share.label")}>
            <Select id="knowledge-share-target" value={chosen} data-testid="knowledge-share-select"
              onChange={(event) => setTarget(isVisibility(event.target.value) ? event.target.value : "")}>
              {choices.map((choice) => <option key={choice} value={choice}>{t(VISIBILITY_META[choice].labelKey)}</option>)}
            </Select>
          </Field>
          <Button onClick={() => { store.clearShareError(); setConfirming(true); }} data-testid="knowledge-share-btn">{t("knowledge.share.action")}</Button>
          {store.shareError !== null && !confirming && (
            <ErrorState error={store.shareError} onRetry={store.load} data-testid="knowledge-share-error" />
          )}
          <ConfirmDialog open={confirming} title={t("knowledge.share.confirmTitle", { visibility: t(VISIBILITY_META[chosen].labelKey) })}
            confirmLabel={t("knowledge.share.confirm")} cancelLabel={t("common.cancel")} busy={store.sharing}
            danger={!narrows(value.visibility, chosen)} data-testid="knowledge-share-dialog"
            confirmTestId="knowledge-share-confirm-btn" cancelTestId="knowledge-share-cancel-btn"
            onCancel={() => setConfirming(false)}
            onConfirm={() => void store.share(chosen).then(() => setConfirming(false))}>
            <p data-testid="knowledge-share-consequence">
              {t(narrows(value.visibility, chosen) ? "knowledge.share.narrows" : "knowledge.share.widens", {
                from: t(VISIBILITY_META[value.visibility].labelKey), to: t(VISIBILITY_META[chosen].labelKey),
              })}
            </p>
            <p>{t(VISIBILITY_META[chosen].meaningKey)}</p>
            {!isOwnRecord(value, viewer) && <p>{t("knowledge.share.notOwner")}</p>}
          </ConfirmDialog>
        </div>
      )}
      {choices.length === 0 && <p className="muted small" data-testid="knowledge-share-unavailable">{t("knowledge.share.unavailable")}</p>}
    </Card>
  );
});

function ProvenanceCard({ value, viewer }: { value: KnowledgeRecord; viewer: RecordViewer }) {
  const { t, locale } = useI18n();
  const { provenance, source } = value;
  const sourceHref = source?.url ? safeExternalHref(source.url) : null;
  const items: KeyValueItem[] = [
    { label: t("knowledge.provenance.owner"), testId: "knowledge-provenance-owner",
      value: !value.createdBy ? t("knowledge.owner.none") : isOwnRecord(value, viewer) ? t("knowledge.owner.you")
        : t("knowledge.provenance.otherUser", { id: value.createdBy }) },
    { label: t("knowledge.provenance.origin"), value: originText(provenance.origin, t), testId: "knowledge-provenance-origin" },
    { label: t("knowledge.provenance.trust"), value: provenance.trust || "—" },
    { label: t("knowledge.provenance.reviewed"), testId: "knowledge-provenance-reviewed",
      value: recordReview(provenance) === "reviewed" ? t("knowledge.provenance.yes") : t("knowledge.provenance.reviewNeeded") },
    { label: t("knowledge.provenance.session"), testId: "knowledge-provenance-session",
      value: provenance.session
        ? <Link to={`/sessions/${encodeURIComponent(provenance.session)}`} data-testid="knowledge-provenance-session-link">
          {formatList([provenance.harness, provenance.session], locale, "unit")}</Link>
        : t("knowledge.provenance.noSession") },
    { label: t("knowledge.provenance.machine"), value: t("knowledge.provenance.machineGap"), testId: "knowledge-provenance-machine" },
    ...(source ? [{ label: t("knowledge.provenance.source"), testId: "knowledge-provenance-source",
      value: sourceHref
        ? <a href={sourceHref} target="_blank" rel="noopener noreferrer" data-testid="knowledge-provenance-source-link">{source.url}</a>
        : (source.url || source.externalId || source.session || "—") }] : []),
    { label: t("knowledge.provenance.created"), value: formatDateTime(value.createdAt, locale) },
    { label: t("knowledge.provenance.updated"), value: formatDateTime(value.updatedAt, locale) },
    { label: t("knowledge.provenance.project"), value: value.projectId || "—" },
  ];
  return (
    <Card className="knowledge-record-card" data-testid="knowledge-record-provenance">
      <h2>{t("knowledge.provenance.title")}</h2>
      <KeyValue items={items} />
    </Card>
  );
}

/** Quarantined records are left out of lists, search and context; the single read still returns them. */
function ReviewNotice({ value }: { value: KnowledgeRecord }) {
  const { t } = useI18n();
  const review = recordReview(value.provenance);
  if (review === "reviewed") return null;
  return (
    <Notice variant="warning" data-testid="knowledge-record-unreviewed-notice" data-review={review}>
      {t(review === "unreviewed" ? "knowledge.record.unreviewed" : "knowledge.record.unknownOrigin")}
    </Notice>
  );
}

function originText(origin: string, t: ReturnType<typeof useI18n>["t"]): string {
  switch (origin) {
    case "": case "human": return t("knowledge.origin.human");
    case "agent": return t("knowledge.origin.agent");
    case "connector": return t("knowledge.origin.connector");
    case "import": return t("knowledge.origin.import");
    default: return origin;
  }
}

const RelationsCard = observer(function RelationsCard({ store, audits }: { store: RecordStore; audits: boolean }) {
  const { t } = useI18n();
  const { relations } = store;
  return (
    <Card className="knowledge-record-card" data-testid="knowledge-record-relations">
      <h2>{t("knowledge.relations.title")}</h2>
      {audits && <p className="muted small" data-testid="knowledge-relations-audit-note">{t("knowledge.relations.auditNote")}</p>}
      {relations.view === "loading" && <Loading label={t("common.loading")} data-testid="knowledge-relations-loading" />}
      {store.relationsUnavailable && <p className="muted" data-testid="knowledge-relations-unavailable">{t("knowledge.relations.unavailable")}</p>}
      {relations.view === "error" && !store.relationsUnavailable && <ErrorState error={relations.error} onRetry={relations.load} data-testid="knowledge-relations-error" />}
      {relations.view === "ready" && relations.value && (
        relations.value.outgoing.length + relations.value.incoming.length === 0
          ? <p className="muted" data-testid="knowledge-relations-empty">{t("knowledge.relations.empty")}</p>
          : (
            <>
              <RelationList title={t("knowledge.relations.outgoing")} relations={relations.value.outgoing} side="to" testId="knowledge-relations-outgoing" />
              <RelationList title={t("knowledge.relations.incoming")} relations={relations.value.incoming} side="from" testId="knowledge-relations-incoming" />
            </>
          )
      )}
    </Card>
  );
});

const RELATION_KEYS: Record<string, MessageKey> = {
  supersedes: "knowledge.relation.supersedes",
  relates_to: "knowledge.relation.relatesTo",
  depends_on: "knowledge.relation.dependsOn",
  conflicts_with: "knowledge.relation.conflictsWith",
  evidences: "knowledge.relation.evidences",
};
const RELATION_STATUS: Record<string, { key: MessageKey; tone: BadgeTone }> = {
  pending: { key: "knowledge.relation.pending", tone: "warning" },
  accepted: { key: "knowledge.relation.accepted", tone: "success" },
  rejected: { key: "knowledge.relation.rejected", tone: "neutral" },
};

function RelationList({ title, relations, side, testId }: { title: string; relations: readonly RecordRelation[]; side: "from" | "to"; testId: string }) {
  const { t, locale } = useI18n();
  if (relations.length === 0) return null;
  return (
    <section className="knowledge-relations" data-testid={testId}>
      <h3>{title}</h3>
      <ul>
        {relations.map((relation, index) => {
          const kind = side === "to" ? relation.toKind : relation.fromKind;
          const id = side === "to" ? relation.toId : relation.fromId;
          const verb = ownValue(RELATION_KEYS, relation.relation);
          const status = ownValue(RELATION_STATUS, relation.status);
          return (
            <li key={`${index}:${relation.id}:${relation.relation}:${kind}:${id}`} className="knowledge-relation" data-status={relation.status} data-relation={relation.relation}>
              <span className="knowledge-relation-verb">{verb ? t(verb) : relation.relation}</span>
              {isRecordKind(kind) ? <><KindBadge kind={kind} /><RecordLink kind={kind} id={id} title="" data-testid="knowledge-relation-link" /></> : <span>{formatList([kind, id], locale, "unit")}</span>}
              {status && <Badge tone={status.tone}>{t(status.key)}</Badge>}
              {relation.relation === "supersedes" && relation.status !== "rejected" && side === "from" && (
                <Badge tone="warning">{t("knowledge.record.superseded")}</Badge>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
