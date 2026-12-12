import { useEffect, useRef, useState } from "react";
import { observer } from "mobx-react-lite";
import { Link, useSearchParams } from "react-router";
import { ApiError, useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatRelativeTime, ownValue, usePageStore } from "@/shared/lib";
import {
  Badge, ConfirmDialog, EmptyState, ErrorState, Field, Input, LoadMore, Loading, Notice, PageHeader, Select, Tabs, TextArea,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import { RecordLink, isRecordKind, isSafeSegment } from "@/entities/record";
import {
  MAX_TAKEAWAY_BODY, MAX_TAKEAWAY_LINE, MAX_TAKEAWAY_REASON_BYTES, MIN_TAKEAWAY_CONTENT, MIN_TAKEAWAY_LINE, TAKEAWAY_STATUSES,
  actionsFor, editsText, normalizeTakeawayText, takeawayTextProblems, takesFeedback,
  type BodyProblem, type LineProblem, type Takeaway, type TakeawayAction, type TakeawayEvidence, type TakeawayStatus, type TakeawayText,
} from "@/entities/takeaway";
import {
  TakeawaysStore, filtersFromQuery, queryFromFilters, type ActionOutcome, type RowNotice, type TakeawayFilters,
} from "../model/TakeawaysStore";
import "./takeaways.css";

const ROOT = routeById("takeaways").testId;
/** The address names no tab or project (a bad value in the URL): shown as not found, nothing is requested. */
const INVALID_ADDRESS = new ApiError(404, "not_found", "the address names no tab or project");

const TAB_KEY: Readonly<Record<TakeawayStatus, MessageKey>> = {
  proposed: "takeaways.tab.proposed", accepted: "takeaways.tab.accepted", rejected: "takeaways.tab.rejected", retired: "takeaways.tab.retired",
};
const EMPTY_KEY: Readonly<Record<TakeawayStatus, MessageKey>> = {
  proposed: "takeaways.empty.proposed", accepted: "takeaways.empty.accepted", rejected: "takeaways.empty.rejected", retired: "takeaways.empty.retired",
};
const ACTION_KEY: Readonly<Record<TakeawayAction, MessageKey>> = {
  accept: "takeaways.action.accept", reject: "takeaways.action.reject", retire: "takeaways.action.retire",
};
const CONFIRM_TITLE_KEY: Readonly<Record<TakeawayAction, MessageKey>> = {
  accept: "takeaways.confirm.acceptTitle", reject: "takeaways.confirm.rejectTitle", retire: "takeaways.confirm.retireTitle",
};
const CONSEQUENCE_KEY: Readonly<Record<TakeawayAction, MessageKey>> = {
  accept: "takeaways.confirm.accept", reject: "takeaways.confirm.reject", retire: "takeaways.confirm.retire",
};
const MOVED_KEY: Readonly<Record<TakeawayStatus, MessageKey>> = {
  proposed: "takeaways.moved.proposed", accepted: "takeaways.moved.accepted", rejected: "takeaways.moved.rejected", retired: "takeaways.moved.retired",
};
const POLARITY_KEY: Readonly<Record<string, MessageKey>> = { positive: "takeaways.polarity.positive", negative: "takeaways.polarity.negative" };
const CATEGORY_KEY: Readonly<Record<string, MessageKey>> = {
  approach: "takeaways.category.approach", tooling: "takeaways.category.tooling", codebase: "takeaways.category.codebase",
  process: "takeaways.category.process", environment: "takeaways.category.environment", verification: "takeaways.category.verification",
};
const ORIGIN_KEY: Readonly<Record<string, MessageKey>> = {
  human: "takeaways.origin.human", agent: "takeaways.origin.agent", worker: "takeaways.origin.worker",
};

export const TakeawaysPage = observer(function TakeawaysPage() {
  const [params] = useSearchParams();
  const { t } = useI18n();
  const parsed = filtersFromQuery(params);
  if (!parsed.valid) {
    return (
      <div className="page takeaways-page" data-testid={ROOT}>
        <PageHeader title={t("takeaways.title")} />
        <ErrorState error={INVALID_ADDRESS} data-testid="takeaways-invalid-address" />
      </div>
    );
  }
  return <TakeawaysBrowse initial={parsed.filters} />;
});

const TakeawaysBrowse = observer(function TakeawaysBrowse({ initial }: { initial: TakeawayFilters }) {
  const api = useApi();
  const [params, setParams] = useSearchParams();
  const store = usePageStore(() => new TakeawaysStore(api, initial));
  const { t } = useI18n();
  const query = params.toString();
  useEffect(() => {
    const parsed = filtersFromQuery(new URLSearchParams(query));
    if (parsed.valid) void store.syncFrom(parsed.filters);
  }, [store, query]);
  /** A tab or filter change is a history entry; typing replaces the current one. */
  const write = (apply: () => void, replace = false) => {
    apply();
    setParams(queryFromFilters(store.filters), { replace });
  };
  return (
    <div className="page takeaways-page" data-testid={ROOT}>
      <PageHeader title={t("takeaways.title")} description={t("takeaways.description")} />
      <TakeawayFilterBar store={store} write={write} />
      <Tabs label={t("takeaways.tabs")} selected={store.filters.status} className="takeaways-tabs" data-testid="takeaways-tabs"
        onSelect={(status) => {
          const next = TAKEAWAY_STATUSES.find((item) => item === status);
          if (next) write(() => void store.setStatus(next));
        }}
        items={TAKEAWAY_STATUSES.map((status) => ({
          id: status, label: t(TAB_KEY[status]), testId: `takeaways-tab-${status}`,
          content: status === store.filters.status ? <TakeawayList store={store} /> : null,
        }))} />
    </div>
  );
});

const TakeawayFilterBar = observer(function TakeawayFilterBar({ store, write }: {
  store: TakeawaysStore; write: (apply: () => void, replace?: boolean) => void;
}) {
  const { t } = useI18n();
  const projects = store.projects.value ?? [];
  return (
    <form className="takeaways-filters" role="search" aria-label={t("takeaways.filters")} data-testid="takeaways-filters"
      onSubmit={(event) => event.preventDefault()}>
      <Field id="takeaways-search" label={t("takeaways.search")} className="takeaways-filter-text">
        <Input id="takeaways-search" type="search" value={store.filters.text} autoComplete="off" data-testid="takeaways-search-input"
          placeholder={t("takeaways.searchPlaceholder")} onChange={(event) => write(() => store.setText(event.target.value), true)} />
      </Field>
      <Field id="takeaways-project" label={t("takeaways.project")}>
        <Select id="takeaways-project" value={store.filters.project} data-testid="takeaways-project-select"
          onChange={(event) => write(() => void store.setProject(event.target.value))}>
          <option value="">{t("takeaways.allProjects")}</option>
          {projects.map((project) => <option key={project.id} value={project.id}>{project.name}</option>)}
          {store.filters.project && !projects.some((project) => project.id === store.filters.project) && (
            <option value={store.filters.project}>{store.filters.project}</option>
          )}
        </Select>
      </Field>
    </form>
  );
});

interface PendingAction { takeaway: Takeaway; action: TakeawayAction }

const TakeawayList = observer(function TakeawayList({ store }: { store: TakeawaysStore }) {
  const { t } = useI18n();
  // Status changes and text edits are writes; a helpful vote is not (anyone who can see a takeaway may vote once).
  const writes = useSession().principal?.capabilities.includes("records.write") ?? false;
  const { list } = store;
  const status = store.filters.status;
  const [pending, setPending] = useState<PendingAction | null>(null);
  const [editing, setEditing] = useState<Takeaway | null>(null);
  const [focusIndex, setFocusIndex] = useState<number | null>(null);
  const region = useRef<HTMLElement>(null);
  // A row that left the list (moved to another tab, or gone): focus the row now in its place, else the list.
  useEffect(() => {
    if (focusIndex === null) return;
    const cards = region.current?.querySelectorAll<HTMLElement>("[data-takeaway-card]") ?? [];
    (cards[Math.min(focusIndex, cards.length - 1)] ?? region.current)?.focus();
    setFocusIndex(null);
  }, [focusIndex]);
  const afterAction = (outcome: ActionOutcome, index: number) => {
    if (outcome === "left") setFocusIndex(index);
  };
  const run = async (takeaway: Takeaway, action: TakeawayAction, reason: string) => {
    const index = list.items.indexOf(takeaway);
    const outcome = await store.change(takeaway, action, reason);
    setPending(null);
    afterAction(outcome, index);
  };
  const save = async (takeaway: Takeaway, text: TakeawayText) => {
    const index = list.items.indexOf(takeaway);
    const outcome = await store.edit(takeaway, text);
    if (outcome === "invalid") return;
    setEditing(null);
    afterAction(outcome, index);
  };
  const stopEditing = () => {
    store.clearEditRefusal();
    setEditing(null);
  };
  return (
    <section ref={region} className="takeaways-results" tabIndex={-1} aria-label={t(TAB_KEY[status])} aria-busy={list.view === "loading"}>
      {!writes && <Notice variant="info" data-testid="takeaways-read-only">{t("takeaways.readOnly")}</Notice>}
      <PageEventNotice store={store} />
      {list.view === "loading" && <Loading label={t("common.loading")} data-testid="takeaways-loading" />}
      {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="takeaways-error" />}
      {list.view === "empty" && (store.filtered
        ? <EmptyState title={t("takeaways.empty.filtered")} hint={t("takeaways.empty.filteredHint")} data-testid="takeaways-empty" />
        : <EmptyState title={t(EMPTY_KEY[status])} hint={t("takeaways.empty.hint")} data-testid="takeaways-empty" />)}
      {list.view === "filled" && (
        <>
          <p className="sr-only" role="status" data-testid="takeaways-count">{t("takeaways.count", { count: list.items.length })}</p>
          <ul className="takeaways-list" data-testid="takeaways-list">
            {list.items.map((takeaway, index) => (
              <li key={takeaway.id}>
                <TakeawayCard store={store} takeaway={takeaway} writes={writes} onAction={(action) => setPending({ takeaway, action })}
                  onEdit={() => setEditing(takeaway)}
                  onVote={async (helpful) => afterAction(await store.vote(takeaway, helpful), index)} />
              </li>
            ))}
          </ul>
          <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
            onLoadMore={list.loadMore} testId="takeaways-load-more" />
        </>
      )}
      <StatusDialog pending={pending} busy={pending !== null && Boolean(store.busy[pending.takeaway.id])} projectName={store.projectName}
        onCancel={() => setPending(null)} onConfirm={(reason) => pending && void run(pending.takeaway, pending.action, reason)} />
      <EditDialog takeaway={editing} store={store} onCancel={stopEditing} onConfirm={(text) => editing && void save(editing, text)} />
    </section>
  );
});

/** Says where the last row went (it left the tab on screen). */
const PageEventNotice = observer(function PageEventNotice({ store }: { store: TakeawaysStore }) {
  const { t } = useI18n();
  const { event } = store;
  if (!event) return null;
  const text = event.kind === "gone"
    ? t("takeaways.gone")
    : `${event.changedElsewhere ? `${t("takeaways.changedElsewhereMoved")} ` : ""}${t(MOVED_KEY[event.status])}`;
  return <Notice variant="info" data-testid="takeaways-event">{text}</Notice>;
});

const TakeawayCard = observer(function TakeawayCard({ store, takeaway, writes, onAction, onEdit, onVote }: {
  store: TakeawaysStore; takeaway: Takeaway; writes: boolean; onAction: (action: TakeawayAction) => void; onEdit: () => void; onVote: (helpful: boolean) => void;
}) {
  const { t, locale } = useI18n();
  const busy = Boolean(store.busy[takeaway.id]);
  const notice = ownValue(store.notices, takeaway.id);
  const headingId = `takeaway-${takeaway.id}-title`;
  const label = (table: Readonly<Record<string, MessageKey>>, value: string) => {
    const key = ownValue(table, value);
    return key ? t(key) : value;
  };
  return (
    <article className="takeaways-card" data-takeaway-card tabIndex={-1} aria-labelledby={headingId} aria-busy={busy || undefined}
      data-testid="takeaways-card" data-status={takeaway.status}>
      <h2 id={headingId} className="takeaways-recommendation">{takeaway.recommendation || takeaway.id}</h2>
      {takeaway.trigger && <p className="takeaways-trigger"><span className="muted">{t("takeaways.when")}</span> {takeaway.trigger}</p>}
      {takeaway.body && <p className="takeaways-body">{takeaway.body}</p>}
      <div className="takeaways-badges">
        {takeaway.polarity && <Badge tone={takeaway.polarity === "negative" ? "warning" : "success"}>{label(POLARITY_KEY, takeaway.polarity)}</Badge>}
        {takeaway.category && <Badge>{label(CATEGORY_KEY, takeaway.category)}</Badge>}
        <Badge tone="info">{takeaway.projectId ? store.projectName(takeaway.projectId) : t("takeaways.global")}</Badge>
      </div>
      <dl className="takeaways-facts">
        <div><dt>{t("takeaways.fact.origin")}</dt><dd>{label(ORIGIN_KEY, takeaway.origin) || "—"}{takeaway.reviewed ? ` · ${t("takeaways.reviewed")}` : ""}</dd></div>
        <div><dt>{t("takeaways.fact.seen")}</dt><dd>{t("takeaways.seen", { count: takeaway.seen })}</dd></div>
        <div><dt>{t("takeaways.fact.feedback")}</dt><dd>{t("takeaways.feedbackCounts", { up: takeaway.helpfulUp, down: takeaway.helpfulDown })}</dd></div>
        <div><dt>{t("takeaways.fact.created")}</dt><dd>{formatRelativeTime(takeaway.createdAt, locale)}</dd></div>
        <div><dt>{t("takeaways.fact.updated")}</dt><dd>{formatRelativeTime(takeaway.updatedAt, locale)}</dd></div>
        {takeaway.session && (
          <div><dt>{t("takeaways.fact.session")}</dt><dd><SessionLink id={takeaway.session} /></dd></div>
        )}
      </dl>
      {takeaway.evidence.length > 0 && <EvidenceList items={takeaway.evidence} />}
      {notice && <RowNoticeView notice={notice} onDismiss={() => store.dismissNotice(takeaway.id)} />}
      <TakeawayActions takeaway={takeaway} busy={busy} writes={writes} onAction={onAction} onEdit={onEdit} onVote={onVote} />
    </article>
  );
});

function SessionLink({ id }: { id: string }) {
  if (!isSafeSegment(id)) return <code>{id}</code>;
  return <Link to={`/sessions/${encodeURIComponent(id)}`} data-testid="takeaways-session-link">{id}</Link>;
}

/** The evidence the takeaway was drawn from: records and sessions are links, commits are shown as they are. */
function EvidenceList({ items }: { items: readonly TakeawayEvidence[] }) {
  const { t } = useI18n();
  return (
    <section className="takeaways-evidence" aria-label={t("takeaways.evidence")}>
      <h3>{t("takeaways.evidence")}</h3>
      <ul>
        {items.map((item) => (
          <li key={`${item.kind}:${item.id}`}>
            <span className="muted">{item.kind}</span>{" "}
            {isRecordKind(item.kind) && isSafeSegment(item.id)
              ? <RecordLink kind={item.kind} id={item.id} title={item.id} data-testid="takeaways-evidence-link" />
              : item.kind === "session" ? <SessionLink id={item.id} /> : <code>{item.id}</code>}
          </li>
        ))}
      </ul>
    </section>
  );
}

const NOTICE_VIEW: Readonly<Record<Exclude<RowNotice["kind"], "error">, { testId: string; key: MessageKey }>> = {
  changed: { testId: "takeaways-row-changed", key: "takeaways.changedElsewhere" },
  voted: { testId: "takeaways-row-voted", key: "takeaways.alreadyVoted" },
  edited: { testId: "takeaways-row-edited", key: "takeaways.edited" },
};

function RowNoticeView({ notice, onDismiss }: { notice: RowNotice; onDismiss: () => void }) {
  const { t } = useI18n();
  if (notice.kind === "error") return <ErrorState error={notice.error} data-testid="takeaways-row-error" />;
  const view = NOTICE_VIEW[notice.kind];
  return (
    <Notice variant="info" data-testid={view.testId}
      action={<button type="button" className="btn btn-link" onClick={onDismiss}>{t("common.dismiss")}</button>}>
      {t(view.key)}
    </Notice>
  );
}

function TakeawayActions({ takeaway, busy, writes, onAction, onEdit, onVote }: {
  takeaway: Takeaway; busy: boolean; writes: boolean; onAction: (action: TakeawayAction) => void; onEdit: () => void; onVote: (helpful: boolean) => void;
}) {
  const { t } = useI18n();
  const actions = writes ? actionsFor(takeaway.status) : [];
  const voting = takesFeedback(takeaway.status);
  const editing = writes && editsText(takeaway.status);
  if (actions.length === 0 && !voting && !editing) return null;
  const voteHint = `takeaway-${takeaway.id}-vote-hint`;
  return (
    <div className="takeaways-actions">
      {actions.map((action) => (
        <button key={action} type="button" className={`btn ${action === "accept" ? "btn-primary" : "btn-secondary"}`} disabled={busy}
          data-testid={`takeaways-${action}-btn`} onClick={() => onAction(action)}>
          {t(ACTION_KEY[action])}
        </button>
      ))}
      {editing && (
        <button type="button" className="btn btn-secondary" disabled={busy} data-testid="takeaways-edit-btn" onClick={onEdit}>
          {t("takeaways.action.edit")}
        </button>
      )}
      {voting && (
        <div className="takeaways-vote" role="group" aria-label={t("takeaways.vote")} aria-describedby={voteHint}>
          <button type="button" className="btn btn-ghost" disabled={busy} data-testid="takeaways-helpful-btn" onClick={() => onVote(true)}>
            {t("takeaways.helpful")}
          </button>
          <button type="button" className="btn btn-ghost" disabled={busy} data-testid="takeaways-unhelpful-btn" onClick={() => onVote(false)}>
            {t("takeaways.unhelpful")}
          </button>
          <small id={voteHint} className="muted">{t("takeaways.voteHint")}</small>
        </div>
      )}
    </div>
  );
}

const utf8Length = (text: string) => new TextEncoder().encode(text.trim()).length;

/**
 * Confirms a status change and says what it does before it is made: accept
 * adds the lesson to new sessions' context, reject and retire are final. A
 * reason (optional, kept in the server's status trail) for reject and retire.
 */
function StatusDialog({ pending, busy, projectName, onCancel, onConfirm }: {
  pending: PendingAction | null; busy: boolean; projectName: (id: string) => string;
  onCancel: () => void; onConfirm: (reason: string) => void;
}) {
  const { t } = useI18n();
  const [reason, setReason] = useState("");
  useEffect(() => {
    if (!pending) setReason("");
  }, [pending]);
  const action = pending?.action ?? "accept";
  const withReason = action !== "accept";
  const tooLong = utf8Length(reason) > MAX_TAKEAWAY_REASON_BYTES;
  const project = pending?.takeaway.projectId ? projectName(pending.takeaway.projectId) : "";
  return (
    <ConfirmDialog open={pending !== null} title={t(CONFIRM_TITLE_KEY[action])} confirmLabel={t(ACTION_KEY[action])}
      cancelLabel={t("common.cancel")} danger={action !== "accept"} busy={busy} confirmDisabled={tooLong}
      onCancel={onCancel} onConfirm={() => onConfirm(reason)} data-testid="takeaways-confirm-dialog"
      confirmTestId="takeaways-confirm-btn" cancelTestId="takeaways-confirm-cancel-btn">
      {pending && <p className="takeaways-confirm-subject">{pending.takeaway.recommendation}</p>}
      <p data-testid="takeaways-confirm-consequence">
        {t(CONSEQUENCE_KEY[action], { project: project || t("takeaways.everyProject") })}
      </p>
      {withReason && (
        <Field id="takeaways-reason" label={t("takeaways.reason")} hint={t("takeaways.reasonHint")}
          error={tooLong ? t("takeaways.reasonTooLong", { max: MAX_TAKEAWAY_REASON_BYTES }) : undefined}>
          <TextArea id="takeaways-reason" rows={3} value={reason} aria-invalid={tooLong || undefined}
            data-testid="takeaways-reason-input" onChange={(event) => setReason(event.target.value)} />
        </Field>
      )}
    </ConfirmDialog>
  );
}

const LINE_PROBLEM_KEY: Readonly<Record<LineProblem, MessageKey>> = {
  length: "takeaways.edit.lineLength", characters: "takeaways.edit.lineCharacters", content: "takeaways.edit.lineContent",
};
const BODY_PROBLEM_KEY: Readonly<Record<BodyProblem, MessageKey>> = {
  length: "takeaways.edit.bodyLength", characters: "takeaways.edit.bodyCharacters",
};
const LIMITS = { min: MIN_TAKEAWAY_LINE, max: MAX_TAKEAWAY_LINE, content: MIN_TAKEAWAY_CONTENT, body: MAX_TAKEAWAY_BODY };

const textOfTakeaway = (takeaway: Takeaway | null): TakeawayText =>
  ({ trigger: takeaway?.trigger ?? "", recommendation: takeaway?.recommendation ?? "", body: takeaway?.body ?? "" });

const sameText = (a: TakeawayText, b: TakeawayText) => {
  const [left, right] = [normalizeTakeawayText(a), normalizeTakeawayText(b)];
  return left.trigger === right.trigger && left.recommendation === right.recommendation && left.body === right.body;
};

/**
 * Edits the text of a proposed takeaway: the recommendation, when it
 * applies, and what happened. The rules are checked as the owner types; the
 * server checks them again, and its refusal is shown here with the text kept.
 */
const EditDialog = observer(function EditDialog({ takeaway, store, onCancel, onConfirm }: {
  takeaway: Takeaway | null; store: TakeawaysStore; onCancel: () => void; onConfirm: (text: TakeawayText) => void;
}) {
  const { t } = useI18n();
  const [text, setText] = useState<TakeawayText>(() => textOfTakeaway(takeaway));
  useEffect(() => {
    setText(textOfTakeaway(takeaway));
  }, [takeaway]);
  const problems = takeawayTextProblems(text);
  const unchanged = sameText(text, textOfTakeaway(takeaway));
  const refusal = takeaway && store.editRefusal?.id === takeaway.id ? store.editRefusal : null;
  const set = (field: keyof TakeawayText) => (event: { target: { value: string } }) => setText((current) => ({ ...current, [field]: event.target.value }));
  const lineError = (problem: LineProblem | undefined) => (problem ? t(LINE_PROBLEM_KEY[problem], LIMITS) : undefined);
  return (
    <ConfirmDialog open={takeaway !== null} title={t("takeaways.edit.title")} confirmLabel={t("takeaways.edit.save")}
      cancelLabel={t("common.cancel")} busy={takeaway !== null && Boolean(store.busy[takeaway.id])}
      confirmDisabled={unchanged || Object.keys(problems).length > 0}
      onCancel={onCancel} onConfirm={() => onConfirm(text)} data-testid="takeaways-edit-dialog"
      confirmTestId="takeaways-edit-save-btn" cancelTestId="takeaways-edit-cancel-btn">
      <p data-testid="takeaways-edit-consequence">{t("takeaways.edit.consequence")}</p>
      {refusal && <Notice variant="error" data-testid="takeaways-edit-refused">{t("takeaways.edit.refused", { message: refusal.message })}</Notice>}
      <Field id="takeaways-edit-recommendation" label={t("takeaways.edit.recommendation")} error={lineError(problems.recommendation)}>
        <Input id="takeaways-edit-recommendation" value={text.recommendation} aria-invalid={problems.recommendation ? true : undefined}
          data-testid="takeaways-edit-recommendation-input" onChange={set("recommendation")} />
      </Field>
      <Field id="takeaways-edit-trigger" label={t("takeaways.edit.trigger")} hint={t("takeaways.edit.triggerHint")} error={lineError(problems.trigger)}>
        <Input id="takeaways-edit-trigger" value={text.trigger} aria-invalid={problems.trigger ? true : undefined}
          data-testid="takeaways-edit-trigger-input" onChange={set("trigger")} />
      </Field>
      <Field id="takeaways-edit-body" label={t("takeaways.edit.body")}
        error={problems.body ? t(BODY_PROBLEM_KEY[problems.body], LIMITS) : undefined}>
        <TextArea id="takeaways-edit-body" rows={5} value={text.body} aria-invalid={problems.body ? true : undefined}
          data-testid="takeaways-edit-body-input" onChange={set("body")} />
      </Field>
    </ConfirmDialog>
  );
});
