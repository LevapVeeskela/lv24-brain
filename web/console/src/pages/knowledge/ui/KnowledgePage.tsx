import { useEffect } from "react";
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatRelativeTime, usePageStore } from "@/shared/lib";
import {
  EmptyState, ErrorState, Field, Input, LoadMore, Loading, Notice, PageHeader, Select, Table, type TableColumn,
} from "@/shared/ui";
import { useSession } from "@/entities/session";
import {
  KindBadge, RECORD_KINDS, RECORD_KIND_META, RecordLink, VISIBILITIES, VISIBILITY_META, VisibilityBadge, isRecordKind,
} from "@/entities/record";
import {
  KnowledgeStore, filtersFromQuery, queryFromFilters, type KnowledgeFilters, type KnowledgeRow, type KnowledgeScope,
} from "../model/KnowledgeStore";
import { INVALID_ADDRESS } from "../model/address";
import "./knowledge.css";

const ROOT = routeById("knowledge").testId;


export const KnowledgePage = observer(function KnowledgePage() {
  const [params] = useSearchParams();
  const { t } = useI18n();
  const session = useSession();
  const parsed = filtersFromQuery(params);
  return (
    <div className="page knowledge-page" data-testid={ROOT}>
      <PageHeader title={t("knowledge.title")} description={parsed.valid ? t("knowledge.description") : undefined} />
      {!parsed.valid ? <ErrorState error={INVALID_ADDRESS} data-testid="knowledge-invalid-address" />
        : !session.principal ? <Loading label={t("common.loading")} data-testid="knowledge-loading" />
        : <KnowledgeBrowse initial={parsed.filters} readsOthersPrivate={session.principal.capabilities.includes("records.read_others_private")} />}
    </div>
  );
});

const KnowledgeBrowse = observer(function KnowledgeBrowse({ initial, readsOthersPrivate }: {
  initial: KnowledgeFilters; readsOthersPrivate: boolean;
}) {
  const api = useApi();
  const [params, setParams] = useSearchParams();
  const store = usePageStore(() => new KnowledgeStore(api, initial, { readsOthersPrivate }), [readsOthersPrivate]);
  const { t } = useI18n();
  const query = params.toString();
  // Back, forward or a link changed the query: the store takes it (a no-op for its own writes).
  useEffect(() => {
    const parsed = filtersFromQuery(new URLSearchParams(query));
    if (parsed.valid) void store.syncFrom(parsed.filters);
  }, [store, query]);
  /** A filter change is a history entry; typing replaces the current one. */
  const write = (apply: () => void, replace = false) => {
    apply();
    setParams(queryFromFilters(store.filters), { replace });
  };
  return (
    <>
      <KnowledgeFilterBar store={store} write={write} />
      {store.readsAudited && <Notice variant="warning" data-testid="knowledge-audit-notice">{t("knowledge.auditNotice")}</Notice>}
      <KnowledgeResults store={store} />
    </>
  );
});

