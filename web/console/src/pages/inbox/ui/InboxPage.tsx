import { useEffect, useRef, useState } from "react";
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { ApiError, useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatRelativeTime, ownValue, usePageStore } from "@/shared/lib";
import {
  ConfirmDialog, EmptyState, ErrorState, Field, LoadMore, Loading, Notice, PageHeader, Select, TextArea,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import {
  RECORD_KIND_META, RecordLink, VISIBILITY_META, givableVisibilities, isRecordKind, isSafeSegment, type Visibility,
} from "@/entities/record";
import {
  DECISION_STATUSES, MAX_PROPOSAL_REASON_BYTES, canDismiss, canPromote, reasonBytes, recordKindOfId,
  type PromoteDecisionStatus, type PromoteOptions, type PromoteVisibility, type PromotionRefusal, type PromotionRefusalReason, type Proposal,
} from "@/entities/proposal";
import {
  InboxStore, STATE_FILTERS, filtersFromQuery, isStateFilter, queryFromFilters, type ActionOutcome, type InboxFilters,
} from "../model/InboxStore";
import { ProposalDetailDialog } from "./ProposalDetailDialog";
import { UntrustedMarkdown } from "./UntrustedMarkdown";
import { ProposalKindBadge, ProposalSource, ProposalStatusBadge, ProposalWhy } from "./ProposalFacts";
import "./inbox.css";

const ROOT = routeById("inbox").testId;
/** The address names no project or state (a bad value in the URL): shown as not found, nothing is requested. */
const INVALID_ADDRESS = new ApiError(404, "not_found", "the address names no project or state");
/** Characters of the body shown on a card; the detail shows all of it. */
const PREVIEW_LENGTH = 400;

const STATE_KEY: Readonly<Record<(typeof STATE_FILTERS)[number], MessageKey>> = {
  waiting: "inbox.state.waiting", promoted: "inbox.state.promoted", dismissed: "inbox.state.dismissed", all: "inbox.state.all",
};
const REFUSAL_KEY: Readonly<Record<PromotionRefusalReason, MessageKey>> = {
  claimed: "inbox.refused.claimed", changed: "inbox.refused.changed", stale: "inbox.refused.stale",
  duplicate: "inbox.refused.duplicate", importedElsewhere: "inbox.refused.importedElsewhere",
  dismissed: "inbox.refused.dismissed", unsupported: "inbox.refused.unsupported",
};

export const InboxPage = observer(function InboxPage() {
  const [params] = useSearchParams();
  const { t } = useI18n();
  const parsed = filtersFromQuery(params);
  if (!parsed.valid) {
    return (
      <div className="page inbox-page" data-testid={ROOT}>
        <PageHeader title={t("inbox.title")} />
        <ErrorState error={INVALID_ADDRESS} data-testid="inbox-invalid-address" />
      </div>
    );
  }
  return <InboxBrowse initial={parsed.filters} />;
});

const InboxBrowse = observer(function InboxBrowse({ initial }: { initial: InboxFilters }) {
  const api = useApi();
  const [params, setParams] = useSearchParams();
  const store = usePageStore(() => new InboxStore(api, initial));
  const { t } = useI18n();
  const query = params.toString();
  useEffect(() => {
    const parsed = filtersFromQuery(new URLSearchParams(query));
    if (parsed.valid) void store.syncFrom(parsed.filters);
  }, [store, query]);
  const write = (apply: () => void) => {
    apply();
    setParams(queryFromFilters(store.filters));
  };
  return (
    <div className="page inbox-page" data-testid={ROOT}>
      <PageHeader title={t("inbox.title")} description={t("inbox.description")} />
      <InboxFilterBar store={store} write={write} />
      <InboxResults store={store} />
      <ProposalDetailDialog store={store} />
    </div>
  );
});

const InboxFilterBar = observer(function InboxFilterBar({ store, write }: { store: InboxStore; write: (apply: () => void) => void }) {
  const { t } = useI18n();
  const projects = store.projects.value ?? [];
  return (
    <form className="inbox-filters" aria-label={t("inbox.filters")} data-testid="inbox-filters" onSubmit={(event) => event.preventDefault()}>
      <Field id="inbox-project" label={t("inbox.project")} hint={t("inbox.projectHint")}>
        <Select id="inbox-project" value={store.project} disabled={projects.length === 0} data-testid="inbox-project-select"
          onChange={(event) => write(() => void store.setProject(event.target.value))}>
          {projects.map((project) => <option key={project.id} value={project.id}>{project.name}</option>)}
          {store.filters.project && !projects.some((project) => project.id === store.filters.project) && (
            <option value={store.filters.project}>{store.filters.project}</option>
          )}
        </Select>
      </Field>
      <Field id="inbox-state" label={t("inbox.state")}>
        <Select id="inbox-state" value={store.filters.state} data-testid="inbox-state-select"
          onChange={(event) => {
            const state = event.target.value;
            if (isStateFilter(state)) write(() => void store.setState(state));
          }}>
          {STATE_FILTERS.map((state) => <option key={state} value={state}>{t(STATE_KEY[state])}</option>)}
        </Select>
      </Field>
    </form>
  );
});

/**
 * The dialog on screen: the promotion choices (visibility, and a decision's
 * status), a second confirmation after a refusal ("Promote anyway" adds
 * `force`, "Create anyway" adds `allowDuplicate`, both keep the first
 * choices), or a dismissal. The promote dialog opens again with the choices
 * sent when the server refused the visibility.
 */
type Pending =
  | { action: "promote"; proposal: Proposal; options?: PromoteOptions }
  | { action: "force" | "duplicate"; proposal: Proposal; options: PromoteOptions }
  | { action: "dismiss"; proposal: Proposal };

/** Promote and dismiss write records and proposals: offered only with the write capability. */
const useWrites = (): boolean => useSession().principal?.capabilities.includes("records.write") ?? false;

const InboxResults = observer(function InboxResults({ store }: { store: InboxStore }) {
  const { t } = useI18n();
  const writes = useWrites();
  const { list, projects } = store;
  const [pending, setPending] = useState<Pending | null>(null);
  const [focus, setFocus] = useState<{ index: number; event: boolean } | null>(null);
  const region = useRef<HTMLElement>(null);
  // After an action: the record's link when one was named, else the row now in the old row's place.
  useEffect(() => {
    if (focus === null) return;
    const cards = region.current?.querySelectorAll<HTMLElement>("[data-proposal-card]") ?? [];
    const link = focus.event ? region.current?.querySelector<HTMLElement>('[data-testid="inbox-record-link"]') : null;
    const target = link ?? cards[Math.min(focus.index, cards.length - 1)] ?? region.current;
    target?.focus();
    setFocus(null);
  }, [focus]);
  const finish = (outcome: ActionOutcome, index: number) => {
    setPending(null);
    const promoted = store.event?.kind === "promoted";
    if (outcome === "left" || promoted) setFocus({ index, event: promoted });
  };
  const promote = async (proposal: Proposal, options: PromoteOptions) => {
    const index = list.items.indexOf(proposal);
    const outcome = await store.promote(proposal, options);
    if (outcome === "visibility") setPending({ action: "promote", proposal, options });
    else finish(outcome, index);
  };
  const cancel = () => {
    store.clearVisibilityRefusal();
    setPending(null);
  };
  const dismiss = async (proposal: Proposal, reason: string) => {
    const index = list.items.indexOf(proposal);
    finish(await store.dismiss(proposal, reason), index);
  };
  if (projects.view === "error") return <ErrorState error={projects.error} onRetry={store.load} data-testid="inbox-projects-error" />;
  if (projects.view === "loading") return <Loading label={t("common.loading")} data-testid="inbox-loading" />;
  if ((projects.value ?? []).length === 0) {
    return <EmptyState title={t("inbox.noProjects")} hint={t("inbox.noProjectsHint")} data-testid="inbox-no-projects" />;
  }
  return (
    <section ref={region} className="inbox-results" tabIndex={-1} aria-label={t("inbox.listLabel")} aria-busy={list.view === "loading"}>
      {!writes && <Notice variant="info" data-testid="inbox-read-only">{t("inbox.readOnly")}</Notice>}
      <InboxEventNotice store={store} />
      {list.view === "loading" && <Loading label={t("common.loading")} data-testid="inbox-list-loading" />}
      {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="inbox-error" />}
      {list.view === "empty" && (
        <EmptyState title={t(store.filters.state === "waiting" ? "inbox.empty.waiting" : "inbox.empty.other", { project: store.projectName(store.project) })}
          hint={t("inbox.empty.hint")} data-testid="inbox-empty" />
      )}
      {list.view === "filled" && (
        <>
          <p className="sr-only" role="status" data-testid="inbox-count">{t("inbox.count", { count: list.items.length })}</p>
          <ul className="inbox-list" data-testid="inbox-list">
            {list.items.map((proposal) => (
              <li key={proposal.id}>
                <ProposalCard store={store} proposal={proposal} writes={writes} onPending={setPending}
                  onRetry={(options) => void promote(proposal, options)} />
              </li>
            ))}
          </ul>
          <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
            onLoadMore={list.loadMore} testId="inbox-load-more" />
        </>
      )}
      <PromoteDialog pending={pending?.action === "promote" ? pending : null} store={store}
        onCancel={cancel} onConfirm={(options) => pending && void promote(pending.proposal, options)} />
      <AgainDialog pending={pending?.action === "force" || pending?.action === "duplicate" ? pending : null} store={store}
        onCancel={() => setPending(null)} onConfirm={(options) => pending && void promote(pending.proposal, options)} />
      <DismissDialog pending={pending?.action === "dismiss" ? pending.proposal : null} store={store}
        onCancel={() => setPending(null)} onConfirm={(reason) => pending && void dismiss(pending.proposal, reason)} />
    </section>
  );
});

/** Where the last action left things: the record's link, or where the row went. */
const InboxEventNotice = observer(function InboxEventNotice({ store }: { store: InboxStore }) {
  const { t } = useI18n();
  const { event } = store;
  if (!event) return null;
  // "Close", not "Dismiss": on this page dismissing is an action on a proposal.
  const close = <button type="button" className="btn btn-link" onClick={store.clearEvent} data-testid="inbox-event-close-btn">{t("common.close")}</button>;
  if (event.kind === "promoted") {
    if (event.recordMissing) {
      return <Notice variant="warning" data-testid="inbox-promoted" action={close}>{t("inbox.recordMissing", { title: event.title })}</Notice>;
    }
    const { record } = event;
    return (
      <Notice variant={record.reviewed ? "info" : "warning"} data-testid="inbox-promoted" data-already={event.already || undefined}
        data-reviewed={record.reviewed} action={close}>
        <p>
          {t(event.already ? "inbox.promotedAlready" : "inbox.promoted", { title: event.title })}{" "}
          <RecordLink kind={record.kind} id={record.id} title={t(event.already ? "inbox.openExisting" : "inbox.openRecord")} data-testid="inbox-record-link" />
        </p>
        {record.visibility && (
          <p data-testid="inbox-promoted-visibility">{t("inbox.promotedVisibility", { visibility: t(VISIBILITY_META[record.visibility].labelKey) })}</p>
        )}
        {!record.reviewed && (
          <p data-testid="inbox-promoted-unreviewed">{t(event.memory ? "inbox.promotedUnreviewedMemory" : "inbox.promotedUnreviewed")}</p>
        )}
      </Notice>
    );
  }
  return (
    <Notice variant="info" data-testid="inbox-event" action={close}>
      {event.kind === "dismissed" ? t("inbox.dismissed", { title: event.title }) : t("inbox.gone")}
    </Notice>
  );
});

/** The first characters of a body, cut on a code point. */
function preview(body: string): string {
  const points = [...body];
  return points.length > PREVIEW_LENGTH ? `${points.slice(0, PREVIEW_LENGTH).join("").trimEnd()}…` : body;
}

const ProposalCard = observer(function ProposalCard({ store, proposal, writes, onPending, onRetry }: {
  store: InboxStore; proposal: Proposal; writes: boolean; onPending: (pending: Pending) => void; onRetry: (options: PromoteOptions) => void;
}) {
  const { t, locale } = useI18n();
  const busy = Boolean(store.busy[proposal.id]);
  const notice = ownValue(store.notices, proposal.id);
  const headingId = `proposal-${proposal.id}-title`;
  const body = preview(proposal.body);
  const promotedKind = recordKindOfId(proposal.promotedRecordId);
  return (
    <article className="inbox-card" data-proposal-card tabIndex={-1} aria-labelledby={headingId} aria-busy={busy || undefined}
      data-testid="inbox-card" data-status={proposal.status}>
      <div className="inbox-card-badges">
        <ProposalKindBadge proposal={proposal} />
        <ProposalStatusBadge status={proposal.status} />
      </div>
      <h2 id={headingId} className="inbox-card-title">{proposal.title || proposal.id}</h2>
      {body && <UntrustedMarkdown body={body} className="record-body inbox-preview" />}
      <ProposalWhy proposal={proposal} />
      <ProposalSource proposal={proposal} />
      <p className="inbox-card-dates muted">
        {t("inbox.dates", { created: formatRelativeTime(proposal.createdAt, locale), updated: formatRelativeTime(proposal.updatedAt, locale) })}
      </p>
      {proposal.status === "promoted" && proposal.promotedRecordId && (
        <p className="inbox-card-record">
          {t("inbox.promotedTo")}{" "}
          {promotedKind ? <RecordLink kind={promotedKind} id={proposal.promotedRecordId} title={proposal.promotedRecordId} /> : <code>{proposal.promotedRecordId}</code>}
        </p>
      )}
      {proposal.status === "dismissed" && proposal.dismissReason && <p className="muted">{t("inbox.dismissReason", { reason: proposal.dismissReason })}</p>}
      {notice?.kind === "error" && <ErrorState error={notice.error} data-testid="inbox-row-error" />}
      {notice?.kind === "refused" && (
        <RefusalNotice refusal={notice.refusal} busy={busy}
          onRetry={() => onRetry(notice.options)}
          onAgain={(action) => onPending({ action, proposal, options: notice.options })}
          onClose={() => store.dismissNotice(proposal.id)} />
      )}
      <div className="inbox-actions">
        <button type="button" className="btn btn-secondary" data-testid="inbox-detail-btn" onClick={() => store.openDetail(proposal)}>
          {t("inbox.details")}
        </button>
        {writes && canPromote(proposal) && (
          <button type="button" className="btn btn-primary" disabled={busy} data-testid="inbox-promote-btn"
            onClick={() => onPending({ action: "promote", proposal })}>
            {t("inbox.promote")}
          </button>
        )}
        {writes && canDismiss(proposal) && (
          <button type="button" className="btn btn-secondary" disabled={busy} data-testid="inbox-dismiss-btn"
            onClick={() => onPending({ action: "dismiss", proposal })}>
            {t("inbox.dismiss")}
          </button>
        )}
        {writes && proposal.kind === "idea" && canDismiss(proposal) && <small className="muted" data-testid="inbox-promote-blocked">{t("inbox.refused.unsupported")}</small>}
      </div>
    </article>
  );
});

/**
 * A refused promotion, in the server's own words, with the way on: try
 * again (claimed, changed), a second confirmation (stale, duplicate,
 * imported elsewhere), or nothing (unsupported, dismissed).
 */
function RefusalNotice({ refusal, busy, onRetry, onAgain, onClose }: {
  refusal: PromotionRefusal; busy: boolean;
  onRetry: () => void; onAgain: (action: "force" | "duplicate") => void; onClose: () => void;
}) {
  const { t } = useI18n();
  const { reason, message, record } = refusal;
  // The existing record, when the server named it (only to a caller who may read it) and it is a kind with a page.
  const existing = record && isRecordKind(record.kind) && isSafeSegment(record.id) ? { kind: record.kind, id: record.id } : null;
  const again = reason === "stale" ? "force" : reason === "duplicate" || reason === "importedElsewhere" ? "duplicate" : null;
  const retry = reason === "claimed" || reason === "changed";
  return (
    <Notice variant="warning" data-testid="inbox-row-refused" data-reason={reason}
      action={<button type="button" className="btn btn-link" onClick={onClose}>{t("common.close")}</button>}>
      <p>{t(REFUSAL_KEY[reason])}</p>
      {message && <p className="muted" data-testid="inbox-row-refused-message">{message}</p>}
      {existing && (
        <p>
          <RecordLink kind={existing.kind} id={existing.id} title={t("inbox.openExisting")} data-testid="inbox-existing-record-link" />
        </p>
      )}
      {retry && <button type="button" className="btn btn-secondary" disabled={busy} data-testid="inbox-retry-btn" onClick={onRetry}>{t("inbox.retry")}</button>}
      {again && (
        <button type="button" className="btn btn-secondary" disabled={busy} data-testid={again === "force" ? "inbox-force-btn" : "inbox-duplicate-btn"}
          onClick={() => onAgain(again)}>
          {t(again === "force" ? "inbox.promoteAnyway" : "inbox.createAnyway")}
        </button>
      )}
    </Notice>
  );
}

const SERVER_DEFAULT = "";

/**
 * Says what promotion writes before it is made, and lets the owner pick the
 * new record's visibility (the server's default unless one is chosen) and,
 * for a decision, its status (as `brain promote --status`; proposed unless
 * accepted is chosen). The server builds the record and its provenance; the
 * dialog sends only these choices, plus any flag a second confirmation added.
 */
const PromoteDialog = observer(function PromoteDialog({ pending, store, onCancel, onConfirm }: {
  pending: { proposal: Proposal; options?: PromoteOptions } | null; store: InboxStore;
  onCancel: () => void; onConfirm: (options: PromoteOptions) => void;
}) {
  const { t } = useI18n();
  const session = useSession();
  const [choice, setChoice] = useState<Visibility | typeof SERVER_DEFAULT>(SERVER_DEFAULT);
  const [status, setStatus] = useState<PromoteDecisionStatus | typeof SERVER_DEFAULT>(SERVER_DEFAULT);
  useEffect(() => {
    setChoice(pending?.options?.visibility ?? SERVER_DEFAULT);
    setStatus(pending?.options?.status ?? SERVER_DEFAULT);
  }, [pending]);
  const proposal = pending?.proposal ?? null;
  const principal = session.principal;
  const givable = principal ? givableVisibilities(principal) : [];
  const kindLabel = proposal && isRecordKind(proposal.kind) ? t(RECORD_KIND_META[proposal.kind].labelKey) : "";
  const refusal = proposal && store.visibilityRefusal?.id === proposal.id ? store.visibilityRefusal : null;
  const confirm = () => {
    const { visibility: _visibility, status: _status, ...flags } = pending?.options ?? {};
    const visibility: PromoteVisibility | undefined = choice || undefined;
    const decisionStatus = proposal?.kind === "decision" ? status || undefined : undefined;
    onConfirm({ ...flags, ...(visibility ? { visibility } : {}), ...(decisionStatus ? { status: decisionStatus } : {}) });
  };
  return (
    <ConfirmDialog open={pending !== null} title={t("inbox.promoteTitle", { kind: kindLabel })} confirmLabel={t("inbox.promote")}
      cancelLabel={t("common.cancel")} busy={proposal !== null && Boolean(store.busy[proposal.id])}
      onCancel={onCancel} onConfirm={confirm} data-testid="inbox-promote-dialog"
      confirmTestId="inbox-promote-confirm-btn" cancelTestId="inbox-promote-cancel-btn">
      {proposal && <p className="inbox-confirm-subject">{proposal.title}</p>}
      {proposal && (
        <p data-testid="inbox-promote-consequence">
          {t("inbox.promoteConsequence", { kind: kindLabel, project: store.projectName(proposal.projectId) })}
        </p>
      )}
      {proposal?.status === "stale" && <p data-testid="inbox-promote-stale">{t("inbox.promoteStale")}</p>}
      {proposal?.nearDuplicateOf && <p data-testid="inbox-promote-duplicate">{t("inbox.promoteDuplicate", { id: proposal.nearDuplicateOf })}</p>}
      {proposal?.kind === "decision" && (
        <Field id="inbox-decision-status" label={t("inbox.decisionStatus")} hint={t("inbox.decisionStatusHint")}>
          <Select id="inbox-decision-status" value={status} data-testid="inbox-decision-status-select"
            onChange={(event) => setStatus(DECISION_STATUSES.find((item) => item === event.target.value) ?? SERVER_DEFAULT)}>
            <option value={SERVER_DEFAULT}>{t("inbox.decisionStatusDefault")}</option>
            <option value="accepted">{t("knowledge.status.accepted")}</option>
          </Select>
        </Field>
      )}
      <Field id="inbox-visibility" label={t("inbox.visibility")} hint={t("inbox.visibilityHint")}
        error={refusal ? t("inbox.visibilityRefused", { message: refusal.message }) : undefined}>
        <Select id="inbox-visibility" value={choice} aria-invalid={refusal ? true : undefined} data-testid="inbox-visibility-select"
          onChange={(event) => setChoice(givable.find((item) => item === event.target.value) ?? SERVER_DEFAULT)}>
          <option value={SERVER_DEFAULT}>{t("inbox.visibilityDefault")}</option>
          {givable.map((item) => <option key={item} value={item}>{t(VISIBILITY_META[item].labelKey)}</option>)}
        </Select>
      </Field>
    </ConfirmDialog>
  );
});

/** The explicit second confirmation after a stale or duplicate refusal. */
const AgainDialog = observer(function AgainDialog({ pending, store, onCancel, onConfirm }: {
  pending: { action: "force" | "duplicate"; proposal: Proposal; options: PromoteOptions } | null;
  store: InboxStore; onCancel: () => void; onConfirm: (options: PromoteOptions) => void;
}) {
  const { t } = useI18n();
  const force = pending?.action === "force";
  return (
    <ConfirmDialog open={pending !== null} title={t(force ? "inbox.forceTitle" : "inbox.duplicateTitle")}
      confirmLabel={t(force ? "inbox.promoteAnyway" : "inbox.createAnyway")} cancelLabel={t("common.cancel")}
      busy={pending !== null && Boolean(store.busy[pending.proposal.id])} onCancel={onCancel}
      onConfirm={() => pending && onConfirm({ ...pending.options, ...(force ? { force: true } : { allowDuplicate: true }) })}
      data-testid="inbox-again-dialog" confirmTestId="inbox-again-confirm-btn" cancelTestId="inbox-again-cancel-btn">
      {pending && <p className="inbox-confirm-subject">{pending.proposal.title}</p>}
      <p data-testid="inbox-again-consequence">{t(force ? "inbox.forceConsequence" : "inbox.duplicateConsequence")}</p>
    </ConfirmDialog>
  );
});

const DismissDialog = observer(function DismissDialog({ pending, store, onCancel, onConfirm }: {
  pending: Proposal | null; store: InboxStore; onCancel: () => void; onConfirm: (reason: string) => void;
}) {
  const { t } = useI18n();
  const [reason, setReason] = useState("");
  useEffect(() => {
    if (!pending) setReason("");
  }, [pending]);
  const bytes = reasonBytes(reason);
  const tooLong = bytes > MAX_PROPOSAL_REASON_BYTES;
  return (
    <ConfirmDialog open={pending !== null} title={t("inbox.dismissTitle")} confirmLabel={t("inbox.dismiss")} cancelLabel={t("common.cancel")}
      danger busy={pending !== null && Boolean(store.busy[pending.id])} confirmDisabled={tooLong}
      onCancel={onCancel} onConfirm={() => onConfirm(reason)} data-testid="inbox-dismiss-dialog"
      confirmTestId="inbox-dismiss-confirm-btn" cancelTestId="inbox-dismiss-cancel-btn">
      {pending && <p className="inbox-confirm-subject">{pending.title}</p>}
      <p data-testid="inbox-dismiss-consequence">{t("inbox.dismissConsequence")}</p>
      <Field id="inbox-reason" label={t("inbox.reason")} hint={t("inbox.reasonHint")}
        error={tooLong ? t("inbox.reasonTooLong", { max: MAX_PROPOSAL_REASON_BYTES }) : undefined}>
        <TextArea id="inbox-reason" rows={3} value={reason} aria-invalid={tooLong || undefined} data-testid="inbox-reason-input"
          onChange={(event) => setReason(event.target.value)} />
      </Field>
      <p className="muted" aria-live="polite" data-testid="inbox-reason-count">{t("inbox.reasonCount", { count: bytes, max: MAX_PROPOSAL_REASON_BYTES })}</p>
    </ConfirmDialog>
  );
});
