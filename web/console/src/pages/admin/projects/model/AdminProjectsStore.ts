import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore } from "@/shared/lib";
import { searchProjects, type ProjectSummary } from "@/entities/project";
import { EMPTY_PROJECT_FILTERS, matchesAccess, sameProjectFilters, type ProjectFilters } from "./filters";

/** The search follows this long after the last keystroke. */
export const PROJECT_SEARCH_DEBOUNCE_MS = 300;

/**
 * `/admin/projects`: every project with its access state. The server
 * searches (`q`) and pages (`limit`/`offset`, `total`); it has no access
 * filter, so with one set the whole search result is read once (on the
 * first page), filtered here and handed out in pages of the same size
 * (`total` is then the filtered count).
 */
export class AdminProjectsStore {
  readonly list: OffsetListStore<ProjectSummary>;
  filters: ProjectFilters;
  #debounce: ReturnType<typeof setTimeout> | undefined;
  /** The access-filtered matches the local pages are cut from; replaced by each first page. */
  #local: readonly ProjectSummary[] = [];

  constructor(api: ApiClient, filters: ProjectFilters = EMPTY_PROJECT_FILTERS) {
    this.filters = filters;
    this.list = new OffsetListStore(async ({ limit, offset, signal }) => {
      const { q, access } = this.filters;
      const search = q.trim() || undefined;
      if (!access) return searchProjects(api, { q: search, limit, offset }, signal);
      // A later page is cut from the matches the first page read; only a kept first page replaces them.
      const local = offset === 0
        ? (await searchProjects(api, { q: search }, signal)).items.filter((project) => matchesAccess(project, access))
        : this.#local;
      if (offset === 0 && !signal.aborted) this.#local = local;
      return { items: local.slice(offset, offset + limit), total: local.length };
    }, { pageSize: PAGE_SIZE, keyOf: (project) => project.id });
    makeAutoObservable(this, { list: false }, { autoBind: true });
  }

  /** The matches before paging, from the page the list kept; null before the first answer. */
  get total(): number | null {
    return this.list.total;
  }

  get filtered(): boolean {
    return !sameProjectFilters(this.filters, EMPTY_PROJECT_FILTERS);
  }

  load(): Promise<void> {
    clearTimeout(this.#debounce);
    return this.list.load();
  }

  setFilters(filters: ProjectFilters): Promise<void> {
    if (sameProjectFilters(filters, this.filters)) return Promise.resolve();
    this.filters = filters;
    return this.load();
  }

  /** The search text shows at once; the list follows after the last keystroke. */
  setSearch(q: string) {
    if (q === this.filters.q) return;
    this.filters = { ...this.filters, q };
    clearTimeout(this.#debounce);
    this.#debounce = setTimeout(() => void this.list.load(), PROJECT_SEARCH_DEBOUNCE_MS);
  }

  dispose() {
    clearTimeout(this.#debounce);
    this.list.dispose();
  }
}
