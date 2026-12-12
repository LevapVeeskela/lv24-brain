import { useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useLocation, useParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatDuration, formatList, formatNumber, ownValue, usePageStore } from "@/shared/lib";
import {
  Badge, Button, Card, ConfirmDialog, ErrorState, KeyValue, LoadMore, Loading, Notice, PageHeader, ReasonDialog, type KeyValueItem, Isolated, slot,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import { KindBadge, RecordLink, isRecordKind, isSafeSegment } from "@/entities/record";
import {
  SessionOutcomeBadge, SessionStatusBadge, SessionVisibilityBadge, canShareSession, isAuditedSessionRead, sessionDurationMs,
  SESSION_COUNTERS, sessionEndReasonKey, type SessionViewer, type SessionVisibility, type WorkSession,
} from "@/entities/work-session";
import { INVALID_SESSIONS_ADDRESS, auditState } from "@/widgets/sessions-list";
import { backTarget } from "../model/back";
import { SessionDetailStore, TAKEAWAY_LIMIT } from "../model/SessionDetailStore";
import { EventRow } from "./EventRow";
import "./sessions.css";

const ROOT = routeById("session-detail").testId;

/** Route `session-detail`. */
export const SessionDetailPage = observer(function SessionDetailPage() {
  const { id = "" } = useParams();
  const { t } = useI18n();
  const session = useSession();
  const viewer = session.principal;
  if (!isSafeSegment(id)) {
    return (
      <div className="page session-detail-page" data-testid={ROOT}>
        <PageHeader title={t("sessions.detail.title")} />
        <ErrorState error={INVALID_SESSIONS_ADDRESS} data-testid="session-invalid-address" />
      </div>
    );
  }
  if (!viewer) return <div className="page session-detail-page" data-testid={ROOT} />;
  return <SessionView key={id} id={id} viewer={viewer} />;
});

const readsOthersPrivate = (viewer: SessionViewer) => viewer.capabilities.includes("records.read_others_private");

const SessionView = observer(function SessionView({ id, viewer }: { id: string; viewer: SessionViewer }) {
  const api = useApi();
  const store = usePageStore(() => new SessionDetailStore(api, id, viewer), [id]);
  const { t } = useI18n();
  const { session } = store;
  const audits = readsOthersPrivate(viewer);
  const back = backTarget(useLocation().state);
  return (
    <div className="page session-detail-page" data-testid={ROOT}>
      <Link to={back.path} state={auditState(back.audit)} className="sessions-back" data-testid="session-back-link">{t(back.labelKey)}</Link>
      {/* From the first paint, before the read leaves: opening this page may be an audited read. */}
      {audits && session.view !== "ready" && (
        <Notice variant="warning" data-testid="session-access-notice">{t("sessions.detail.accessNotice")}</Notice>
      )}
      {session.view === "loading" && <Loading label={t("common.loading")} data-testid="session-loading" />}
      {session.view === "error" && (store.reasonRequired
        ? <ReasonGate store={store} />
        : <ErrorState error={session.error} onRetry={store.load} data-testid="session-error" />)}
      {session.view === "ready" && session.value && <SessionContent store={store} value={session.value} viewer={viewer} />}
    </div>
  );
});

const ReasonGate = observer(function ReasonGate({ store }: { store: SessionDetailStore }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(true);
  const failure = store.reasonError;
  return (
    <>
      <Notice variant="warning" data-testid="session-reason-required"
        action={<Button onClick={() => setOpen(true)} data-testid="session-reason-btn">{t("sessions.detail.giveReason")}</Button>}>
        {t("sessions.detail.reasonRequired")}
      </Notice>
      <ReasonDialog open={open} busy={store.session.view === "loading"} testId="session-reason-dialog"
        error={failure !== null ? <ErrorState error={failure} data-testid="session-reason-error" /> : undefined}
        onCancel={() => setOpen(false)} onConfirm={(reason) => void store.readWithReason(reason)} />
    </>
  );
});

const SessionContent = observer(function SessionContent({ store, value, viewer }: { store: SessionDetailStore; value: WorkSession; viewer: SessionViewer }) {
  const { t, locale } = useI18n();
  return (
    <>
      <PageHeader title={t("sessions.row.title", { harness: value.harness || t("sessions.unknownHarness"), started: formatDateTime(value.startedAt, locale) })}
        description={
          <span className="session-badges">
            <SessionStatusBadge status={value.status} data-testid="session-status" />
            <SessionOutcomeBadge outcome={value.outcome} data-testid="session-outcome" />
            <SessionVisibilityBadge visibility={value.visibility} data-testid="session-visibility" />
          </span>
        } />
      {isAuditedSessionRead(value, viewer) && (
        <Notice variant="warning" data-testid="session-audited-read">
          <p>{t("sessions.detail.audited")}</p>
          {store.reason && <p data-testid="session-audit-reason"><Isolated text={t("sessions.detail.auditReason", { reason: slot(0) })} values={[store.reason]} /></p>}
        </Notice>
      )}
      <div className="session-layout">
        <div className="session-main">
          <SessionFacts value={value} />
          <SessionCounters value={value} />
          <Timeline store={store} open={value.status === "open"} />
        </div>
        <aside className="session-side">
          <ShareCard store={store} value={value} viewer={viewer} />
          <RecordsCard store={store} />
          <TakeawaysCard store={store} />
        </aside>
      </div>
    </>
  );
});

function SessionFacts({ value }: { value: WorkSession }) {
  const { t, locale } = useI18n();
  const duration = sessionDurationMs(value);
  const endReason = sessionEndReasonKey(value.endReason);
  const short = (sha: string) => sha.slice(0, 12);
  const git = value.git.headStart || value.git.headEnd
    ? t("sessions.detail.gitRange", { from: short(value.git.headStart) || "—", to: short(value.git.headEnd) || "—" })
    : t("sessions.detail.gitNone");
  const items: KeyValueItem[] = [
    { label: t("sessions.detail.machine"), value: value.machine || value.machineId || "—", testId: "session-fact-machine" },
    { label: t("sessions.detail.harness"), value: value.model ? formatList([value.harness, value.model], locale, "unit") : value.harness || "—" },
    { label: t("sessions.detail.started"), value: formatDateTime(value.startedAt, locale) },
    { label: t("sessions.detail.ended"), value: value.endedAt ? formatDateTime(value.endedAt, locale) : t("sessions.detail.notEnded") },
    { label: t("sessions.detail.duration"), value: duration === null ? "—" : formatDuration(duration, locale) },
    { label: t("sessions.detail.endReason"), value: value.endReason ? (endReason ? t(endReason) : value.endReason) : "—" },
    { label: t("sessions.detail.branch"), value: value.git.branch || "—", testId: "session-fact-branch" },
    { label: t("sessions.detail.git"), value: git, testId: "session-fact-git" },
    { label: t("sessions.detail.commits"), value: t("sessions.detail.commitCount", { count: value.git.commits }) },
    { label: t("sessions.detail.outcomeNote"), value: value.outcomeNote || "—", testId: "session-fact-outcome-note" },
    ...(value.summary ? [{ label: t("sessions.detail.summary"), value: value.summary, testId: "session-fact-summary" }] : []),
    { label: t("sessions.detail.capture"), value: value.capture || "—" },
    { label: t("sessions.detail.project"), value: value.projectId || t("sessions.noProject") },
  ];
  return (
    <Card className="session-card" data-testid="session-facts">
      <h2>{t("sessions.detail.facts")}</h2>
      <KeyValue items={items} />
    </Card>
  );
}

/** One label per schema counter: a counter added to the schema fails typecheck here. */
const COUNTER_LABEL: Record<(typeof SESSION_COUNTERS)[number], MessageKey> = {
  prompts: "sessions.counter.prompts", toolCalls: "sessions.counter.toolCalls", toolErrors: "sessions.counter.toolErrors",
  filesTouched: "sessions.counter.filesTouched", compactions: "sessions.counter.compactions", subagents: "sessions.counter.subagents",
  recordsWritten: "sessions.counter.recordsWritten",
};
const COUNTERS = SESSION_COUNTERS.map((field) => [field, COUNTER_LABEL[field]] as const);

function SessionCounters({ value }: { value: WorkSession }) {
  const { t, locale } = useI18n();
  return (
    <Card className="session-card" data-testid="session-counters">
      <h2>{t("sessions.detail.counters")}</h2>
      <dl className="session-counters">
        {COUNTERS.map(([field, key]) => (
          <div key={field} className="session-counter" data-testid={`session-counter-${field}`}>
            <dt>{t(key)}</dt>
            <dd>{formatNumber(value.counters[field], locale)}</dd>
          </div>
        ))}
      </dl>
    </Card>
  );
}

const Timeline = observer(function Timeline({ store, open }: { store: SessionDetailStore; open: boolean }) {
  const { t } = useI18n();
  const { events } = store;
  const settled = events.view === "filled" || events.view === "empty";
  return (
    <Card className="session-card" data-testid="session-timeline">
      <h2>{t("sessions.detail.timeline")}</h2>
      {events.view === "loading" && <Loading label={t("common.loading")} data-testid="session-timeline-loading" />}
      {events.view === "error" && <ErrorState error={events.error} onRetry={events.load} data-testid="session-timeline-error" />}
      {events.view === "empty" && <p className="muted" data-testid="session-timeline-empty">{t("sessions.detail.noEvents")}</p>}
      {events.view === "filled" && (
        <>
          <ol className="session-events" data-testid="session-events">
            {events.items.map((event) => <EventRow key={event.seq} event={event} />)}
          </ol>
          <LoadMore shown={events.items.length} hasMore={events.hasMore} loading={events.loadingMore} error={events.moreError}
            onLoadMore={events.loadMore} testId="session-timeline-more" />
        </>
      )}
      {open && settled && !events.hasMore && (
        <div className="session-new-events">
          <Button onClick={() => void store.checkForNew()} disabled={store.checking} data-testid="session-check-new-btn">{t("sessions.detail.checkNew")}</Button>
          <span role="status" className="muted small" data-testid="session-check-new-result">
            {store.lastCheckAdded !== null && !store.checking ? t("sessions.detail.checkNewResult", { count: store.lastCheckAdded }) : ""}
          </span>
          {store.checkError !== null && <ErrorState error={store.checkError} data-testid="session-check-new-error" />}
        </div>
      )}
    </Card>
  );
});


const ShareCard = observer(function ShareCard({ store, value, viewer }: { store: SessionDetailStore; value: WorkSession; viewer: SessionViewer }) {
  const { t } = useI18n();
  const [confirming, setConfirming] = useState(false);
  const target: SessionVisibility = value.visibility === "private" ? "project" : "private";
  const allowed = canShareSession(value, viewer);
  return (
    <Card className="session-card" data-testid="session-share-card">
      <h2>{t("sessions.share.title")}</h2>
      <p><SessionVisibilityBadge visibility={value.visibility} /></p>
      <p className="muted" data-testid="session-visibility-meaning">
        {t(value.visibility === "project" ? "sessions.share.meaningProject" : "sessions.share.meaningPrivate")}
      </p>
      {allowed && (
        <Button onClick={() => { store.clearShareError(); setConfirming(true); }} data-testid="session-share-btn">
          {t(target === "project" ? "sessions.share.toProject" : "sessions.share.toPrivate")}
        </Button>
      )}
      {!allowed && <p className="muted small" data-testid="session-share-unavailable">{t(value.projectId ? "sessions.share.unavailable" : "sessions.share.noProject")}</p>}
      {store.shareError !== null && !confirming && <ErrorState error={store.shareError} onRetry={store.load} data-testid="session-share-error" />}
      <ConfirmDialog open={confirming} title={t(target === "project" ? "sessions.share.toProject" : "sessions.share.toPrivate")}
        confirmLabel={t("sessions.share.confirm")} cancelLabel={t("common.cancel")} busy={store.sharing} danger={target === "project"}
        data-testid="session-share-dialog" confirmTestId="session-share-confirm-btn" cancelTestId="session-share-cancel-btn"
        onCancel={() => setConfirming(false)} onConfirm={() => void store.share(target).then(() => setConfirming(false))}>
        <p data-testid="session-share-consequence">{t(target === "project" ? "sessions.share.widens" : "sessions.share.narrows")}</p>
        {store.shareError !== null && <ErrorState error={store.shareError} data-testid="session-share-dialog-error" />}
      </ConfirmDialog>
    </Card>
  );
});

const RecordsCard = observer(function RecordsCard({ store }: { store: SessionDetailStore }) {
  const { t } = useI18n();
  const { records } = store;
  return (
    <Card className="session-card" data-testid="session-records">
      <h2>{t("sessions.detail.records")}</h2>
      {records.view === "loading" && <Loading label={t("common.loading")} data-testid="session-records-loading" />}
      {records.view === "error" && <ErrorState error={records.error} onRetry={records.load} data-testid="session-records-error" />}
      {records.view === "ready" && records.value && (records.value.length === 0
        ? <p className="muted" data-testid="session-records-empty">{t("sessions.detail.noRecords")}</p>
        : (
          <ul className="session-records">
            {records.value.map((record, index) => (
              <li key={`${index}:${record.kind}:${record.id}`}>
                {isRecordKind(record.kind)
                  ? <><KindBadge kind={record.kind} /><RecordLink kind={record.kind} id={record.id} title={record.title} data-testid="session-record-link" /></>
                  : <span>{record.title || record.id}</span>}
              </li>
            ))}
          </ul>
        ))}
    </Card>
  );
});

const TAKEAWAY_STATUS: Record<string, "sessions.takeaway.proposed" | "sessions.takeaway.accepted" | "sessions.takeaway.rejected"> = {
  proposed: "sessions.takeaway.proposed",
  accepted: "sessions.takeaway.accepted",
  rejected: "sessions.takeaway.rejected",
};

const TakeawaysCard = observer(function TakeawaysCard({ store }: { store: SessionDetailStore }) {
  const { t } = useI18n();
  const { takeaways } = store;
  const value = takeaways.value;
  return (
    <Card className="session-card" data-testid="session-takeaways">
      <h2>{t("sessions.detail.takeaways")}</h2>
      {takeaways.view === "loading" && <Loading label={t("common.loading")} data-testid="session-takeaways-loading" />}
      {takeaways.view === "error" && <ErrorState error={takeaways.error} onRetry={takeaways.load} data-testid="session-takeaways-error" />}
      <p className="muted small">{t("sessions.detail.takeawaysScope")}</p>
      {takeaways.view === "ready" && value?.kind === "refused" && <p className="muted" data-testid="session-takeaways-refused">{t("sessions.detail.takeawaysRefused")}</p>}
      {takeaways.view === "ready" && value?.kind === "listed" && (
        <>
          {value.items.length === 0
            ? <p className="muted" data-testid="session-takeaways-empty">{t("sessions.detail.noTakeaways")}</p>
            : (
              <ul className="session-takeaways">
                {value.items.map((takeaway) => {
                  const status = ownValue(TAKEAWAY_STATUS, takeaway.status);
                  return (
                    <li key={takeaway.id} data-testid="session-takeaway">
                      <p><bdi>{takeaway.recommendation || takeaway.trigger}</bdi></p>
                      <Badge>{status ? t(status) : takeaway.status}</Badge>
                    </li>
                  );
                })}
              </ul>
            )}
          {value.capped && <p className="muted small" data-testid="session-takeaways-capped">{t("sessions.detail.takeawaysCapped", { count: TAKEAWAY_LIMIT })}</p>}
        </>
      )}
    </Card>
  );
});

