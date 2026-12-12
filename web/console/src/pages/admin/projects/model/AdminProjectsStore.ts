import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { ResourceStore } from "@/shared/lib";
import { listProjectSummaries, type ProjectSummary } from "@/entities/project";
import { EMPTY_PROJECT_FILTERS, filterProjects, sameProjectFilters, type ProjectFilters } from "./filters";

/** `/admin/projects`: every project with its access state. GET /v1/projects pages nothing, so filters and pages apply here. */
export class AdminProjectsStore {
  readonly projects: ResourceStore<ProjectSummary[]>;
  filters: ProjectFilters;
  shown = PAGE_SIZE;

  constructor(api: ApiClient, filters: ProjectFilters = EMPTY_PROJECT_FILTERS) {
    this.filters = filters;
    this.projects = new ResourceStore((signal) => listProjectSummaries(api, signal));
    makeAutoObservable(this, { projects: false }, { autoBind: true });
  }

  get matching(): ProjectSummary[] {
    return filterProjects(this.projects.value ?? [], this.filters);
  }

  get visible(): ProjectSummary[] {
    return this.matching.slice(0, this.shown);
  }

  get hasMore(): boolean {
    return this.matching.length > this.shown;
  }

  get filtered(): boolean {
    return !sameProjectFilters(this.filters, EMPTY_PROJECT_FILTERS);
  }

  load(): Promise<void> {
    return this.projects.load();
  }

  setFilters(filters: ProjectFilters) {
    if (sameProjectFilters(filters, this.filters)) return;
    this.filters = filters;
    this.shown = PAGE_SIZE;
  }

  showMore() {
    this.shown += PAGE_SIZE;
  }

  dispose() {
    this.projects.dispose();
  }
}
