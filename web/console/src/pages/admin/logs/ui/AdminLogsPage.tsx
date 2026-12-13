import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { ApiError, useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { copyText, formatDateTime, formatNumber, usePageStore } from "@/shared/lib";
import { Button, EmptyState, ErrorState, Field, Input, Loading, Notice, PageHeader, Select } from "@/shared/ui";
import { LOG_LEVELS, MAX_LOG_QUERY_LENGTH, isLogLevel, type LogLine } from "../model/logLine";
import { LogsStore, MAX_LINES, logFiltersFromQuery, queryFromLogFilters, type GapCause, type LogEntry, type LogFilters } from "../model/LogsStore";
import type { EventSourceFactory, TailStatus } from "../model/LogTail";
import "./admin-logs.css";

const ROOT = routeById("admin-logs").testId;
const INVALID_ADDRESS = new ApiError(404, "not_found", "the address holds a log filter the server does not take");

const LEVEL_LABEL: Record<(typeof LOG_LEVELS)[number], MessageKey> = {
  debug: "adminLogs.level.debug", info: "adminLogs.level.info", warn: "adminLogs.level.warn", error: "adminLogs.level.error",
};
const TAIL_STATUS: Record<TailStatus, MessageKey> = {
  off: "adminLogs.tail.off", connecting: "adminLogs.tail.connecting", live: "adminLogs.tail.live",
  retrying: "adminLogs.tail.retrying", stopped: "adminLogs.tail.stopped", hidden: "adminLogs.tail.hidden",
};
/** Within this many pixels of the end the view counts as "at the bottom" and follows new lines. */
const BOTTOM_SLACK_PX = 24;
const GAP_TEXT: Record<GapCause, MessageKey> = { server: "adminLogs.gap", paused: "adminLogs.gapPaused" };

export interface AdminLogsPageProps {
  /** Tests pass a fake EventSource. */
  eventSource?: EventSourceFactory;
}

/** Route `admin-logs`: the server's recent log lines (redacted by the server), filters and a live tail. */
export const AdminLogsPage = observer(function AdminLogsPage({ eventSource }: AdminLogsPageProps) {
  const [params] = useSearchParams();
  const filters = logFiltersFromQuery(params);
  const { t } = useI18n();
  return (
    <div className="page admin-logs-page" data-testid={ROOT}>
      <PageHeader title={t("adminLogs.title")} description={t("adminLogs.description")} />
      {filters ? <LogsView initial={filters} eventSource={eventSource} /> : <ErrorState error={INVALID_ADDRESS} data-testid="admin-logs-invalid-address" />}
    </div>
  );
});

const LogsView = observer(function LogsView({ initial, eventSource }: { initial: LogFilters; eventSource?: EventSourceFactory }) {
  const api = useApi();
  const { t } = useI18n();
  const store = usePageStore(() => new LogsStore(api, initial, { factory: eventSource }), []);
  useEffect(() => store.setAnnouncer((count) => t("adminLogs.announce", { count })), [store, t]);
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  useEffect(() => {
    const next = logFiltersFromQuery(new URLSearchParams(query));
    if (next) void store.syncFrom(next);
  }, [store, query]);
  const write = (apply: () => void, replace = false) => {
    apply();
    if (!store.queryTooLong) setParams(queryFromLogFilters(store.filters), { replace });
  };
  return (
    <>
      <Notice variant="info" data-testid="admin-logs-explainer">{t("adminLogs.explainer")}</Notice>
      <Toolbar store={store} write={write} />
      <Lines store={store} />
    </>
  );
});

const Toolbar = observer(function Toolbar({ store, write }: { store: LogsStore; write: (apply: () => void, replace?: boolean) => void }) {
  const { t } = useI18n();
  const [copied, setCopied] = useState<"idle" | "copied" | "failed">("idle");
  const copy = async () => {
    // Read from the store at the click: the user gesture the clipboard needs.
    const ok = await copyText(store.text((missed, cause) => t(GAP_TEXT[cause], { count: missed })));
    setCopied(ok ? "copied" : "failed");
  };
  return (
    <form className="admin-logs-toolbar" role="search" aria-label={t("adminLogs.filters")} data-testid="admin-logs-filters"
      onSubmit={(event) => event.preventDefault()}>
      <Field id="admin-logs-level" label={t("adminLogs.filter.level")}>
        <Select id="admin-logs-level" value={store.filters.level} data-testid="admin-logs-level-select"
          onChange={(event) => { if (isLogLevel(event.target.value)) { const level = event.target.value; write(() => void store.setLevel(level)); } }}>
          {LOG_LEVELS.map((level) => <option key={level} value={level}>{t(LEVEL_LABEL[level])}</option>)}
        </Select>
      </Field>
      <Field id="admin-logs-q" label={t("adminLogs.filter.text")}
        error={store.queryTooLong ? t("adminLogs.filter.textTooLong", { max: MAX_LOG_QUERY_LENGTH }) : undefined}>
        <Input id="admin-logs-q" value={store.filters.q} autoComplete="off" spellCheck={false} data-testid="admin-logs-query-input"
          aria-invalid={store.queryTooLong || undefined} aria-describedby={store.queryTooLong ? "admin-logs-q-error" : undefined}
          onChange={(event) => write(() => store.setQuery(event.target.value), true)} />
      </Field>
      <div className="admin-logs-actions">
        {store.tailing
          ? <Button type="button" variant="secondary" data-testid="admin-logs-tail-stop-btn" onClick={store.stopTail}>{t("adminLogs.tail.stop")}</Button>
          : <Button type="button" variant="secondary" disabled={store.status !== "ready"} data-testid="admin-logs-tail-start-btn"
              onClick={store.startTail}>{t("adminLogs.tail.start")}</Button>}
        {store.tailing && (store.paused
          ? <Button type="button" variant="primary" data-testid="admin-logs-resume-btn" onClick={store.resume}>{t("adminLogs.resume")}</Button>
          : <Button type="button" variant="secondary" data-testid="admin-logs-pause-btn" onClick={store.pause}>{t("adminLogs.pause")}</Button>)}
        <Button type="button" variant="secondary" disabled={store.entries.length === 0} data-testid="admin-logs-copy-btn"
          onClick={() => void copy()}>
          {t("adminLogs.copy")}
        </Button>
        <span className="sr-only" role="status" aria-live="polite" data-testid="admin-logs-copy-status">
          {copied === "copied" ? t("common.copied") : copied === "failed" ? t("common.copyFailed") : ""}
        </span>
      </div>
      <p className="small muted admin-logs-status" data-testid="admin-logs-tail-status" data-status={store.tailStatus}>
        {t(TAIL_STATUS[store.tailStatus])}
      </p>
    </form>
  );
});

function Gap({ missed, cause }: { missed: number; cause: GapCause }) {
  const { t } = useI18n();
  return (
    <li className="admin-logs-gap" data-testid="admin-logs-gap" data-missed={missed} data-cause={cause}>
      {t(GAP_TEXT[cause], { count: missed })}
    </li>
  );
}

const entryView = (entry: LogEntry) =>
  entry.kind === "line" ? <Line key={entry.key} line={entry.line} /> : <Gap key={entry.key} missed={entry.missed} cause={entry.cause} />;

function Line({ line }: { line: LogLine }) {
  const { locale } = useI18n();
  return (
    <li className="admin-logs-line" data-level={line.level} data-testid="admin-logs-line">
      <time dateTime={line.time} className="admin-logs-time">{formatDateTime(line.time, locale)}</time>{" "}
      <span className="admin-logs-level">{line.level}</span>{" "}
      <span className="admin-logs-msg">{line.msg}</span>
      {line.attrs.map(([key, value]) => (
        <span key={key} className="admin-logs-attr"> <span className="muted">{key}=</span>{value}</span>
      ))}
    </li>
  );
}

const Lines = observer(function Lines({ store }: { store: LogsStore }) {
  const { t, locale } = useI18n();
  const box = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const entries = store.entries;
  useLayoutEffect(() => {
    const element = box.current;
    if (element && atBottom.current) element.scrollTop = element.scrollHeight;
  }, [entries]);
  const onScroll = () => {
    const element = box.current;
    if (element) atBottom.current = element.scrollHeight - element.scrollTop - element.clientHeight <= BOTTOM_SLACK_PX;
  };
  const showNew = () => {
    store.resume();
    atBottom.current = true;
  };
  return (
    <section className="admin-logs-results" aria-busy={store.status === "loading"}>
      <p className="sr-only" role="status" aria-live="polite" data-testid="admin-logs-announcement">{store.announcement}</p>
      {store.tailError !== null && <ErrorState error={store.tailError} onRetry={store.startTail} data-testid="admin-logs-tail-error" />}
      {store.status === "loading" && <Loading label={t("common.loading")} data-testid="admin-logs-loading" />}
      {store.status === "error" && <ErrorState error={store.error} onRetry={() => void store.load()} data-testid="admin-logs-error" />}
      {store.status === "ready" && (
        <>
          {store.olderAvailable && (
            <Button type="button" variant="secondary" disabled={store.loadingOlder || store.full} data-testid="admin-logs-older-btn"
              aria-describedby={store.full ? "admin-logs-older-full" : undefined} onClick={() => void store.loadOlder()}>{t("adminLogs.older")}</Button>
          )}
          {store.olderAvailable && store.full && (
            <p id="admin-logs-older-full" className="small muted" data-testid="admin-logs-older-full">
              {t("adminLogs.olderFull", { max: formatNumber(MAX_LINES, locale) })}
            </p>
          )}
          {store.trimmed > 0 && (
            <p className="small muted" data-testid="admin-logs-trimmed">
              {t("adminLogs.trimmed", { count: store.trimmed, max: formatNumber(MAX_LINES, locale) })}
            </p>
          )}
          {store.serverDropped > 0 && (
            <Notice variant="warning" data-testid="admin-logs-server-dropped">{t("adminLogs.serverDropped", { count: store.serverDropped })}</Notice>
          )}
          {store.restartedAt > 0 && (
            <Notice variant="warning" data-testid="admin-logs-restart-notice">
              {t("adminLogs.restarted", { time: formatDateTime(new Date(store.restartedAt).toISOString(), locale) })}{" "}
              <Button type="button" variant="ghost" data-testid="admin-logs-restart-dismiss-btn" onClick={store.dismissRestart}>
                {t("adminLogs.restartedDismiss")}
              </Button>
            </Notice>
          )}
          {entries.length === 0
            ? <EmptyState title={t("adminLogs.empty")} hint={t("adminLogs.emptyHint")} data-testid="admin-logs-empty" />
            : (
              <div ref={box} className="admin-logs-box" tabIndex={0} role="log" aria-live="off" aria-label={t("adminLogs.caption")}
                onScroll={onScroll} data-testid="admin-logs-box">
                <ol className="admin-logs-list">{entries.map(entryView)}</ol>
              </div>
            )}
          {store.paused && store.pendingCount > 0 && (
            <Button type="button" variant="primary" className="admin-logs-new" data-testid="admin-logs-new-lines-btn" onClick={showNew}>
              {t("adminLogs.newLines", { count: store.pendingCount })}
            </Button>
          )}
        </>
      )}
    </section>
  );
});
