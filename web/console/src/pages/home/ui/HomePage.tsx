import type { ReactNode } from "react";
import { observer } from "mobx-react-lite";
import { Link } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatList, ownValue, formatNumber, formatRelativeTime, usePageStore, type ResourceStore } from "@/shared/lib";
import { Badge, Card, EmptyState, ErrorState, Loading, Notice, PageHeader } from "@/shared/ui";
import { useSession } from "@/entities/session";
import { isSafeSegment, RECORD_KINDS, RecordLink, type RecordKind } from "@/entities/record";
import { HomeStore, type CaptureHealth, type MyStats, type HandoffOverview } from "../model/HomeStore";
import "./home.css";

const ROOT = routeById("home").testId;

export const HomePage = observer(function HomePage() {
  const api = useApi();
  const session = useSession();
  const userId = session.principal?.id ?? "";
  const store = usePageStore(() => new HomeStore(api, userId), [userId]);
  const { t } = useI18n();
  return (
    <div className="page home-page" data-testid={ROOT}>
      <PageHeader title={t("home.title")} description={t("home.description")} />
      <section className="home-counters" aria-label={t("home.counters")}>
        <CounterBlock store={store.stats} label={t("home.counter.sessions")} testId="home-counter-sessions" count={(stats) => stats.sessions} />
        <CounterBlock store={store.stats} label={t("home.counter.records")} testId="home-counter-records" count={(stats) => stats.recordsTotal}
          detail={(stats) => <RecordBreakdown stats={stats} />} />
        <CounterBlock store={store.stats} label={t("home.counter.takeaways")} testId="home-counter-takeaways" count={(stats) => stats.takeawaysProposed} />
      </section>
      <div className="home-grid">
        <Block title={t("home.sessions.title")} store={store.lastSessions} testId="home-sessions"
          empty={t("home.sessions.empty")} isEmpty={(value) => value.length === 0}
          render={(sessions) => <SessionList sessions={sessions} />} />
        <Block title={t("home.handoffs.title")} store={store.handoffs} testId="home-handoffs"
          empty={t("home.handoffs.empty")} isEmpty={(value) => value.items.length === 0}
          render={(handoffs) => <HandoffList handoffs={handoffs} />} />
        <Block title={t("home.capture.title")} store={store.capture} testId="home-capture"
          empty={t("home.capture.empty")} isEmpty={(value) => value.machines.length === 0}
          render={(health) => <CaptureList health={health} />}
          footer={<p className="muted home-gap" data-testid="home-capture-gaps">{t("home.capture.gaps")}</p>} />
      </div>
    </div>
  );
});

/** A block with its own loading, error, empty and filled states. */
const Block = observer(function Block<T>({ title, store, testId, empty, isEmpty, render, footer }: {
  title: string; store: ResourceStore<T>; testId: string; empty: string; isEmpty: (value: T) => boolean;
  render: (value: T) => ReactNode; footer?: ReactNode;
}) {
  const { t } = useI18n();
  const value = store.value;
  return (
    <Card className="home-block" data-testid={testId} aria-busy={store.view === "loading"}>
      <h2>{title}</h2>
      {store.view === "loading" && <Loading label={t("common.loading")} data-testid={`${testId}-loading`} />}
      {store.view === "error" && <ErrorState error={store.error} onRetry={store.reload} data-testid={`${testId}-error`} />}
      {store.view === "ready" && value !== null && (isEmpty(value)
        ? <EmptyState title={empty} data-testid={`${testId}-empty`} />
        : <div data-testid={`${testId}-filled`}>{render(value)}</div>)}
      {footer}
    </Card>
  );
}) as <T>(props: {
  title: string; store: ResourceStore<T>; testId: string; empty: string; isEmpty: (value: T) => boolean;
  render: (value: T) => ReactNode; footer?: ReactNode;
}) => ReactNode;

/** One counter of the viewer's stats, with the stats call's loading and error states. */
const CounterBlock = observer(function CounterBlock({ store, label, testId, count, detail }: {
  store: ResourceStore<MyStats>; label: string; testId: string; count: (stats: MyStats) => number; detail?: (stats: MyStats) => ReactNode;
}) {
  const { t, locale } = useI18n();
  const value = store.value;
  return (
    <Card className="home-counter" data-testid={testId} aria-busy={store.view === "loading"}>
      <span className="home-counter-label">{label}</span>
      {store.view === "loading" && <Loading label={t("common.loading")} data-testid={`${testId}-loading`} />}
      {store.view === "error" && <ErrorState error={store.error} onRetry={store.reload} data-testid={`${testId}-error`} />}
      {store.view === "ready" && value && (
        <>
          <strong className="home-counter-value" data-testid={`${testId}-value`}>{formatNumber(count(value), locale)}</strong>
          {detail?.(value)}
        </>
      )}
    </Card>
  );
});

const KIND_COUNT: Record<RecordKind, MessageKey> = {
  note: "home.count.notes",
  decision: "home.count.decisions",
  attempt: "home.count.attempts",
  handoff: "home.count.handoffs",
};

