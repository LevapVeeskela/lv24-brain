import { observer } from "mobx-react-lite";
import { Link } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { formatDateTime, formatRelativeTime, ownValue, usePageStore } from "@/shared/lib";
import {
  Badge, EmptyState, ErrorState, LoadMore, Loading, Notice, PageHeader, Table, type BadgeTone, type TableColumn, Isolated, slot,
} from "@/shared/ui";
import { isRecordKind, isSafeSegment } from "@/entities/record";
import { AccessStore, type AccessRow } from "../model/AccessStore";
import { groupAccessRows, type AccessGroup } from "../model/groups";
import "./access.css";

const ROOT = routeById("access").testId;

const ACTION: Record<string, { key: MessageKey; tone: BadgeTone }> = {
  read: { key: "access.action.read", tone: "warning" },
  list: { key: "access.action.list", tone: "info" },
  stream: { key: "access.action.stream", tone: "info" },
  write: { key: "access.action.write", tone: "danger" },
};

const KIND: Record<string, MessageKey> = {
  note: "access.kind.note", decision: "access.kind.decision", attempt: "access.kind.attempt", handoff: "access.kind.handoff",
  session: "access.kind.session", hook_health: "access.kind.hookHealth", graph: "access.kind.graph", takeaway: "access.kind.takeaway",
  proposal: "access.kind.proposal",
};

/** Where a row's entity opens in the console, when one item was read and it has a page. */
function entityPath(row: AccessRow): string | null {
  if (!row.entityId || !isSafeSegment(row.entityId)) return null;
  const id = encodeURIComponent(row.entityId);
  if (isRecordKind(row.entityKind)) return `/knowledge/${row.entityKind}/${id}`;
  if (row.entityKind === "session") return `/sessions/${id}`;
  return null;
}

/** Route `access`: reads of the caller's private data by administrators, as the server recorded them. */
export const AccessPage = observer(function AccessPage() {
  const api = useApi();
  const store = usePageStore(() => new AccessStore(api), []);
  const { t } = useI18n();
  const { list } = store;
  return (
    <div className="page access-page" data-testid={ROOT}>
      <PageHeader title={t("access.title")} description={t("access.description")} />
      <Notice variant="info" data-testid="access-explainer">
        <p>{t("access.explainer")}</p>
      </Notice>
      <section className="access-results" aria-busy={list.view === "loading"}>
        <p className="sr-only" role="status" data-testid="access-result-count">
          {list.view === "filled" || list.view === "empty"
            ? t("access.count", { rows: list.items.length, lines: groupAccessRows(list.items).length }) : ""}
        </p>
        {list.view === "loading" && <Loading label={t("common.loading")} data-testid="access-loading" />}
        {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="access-error" />}
        {list.view === "empty" && <EmptyState title={t("access.empty")} hint={t("access.emptyHint")} data-testid="access-empty" />}
        {list.view === "filled" && (
          <>
            <AccessTable rows={list.items} />
            <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
              onLoadMore={list.loadMore} testId="access-load-more" />
          </>
        )}
      </section>
    </div>
  );
});

function ActionBadge({ action }: { action: string }) {
  const { t } = useI18n();
  const meta = ownValue(ACTION, action);
  return <Badge tone={meta?.tone ?? "neutral"} data-testid="access-row-action" data-action={action}>{meta ? t(meta.key) : action}</Badge>;
}

function When({ at }: { at: string }) {
  const { locale } = useI18n();
  return <time dateTime={at} title={formatDateTime(at, locale)}>{formatRelativeTime(at, locale)}</time>;
}

/** The single rows of a line, newest first: time, action, request, items. */
function GroupRows({ group }: { group: AccessGroup }) {
  const { t, locale } = useI18n();
  return (
    <details className="access-group" data-testid="access-group">
      <summary data-testid="access-group-summary">{t("access.group.summary", { count: group.rows.length })}</summary>
      <ol className="access-group-rows">
        {group.rows.map((row) => (
          <li key={row.id} data-testid="access-group-row">
            <time dateTime={row.at}>{formatDateTime(row.at, locale)}</time> <ActionBadge action={row.action} /> <code className="small">{row.route}</code>
            {row.count > 1 && <span className="muted small"> {t("access.group.items", { count: row.count })}</span>}
          </li>
        ))}
      </ol>
    </details>
  );
}

/** The reader: display name with login, the login alone, or the id of a removed account. */
function Reader({ row }: { row: AccessRow }) {
  const { t } = useI18n();
  const { actorLogin: login, actorDisplayName: name } = row;
  if (!login && !name) return <span data-testid="access-row-actor">{t("access.actorRemoved", { id: row.actorId || "—" })}</span>;
  return (
    <span data-testid="access-row-actor">
      {name && login && name !== login
        ? <Isolated text={t("access.actorNamed", { name: slot(0), login: slot(1) })} values={[name, login]} />
        : <bdi>{name || login}</bdi>}
    </span>
  );
}

/** Items a line covers: the rows' counts summed (a list read counts each item it showed). */
const groupItems = (group: AccessGroup) => group.rows.reduce((sum, row) => sum + row.count, 0);

function AccessTable({ rows }: { rows: readonly AccessRow[] }) {
  const { t, locale } = useI18n();
  const groups = groupAccessRows(rows);
  const what = (group: AccessGroup) => {
    const row = group.newest;
    const kind = ownValue(KIND, row.entityKind);
    const label = kind ? t(kind) : row.entityKind;
    const path = entityPath(row);
    if (path) return <Link to={path} data-testid="access-row-link">{t("access.what.one", { kind: label, id: row.entityId })}</Link>;
    return <span>{row.entityId ? t("access.what.one", { kind: label, id: row.entityId }) : t("access.what.many", { kind: label, count: groupItems(group) })}</span>;
  };
  const when = (group: AccessGroup) => group.rows.length === 1
    ? <When at={group.newest.at} />
    : <span data-testid="access-group-range" title={t("access.group.range", { from: formatDateTime(group.oldest.at, locale), to: formatDateTime(group.newest.at, locale) })}>
        <When at={group.newest.at} /> <span className="muted small">{t("access.group.range", { from: formatDateTime(group.oldest.at, locale), to: formatDateTime(group.newest.at, locale) })}</span>
      </span>;
  const actions = (group: AccessGroup) => [...new Set(group.rows.map((row) => row.action))].map((action) => <ActionBadge key={action} action={action} />);
  const columns: TableColumn<AccessGroup>[] = [
    { id: "when", header: t("access.column.when"), cell: when },
    { id: "who", header: t("access.column.who"), cell: (group) => <Reader row={group.newest} /> },
    { id: "action", header: t("access.column.action"), cell: (group) => <span className="access-actions">{actions(group)}</span> },
    { id: "what", header: t("access.column.what"), cell: what },
    { id: "reason", header: t("access.column.reason"), cell: (group) => group.newest.reason
      ? <bdi data-testid="access-row-reason">{group.newest.reason}</bdi>
      : <span className="muted">{t(group.rows.some((row) => row.action === "read") ? "access.noReason" : "access.reasonNotAsked")}</span> },
    { id: "route", header: t("access.column.route"), cell: (group) => group.rows.length === 1
      ? <code className="small">{group.newest.route}</code>
      : <GroupRows group={group} /> },
  ];
  return <Table caption={t("access.caption")} columns={columns} rows={groups} rowKey={(group) => group.key} cardTitle={what} data-testid="access-table" />;
}
