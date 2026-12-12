import { useEffect } from "react";
import { observer } from "mobx-react-lite";
import { Link, useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, usePageStore } from "@/shared/lib";
import { EmptyState, ErrorState, Field, Input, LoadMore, Loading, PageHeader, Select, Table, type TableColumn } from "@/shared/ui";
import type { ProjectSummary } from "@/entities/project";
import { AdminProjectsStore } from "../model/AdminProjectsStore";
import { PROJECT_ACCESS_FILTERS, projectFiltersFromQuery, queryFromProjectFilters, type ProjectFilters } from "../model/filters";
import { ProjectAccessBadge } from "./ProjectAccessBadge";
import "./admin-projects.css";

const ROOT = routeById("admin-projects").testId;

/** Route `admin-projects`: every project with its access state. */
export const AdminProjectsPage = observer(function AdminProjectsPage() {
  const api = useApi();
  const { t } = useI18n();
  const [params, setParams] = useSearchParams();
  const query = params.toString();
  const store = usePageStore(() => new AdminProjectsStore(api, projectFiltersFromQuery(params)), []);
  useEffect(() => store.setFilters(projectFiltersFromQuery(new URLSearchParams(query))), [store, query]);
  const write = (filters: ProjectFilters) => {
    store.setFilters(filters);
    setParams(queryFromProjectFilters(filters), { replace: true });
  };
  const { projects } = store;
  return (
    <div className="page admin-projects-page" data-testid={ROOT}>
      <PageHeader title={t("adminProjects.title")} description={t("adminProjects.description")} />
      <ProjectFilterBar filters={store.filters} onChange={write} />
      <section className="admin-projects-results" aria-busy={projects.view === "loading"}>
        <p className="sr-only" role="status" data-testid="admin-projects-count">
          {projects.view === "ready" ? t("adminProjects.count", { count: store.matching.length }) : ""}
        </p>
        {projects.view === "loading" && <Loading label={t("common.loading")} data-testid="admin-projects-loading" />}
        {projects.view === "error" && <ErrorState error={projects.error} onRetry={store.load} data-testid="admin-projects-error" />}
        {projects.view === "ready" && store.matching.length === 0 && (store.filtered
          ? <EmptyState title={t("adminProjects.emptyFiltered")} data-testid="admin-projects-empty-filtered" />
          : <EmptyState title={t("adminProjects.empty")} hint={t("adminProjects.emptyHint")} data-testid="admin-projects-empty" />)}
        {projects.view === "ready" && store.matching.length > 0 && (
          <>
            <ProjectsTable rows={store.visible} />
            <LoadMore shown={store.visible.length} hasMore={store.hasMore} onLoadMore={store.showMore} testId="admin-projects-load-more" />
          </>
        )}
      </section>
    </div>
  );
});

function ProjectFilterBar({ filters, onChange }: { filters: ProjectFilters; onChange: (filters: ProjectFilters) => void }) {
  const { t } = useI18n();
  return (
    <form className="admin-projects-filters" role="search" aria-label={t("adminProjects.filters")} data-testid="admin-projects-filters"
      onSubmit={(event) => event.preventDefault()}>
      <Field id="admin-projects-search" label={t("adminProjects.filter.search")}>
        <Input id="admin-projects-search" type="search" value={filters.q} autoComplete="off" spellCheck={false} data-testid="admin-projects-search-input"
          onChange={(event) => onChange({ ...filters, q: event.target.value })} />
      </Field>
      <Field id="admin-projects-access" label={t("adminProjects.filter.access")}>
        <Select id="admin-projects-access" value={filters.access} data-testid="admin-projects-access-select"
          onChange={(event) => onChange({ ...filters, access: PROJECT_ACCESS_FILTERS.find((item) => item === event.target.value) ?? "" })}>
          <option value="">{t("adminProjects.filter.anyAccess")}</option>
          <option value="restricted">{t("adminProjects.access.restricted")}</option>
          <option value="open">{t("adminProjects.access.open")}</option>
        </Select>
      </Field>
    </form>
  );
}

function ProjectsTable({ rows }: { rows: readonly ProjectSummary[] }) {
  const { t, locale } = useI18n();
  const name = (row: ProjectSummary) => (
    <Link to={`/admin/projects/${encodeURIComponent(row.id)}`} data-testid="admin-projects-row-link"><bdi>{row.name}</bdi></Link>
  );
  const columns: TableColumn<ProjectSummary>[] = [
    { id: "name", header: t("adminProjects.column.name"), cell: name, hideInCard: true },
    { id: "id", header: t("adminProjects.column.id"), cell: (row) => <code>{row.id}</code> },
    { id: "access", header: t("adminProjects.column.access"), cell: (row) => <ProjectAccessBadge restricted={row.restricted} data-testid="admin-projects-row-access" /> },
    { id: "updated", header: t("adminProjects.column.updated"), cell: (row) => row.updatedAt ? formatDateTime(row.updatedAt, locale) : "—" },
  ];
  return <Table caption={t("adminProjects.caption")} columns={columns} rows={rows} rowKey={(row) => row.id} cardTitle={name} data-testid="admin-projects-table" />;
}
