import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore } from "@/shared/lib";
import { searchProjects, type ProjectSummary } from "@/entities/project";
import { EMPTY_PROJECT_FILTERS, sameProjectFilters, type ProjectFilters } from "./filters";

/** The search follows this long after the last keystroke. */
export const PROJECT_SEARCH_DEBOUNCE_MS = 300;

/**
 * `/admin/projects`: every project with its access state. The server
 * searches (`q`), filters (`access`) and pages (`limit`/`offset`); `total`
 * is the number of matches before paging.
 */
export class AdminProjectsStore {
  readonly list: OffsetListStore<ProjectSummary>;
  filters: ProjectFilters;
  #debounce: ReturnType<typeof setTimeout> | undefined;

  constructor(api: ApiClient, filters: ProjectFilters = EMPTY_PROJECT_FILTERS) {
    this.filters = filters;
    this.list = new OffsetListStore(async ({ limit, offset, signal }) => {
      const { q, access } = this.filters;
      return searchProjects(api, { q: q.trim() || undefined, access: access || undefined, limit, offset }, signal);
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
