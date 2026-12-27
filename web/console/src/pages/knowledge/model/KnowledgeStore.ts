import { makeAutoObservable } from "mobx";
import type { ApiClient } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { OffsetListStore, ResourceStore } from "@/shared/lib";
import {
  isRecordKind, isSafeSegment, listProjects, listRecords, searchRecords, type ProjectRef, type RecordKind, type Visibility,
} from "@/entities/record";

/**
 * Whose records the list reads. "mine": `createdBy=me`, so nothing of another
 * user is read; "all": everything the caller can read (for an admin, other
 * users' private records too, which the server audits).
 */
export type KnowledgeScope = "mine" | "all";

/** The filters of the knowledge page; they live here and are mirrored into the URL query. */
export interface KnowledgeFilters {
  /** Project id; empty: the first readable project (browse) or every project (search). */
  project: string;
  /** Record kind; empty: every kind (search only; browsing shows notes). */
  kind: RecordKind | "";
  /** Search text; empty: browse. */
  text: string;
  /** Only offered to a viewer who may read other users' private records; ignored for anyone else. */
  scope: KnowledgeScope;
}

export const EMPTY_FILTERS: KnowledgeFilters = { project: "", kind: "", text: "", scope: "mine" };
const BROWSE_DEFAULT_KIND: RecordKind = "note";
export const FILTER_DEBOUNCE_MS = 300;
/** The search route has no offset: "load more" asks for a longer list, up to this many hits. */
export const MAX_SEARCH_HITS = 200;

/** One row of the list: a browsed record or a search hit. */
export interface KnowledgeRow {
  key: string;
  /** A record kind, or a search-only kind (state, dump) that has no detail page. */
  kind: string;
  id: string;
  projectId: string;
  title: string;
  visibility: Visibility | null;
  createdBy: string;
  updatedAt: string;
  snippet: string;
  /** The server's support tier, when it graded the hit; empty in server mode today. */
  tier: string;
}

/** Filters read from the URL, or `invalid` when a value names nothing (the not-found state, no request). */
export type QueryFilters = { valid: true; filters: KnowledgeFilters } | { valid: false };

/**
 * Filters from the URL query (`project`, `kind`, `q`, `scope`). A project
 * that is empty, `.`, `..` (also percent-encoded) or has a slash, and a kind
 * that is not a record kind, make the address invalid.
 */
export function filtersFromQuery(params: URLSearchParams): QueryFilters {
  const project = params.get("project");
  const kind = params.get("kind");
  if (project !== null && !isSafeSegment(project)) return { valid: false };
  if (kind !== null && !isRecordKind(kind)) return { valid: false };
  return {
    valid: true,
    filters: { project: project ?? "", kind: kind ?? "", text: params.get("q") ?? "", scope: params.get("scope") === "all" ? "all" : "mine" },
  };
}

/** The URL query of the filters; empty and default values are left out. */
export function queryFromFilters(filters: KnowledgeFilters): Record<string, string> {
  const query: Record<string, string> = {};
  if (filters.project) query.project = filters.project;
  if (filters.kind) query.kind = filters.kind;
  if (filters.text) query.q = filters.text;
  if (filters.scope === "all") query.scope = "all";
  return query;
}

const sameFilters = (left: KnowledgeFilters, right: KnowledgeFilters) =>
  left.project === right.project && left.kind === right.kind && left.text === right.text && left.scope === right.scope;

export interface KnowledgeStoreOptions {
  /** The viewer may read other users' private records (records.read_others_private): the scope control applies. */
  readsOthersPrivate: boolean;
}

export class KnowledgeStore {
  filters: KnowledgeFilters;
  waitingForText = false;
  readonly projects: ResourceStore<ProjectRef[]>;
  readonly list: OffsetListStore<KnowledgeRow>;
  readonly readsOthersPrivate: boolean;
  #debounce: ReturnType<typeof setTimeout> | undefined;