function RecordBreakdown({ stats }: { stats: MyStats }) {
  const { t, locale } = useI18n();
  const parts = RECORD_KINDS.filter((kind) => stats.records[kind] > 0).map((kind) => t(KIND_COUNT[kind], { count: stats.records[kind] }));
  if (parts.length === 0) return null;
  return <span className="muted small" data-testid="home-counter-records-breakdown">{formatList(parts, locale)}</span>;
}

type SessionRow = NonNullable<HomeStore["lastSessions"]["value"]>[number];

function SessionList({ sessions }: { sessions: readonly SessionRow[] }) {
  const { t, locale } = useI18n();
  return (
    <ul className="home-list">
      {sessions.map((item) => (
        <li key={item.id} className="home-list-item">
          <Link to={`/sessions/${encodeURIComponent(item.id ?? "")}`} data-testid="home-session-link">
            {item.projectId || t("home.sessions.noProject")}
          </Link>
          <span className="muted small">
            {formatList([item.harness ?? "", item.machine ?? "", item.startedAt ? formatRelativeTime(item.startedAt, locale) : ""], locale, "unit")}
          </span>
          {item.status && <Badge tone={item.status === "open" ? "info" : "neutral"} data-testid="home-session-status">{sessionStatusText(item.status, t)}</Badge>}
        </li>
      ))}
    </ul>
  );
}

function HandoffList({ handoffs }: { handoffs: HandoffOverview }) {
  const { t, locale } = useI18n();
  const { items, remaining, total } = handoffs;
  const shown = formatNumber(items.length, locale);
  return (
    <>
      <p className="muted home-gap" data-testid="home-handoffs-count">
        {total === null ? t("home.handoffs.shown", { shown }) : t("home.handoffs.of", { shown, total: formatNumber(total, locale) })}
      </p>
      {remaining.length > 0 && (
        <details className="home-more-projects">
          <summary data-testid="home-handoffs-more">{t("home.handoffs.more")}</summary>
          <ul className="home-list">
            {remaining.map(({ id, name }) => (
              <li key={id} className="home-list-item">
                {isSafeSegment(id)
                  ? <Link data-testid="home-project-handoffs-link" to={{ pathname: routeById("knowledge").path, search: new URLSearchParams({ project: id, kind: "handoff" }).toString() }}>{name}</Link>
                  : name}
              </li>
            ))}
          </ul>
        </details>
      )}
      <ul className="home-list">
        {items.map((item) => (
          <li key={item.projectId} className="home-list-item" data-testid="home-handoff-item">
            <span className="home-project">{item.projectName}</span>
            {item.failed && <span className="muted small">{t("home.handoffs.failed")}</span>}
            {!item.failed && !item.handoff && <span className="muted small">{t("home.handoffs.none")}</span>}
            {item.handoff && (
              <>
                <RecordLink kind="handoff" id={item.handoff.id} title={item.handoff.title} data-testid="home-handoff-link" />
                <span className="muted small">{formatRelativeTime(item.handoff.createdAt, locale)}</span>
              </>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}

function CaptureList({ health }: { health: CaptureHealth }) {
  const { t, locale } = useI18n();
  return (
    <>
      <ul className="home-list">
        {health.machines.map((machine) => (
          <li key={machine.id} className="home-list-item home-machine" data-testid="home-machine">
            <span className="home-project">{machine.name}</span>
            <Badge tone={machine.stale ? "warning" : "success"} data-testid="home-machine-state">
              {machine.stale ? t("home.capture.stale") : t("home.capture.reporting")}
            </Badge>
            <span className="muted small">
              {t("home.capture.seen", {
                seen: formatRelativeTime(machine.lastSeen, locale),
                event: machine.lastEventAt ? formatDateTime(machine.lastEventAt, locale) : t("home.capture.never"),
              })}
            </span>
            <span className="muted small">
              {machine.harnesses.length > 0
                ? t("home.capture.engineHarnesses", { version: machine.engineVersion || t("home.capture.unknownVersion"), harnesses: formatList(machine.harnesses, locale) })
                : t("home.capture.engine", { version: machine.engineVersion || t("home.capture.unknownVersion") })}
            </span>
          </li>
        ))}
      </ul>
      {health.staleAfterHours !== null && (
        <Notice variant="info">{t("home.capture.staleAfter", { hours: formatNumber(health.staleAfterHours, locale) })}</Notice>
      )}
    </>
  );
}

const SESSION_STATUS: Record<string, MessageKey> = {
  open: "home.sessionStatus.open",
  closed: "home.sessionStatus.closed",
  abandoned: "home.sessionStatus.abandoned",
};

/** A known session status through its message; an unknown one as the server wrote it. */
function sessionStatusText(status: string, t: ReturnType<typeof useI18n>["t"]): string {
  const key = ownValue(SESSION_STATUS, status);
  return key ? t(key) : status;
}