const KnowledgeFilterBar = observer(function KnowledgeFilterBar({ store, write }: {
  store: KnowledgeStore; write: (apply: () => void, replace?: boolean) => void;
}) {
  const { t } = useI18n();
  const { filters, query } = store;
  const searching = query.mode === "search";
  const projects = store.projects.value ?? [];
  return (
    <form className="knowledge-filters" role="search" aria-label={t("knowledge.filters")} data-testid="knowledge-filters"
      onSubmit={(event) => event.preventDefault()}>
      <Field id="knowledge-search" label={t("knowledge.search")} className="knowledge-filter-text">
        <Input id="knowledge-search" type="search" value={filters.text} autoComplete="off" data-testid="knowledge-search-input"
          placeholder={t("knowledge.searchPlaceholder")} onChange={(event) => write(() => store.setText(event.target.value), true)} />
      </Field>
      <Field id="knowledge-project" label={t("knowledge.project")}>
        <Select id="knowledge-project" value={query.project} data-testid="knowledge-project-select"
          disabled={projects.length === 0 && !(store.projectUnavailable && searching)} onChange={(event) => write(() => store.setProject(event.target.value))}>
          {query.project && store.projects.view !== "ready" && <option disabled value={query.project}>{query.project}</option>}
          {store.projectUnavailable && <option disabled value={query.project}>{t("knowledge.projectUnavailable", { project: query.project })}</option>}
          {searching && <option value="">{t("knowledge.allProjects")}</option>}
          {projects.map((project) => <option key={project.id} value={project.id}>{project.name}</option>)}
        </Select>
      </Field>
      <Field id="knowledge-kind" label={t("knowledge.kind")}>
        <Select id="knowledge-kind" value={searching ? filters.kind : query.kind} data-testid="knowledge-kind-select"
          onChange={(event) => write(() => store.setKind(isRecordKind(event.target.value) ? event.target.value : ""))}>
          {searching && <option value="">{t("knowledge.allKinds")}</option>}
          {RECORD_KINDS.map((kind) => <option key={kind} value={kind}>{t(RECORD_KIND_META[kind].pluralKey)}</option>)}
        </Select>
      </Field>
      {searching && !store.projectUnavailable && (
        <p className="knowledge-search-scope" role="status" data-testid="knowledge-search-scope">
          {t("knowledge.scopeSearchHint")} {store.readsOthersPrivate && t("knowledge.scopeRestore")}
        </p>
      )}
      {!searching && store.readsOthersPrivate && (
        <Field id="knowledge-scope" label={t("knowledge.scope")}>
          <Select id="knowledge-scope" value={filters.scope} data-testid="knowledge-scope-select"
            onChange={(event) => write(() => store.setScope(event.target.value === "all" ? "all" : "mine" satisfies KnowledgeScope))}>
            <option value="mine">{t("knowledge.scope.mine")}</option>
            <option value="all">{t("knowledge.scope.all")}</option>
          </Select>
        </Field>
      )}
    </form>
  );
});

const KnowledgeResults = observer(function KnowledgeResults({ store }: { store: KnowledgeStore }) {
  const { t } = useI18n();
  const { list, projects, query } = store;
  if (projects.view === "error") return <ErrorState error={projects.error} onRetry={store.load} data-testid="knowledge-projects-error" />;
  if (projects.view === "loading") return <Loading label={t("common.loading")} data-testid="knowledge-loading" />;
  if (store.projectUnavailable) {
    return <EmptyState title={t("knowledge.projectUnavailable", { project: query.project })}
      hint={t(!query.text && !projects.value?.length ? "knowledge.noProjectsHint" : "knowledge.chooseProject")} data-testid="knowledge-project-unavailable" />;
  }
  if (store.waitingForText) return <Loading label={t("common.loading")} data-testid="knowledge-list-loading" />;
  if (query.mode === "browse" && (projects.value ?? []).length === 0) {
    return <EmptyState title={t("knowledge.noProjects")} hint={t("knowledge.noProjectsHint")} data-testid="knowledge-no-projects" />;
  }
  const searching = query.mode === "search";
  const settled = list.view === "filled" || list.view === "empty";
  return (
    <section className="knowledge-results" aria-busy={list.view === "loading"}>
      <p className="sr-only" role="status" data-testid="knowledge-result-count">
        {settled ? t(searching ? "knowledge.hitCount" : "knowledge.recordCount", { count: list.items.length }) : ""}
      </p>
      {searching && <SearchTierNote rows={list.items} />}
      {list.view === "loading" && <Loading label={t("common.loading")} data-testid="knowledge-list-loading" />}
      {list.view === "error" && <ErrorState error={list.error} onRetry={list.load} data-testid="knowledge-list-error" />}
      {list.view === "empty" && (searching
        ? <EmptyState title={t("knowledge.noResults", { text: query.text })} hint={t("knowledge.noResultsHint")} data-testid="knowledge-no-results" />
        : <EmptyState title={t(query.mine ? "knowledge.emptyMine" : "knowledge.empty")} hint={t("knowledge.emptyHint")} data-testid="knowledge-empty" />)}
      {list.view === "filled" && (
        <>
          <KnowledgeTable store={store} rows={list.items} searching={searching} />
          <LoadMore shown={list.items.length} hasMore={list.hasMore} loading={list.loadingMore} error={list.moreError}
            onLoadMore={list.loadMore} testId="knowledge-load-more" />
          {!searching && <VisibilityLegend />}
        </>
      )}
    </section>
  );
});