  constructor(api: ApiClient, filters: KnowledgeFilters, { readsOthersPrivate }: KnowledgeStoreOptions = { readsOthersPrivate: false }) {
    this.filters = filters;
    this.readsOthersPrivate = readsOthersPrivate;
    this.projects = new ResourceStore((signal) => listProjects(api, signal));
    this.list = new OffsetListStore<KnowledgeRow>(({ limit, offset, signal }) => {
      if (this.projectUnavailable) return Promise.resolve({ items: [] });
      const { project, kind, text, mine } = this.query;
      if (text) {
        const wanted = Math.min(offset + limit, MAX_SEARCH_HITS);
        return searchRecords(api, { q: text, project: project || undefined, kind: kind || undefined, limit: wanted, signal })
          .then((hits) => ({
            items: hits.slice(offset).map(hitRow),
            total: hits.length < wanted || wanted >= MAX_SEARCH_HITS ? hits.length : undefined,
          }));
      }
      if (!project) return Promise.resolve({ items: [] });
      return listRecords(api, { project, kind: kind || BROWSE_DEFAULT_KIND, limit, offset, createdBy: mine ? "me" : undefined, signal })
        .then((records) => ({ items: records.map((record) => ({
          key: `${record.kind}:${record.id}`, kind: record.kind, id: record.id, projectId: record.projectId, title: record.title,
          visibility: record.visibility, createdBy: record.createdBy, updatedAt: record.updatedAt, snippet: "", tier: "",
        })) }));
    }, { pageSize: PAGE_SIZE, keyOf: (row) => row.key });
    makeAutoObservable(this, { projects: false, list: false, readsOthersPrivate: false }, { autoBind: true });
  }

  /** What the list shows: search or browse, with the project a browse falls back to. */
  get query(): { mode: "search" | "browse"; project: string; kind: RecordKind | ""; text: string; mine: boolean } {
    const text = this.filters.text.trim();
    if (text) return { mode: "search", project: this.filters.project, kind: this.filters.kind, text, mine: false };
    const mine = this.readsOthersPrivate && this.filters.scope === "mine";
    const project = this.filters.project || this.projects.value?.[0]?.id || "";
    return { mode: "browse", project, kind: this.filters.kind || BROWSE_DEFAULT_KIND, text: "", mine };
  }

  /** A stale link must never turn into a broader search or a different project. */
  get projectUnavailable(): boolean {
    const { project } = this.filters;
    return !!project && this.projects.view === "ready" && !this.projects.value?.some(({ id }) => id === project);
  }

  /** The console deliberately omits createdBy during search, even if the
   * previous browse was restricted to the viewer's own records. */
  get readsAudited(): boolean {
    return this.readsOthersPrivate && !this.projectUnavailable && !this.query.mine;
  }

  /** Project names for rows that carry only the id (search hits). */
  projectName(id: string): string {
    return this.projects.value?.find((project) => project.id === id)?.name ?? id;
  }

  /** Projects first (the browse needs one), then the list. */
  async load(): Promise<void> {
    await this.projects.load();
    if (!this.waitingForText && this.projects.view === "ready") await this.list.load();
  }

  setProject(project: string): Promise<void> {
    this.filters = { ...this.filters, project };
    return this.applyFilters();
  }

  setKind(kind: RecordKind | ""): Promise<void> {
    this.filters = { ...this.filters, kind };
    return this.applyFilters();
  }

  setScope(scope: KnowledgeScope): Promise<void> {
    if (!this.readsOthersPrivate || this.query.mode === "search") return Promise.resolve();
    this.filters = { ...this.filters, scope };
    return this.applyFilters();
  }

  /** The text shows at once; the list follows 300 ms after the last keystroke. */
  setText(text: string) {
    this.filters = { ...this.filters, text };
    clearTimeout(this.#debounce);
    // Hide the previous rows immediately. In particular, search hits must
    // never appear below a restored “Mine” filter while the timer runs.
    this.waitingForText = true;
    this.#debounce = setTimeout(this.applyFilters, FILTER_DEBOUNCE_MS);
  }

  /** The URL changed under the page (back, forward, a link): take its filters. */
  syncFrom(filters: KnowledgeFilters): Promise<void> {
    if (sameFilters(filters, this.filters)) return Promise.resolve();
    // An address can restore a different browse scope without changing the
    // search. Remember it for later without repeating an audited request.
    const scopeOnly = sameFilters(filters, { ...this.filters, scope: filters.scope });
    this.filters = filters;
    if (scopeOnly && (this.query.mode === "search" || !this.readsOthersPrivate)) return Promise.resolve();
    return this.applyFilters();
  }

  dispose() {
    clearTimeout(this.#debounce);
    this.projects.dispose();
    this.list.dispose();
  }

  /** Reloads the list at once; the promise settles when this load (or its cancellation) is done. */
  applyFilters(): Promise<void> {
    clearTimeout(this.#debounce);
    this.waitingForText = false;
    return this.projects.view === "ready" ? this.list.load() : Promise.resolve();
  }
}

function hitRow(hit: { id: string; projectId: string; kind: string; title: string; snippet: string; tier: string }): KnowledgeRow {
  return {
    key: `${hit.kind}:${hit.id}`, kind: hit.kind, id: hit.id, projectId: hit.projectId, title: hit.title,
    visibility: null, createdBy: "", updatedAt: "", snippet: hit.snippet, tier: hit.tier,
  };
}