/** What each visibility means, as visible text under the list (the badges carry only the label). */
function VisibilityLegend() {
  const { t } = useI18n();
  return (
    <section className="knowledge-legend" aria-label={t("knowledge.visibilityLegend")} data-testid="knowledge-visibility-legend">
      <h2>{t("knowledge.visibilityLegend")}</h2>
      <dl>
        {VISIBILITIES.map((visibility) => (
          <div key={visibility} className="knowledge-legend-row">
            <dt><VisibilityBadge visibility={visibility} /></dt>
            <dd>{t(VISIBILITY_META[visibility].meaningKey)}</dd>
          </div>
        ))}
      </dl>
    </section>
  );
}

/** The server ranks; the console only shows the support tier when the server graded the hits. */
function SearchTierNote({ rows }: { rows: readonly KnowledgeRow[] }) {
  const { t } = useI18n();
  if (rows.length === 0 || rows.some((row) => row.tier)) return null;
  return <Notice variant="info" data-testid="knowledge-search-tier-note">{t("knowledge.tierNotGraded")}</Notice>;
}

const KnowledgeTable = observer(function KnowledgeTable({ store, rows, searching }: { store: KnowledgeStore; rows: readonly KnowledgeRow[]; searching: boolean }) {
  const { t, locale } = useI18n();
  const session = useSession();
  const me = session.principal?.id ?? "";
  const title = (row: KnowledgeRow) => isRecordKind(row.kind)
    ? <RecordLink kind={row.kind} id={row.id} title={row.title} data-testid="knowledge-record-link" />
    : <span>{row.title || row.id}</span>;
  const kind = (row: KnowledgeRow) => isRecordKind(row.kind) ? <KindBadge kind={row.kind} /> : <span className="muted">{row.kind}</span>;
  const columns: TableColumn<KnowledgeRow>[] = searching
    ? [
      { id: "title", header: t("knowledge.column.title"), cell: title, hideInCard: true },
      { id: "kind", header: t("knowledge.column.kind"), cell: kind },
      { id: "project", header: t("knowledge.column.project"), cell: (row) => store.projectName(row.projectId) },
      { id: "snippet", header: t("knowledge.column.snippet"), cell: (row) => <span className="knowledge-snippet">{row.snippet}</span> },
      ...(rows.some((row) => row.tier) ? [{ id: "tier", header: t("knowledge.column.tier"), cell: (row: KnowledgeRow) => row.tier || "—" }] : []),
    ]
    : [
      { id: "title", header: t("knowledge.column.title"), cell: title, hideInCard: true },
      { id: "kind", header: t("knowledge.column.kind"), cell: kind },
      { id: "visibility", header: t("knowledge.column.visibility"), cell: (row) => row.visibility && <VisibilityBadge visibility={row.visibility} /> },
      { id: "owner", header: t("knowledge.column.owner"), cell: (row) => ownerText(row.createdBy, me, t) },
      { id: "updated", header: t("knowledge.column.updated"), cell: (row) => formatRelativeTime(row.updatedAt, locale) },
    ];
  return (
    <Table caption={searching ? t("knowledge.resultsCaption") : t("knowledge.listCaption")} columns={columns} rows={rows}
      rowKey={(row) => row.key} cardTitle={title} data-testid={searching ? "knowledge-results-table" : "knowledge-list-table"} />
  );
});

function ownerText(createdBy: string, me: string, t: ReturnType<typeof useI18n>["t"]): string {
  if (!createdBy) return t("knowledge.owner.none");
  return createdBy === me ? t("knowledge.owner.you") : t("knowledge.owner.other");
}
