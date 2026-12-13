import { actionBound, computed, makeObservable, observable, observableRef, runInAction } from "mobx";
import { isAbort, isSessionChange, toLoadError } from "./loadError";
import type { OffsetPage } from "./paging";

/** One server page request: `limit` + `offset`, and the signal that cancels it. */
export interface PageRequest {
  limit: number;
  offset: number;
  signal: AbortSignal;
}

/**
 * Loads one page. Resolves the page or rejects with the error the page
 * should show (an ApiError from `expectData`, a NetworkError, a
 * SessionRetryError); an abort is not an error and is ignored.
 */
export type PageLoader<Item> = (request: PageRequest) => Promise<OffsetPage<Item>>;

/** What a list page renders: one of the four shared states. */
export type ListView = "loading" | "error" | "empty" | "filled";

export interface OffsetListOptions<Item> {
  /** Rows per server page (`PAGE_SIZE` from `@/shared/config` for every list). */
  pageSize: number;
  /** A row's stable identity: React keys, de-duplication, and the row operations. */
  keyOf: (item: Item) => string;
  /** `reload()` asks for the rows on screen again, up to this many pages. */
  maxReloadPages?: number;
}

const DEFAULT_MAX_RELOAD_PAGES = 3;

/**
 * A list with offset paging for one page instance (`usePageStore`). It knows
 * nothing about the session or the endpoint: the loader does the call.
 *
 * - `load()`: a new query (first load, a filter change, the retry of a failed
 *   first page): rows cleared, the loading view, the first page.
 * - `loadMore()`: the next page, appended; rows already shown (inserted by an
 *   action between pages) are skipped by key. A failure keeps the rows and
 *   sets `moreError` for the "load more" footer.
 * - `reload()`: refresh in place after an action elsewhere: the rows stay on
 *   screen (`refreshing`), as many rows as are loaded are asked for again (at
 *   most `maxReloadPages` pages) and replaced at once; a failure keeps the old
 *   rows and sets `refreshError`.
 * - `replace(key, row)`, `remove(key)`, `prepend(row)`: the result of an
 *   action on one row, without a reload.
 *
 * Each request cancels the one before it; `dispose()` cancels the one in
 * flight (the page unmounted), so a late answer never lands in a page that
 * is gone. Rows are held by reference (no deep observation): a row object
 * stays the object the loader returned.
 */
export class OffsetListStore<Item> {
  items: readonly Item[] = [];
  /** Server rows covered so far: the `offset` of the next page. */
  offset = 0;
  hasMore = true;
  /** `idle` until the first load starts; renders as loading, never as empty. */
  status: "idle" | "loading" | "ready" | "error" = "idle";
  loadingMore = false;
  refreshing = false;
  /** The first page failed: `ErrorState` with `load` as the retry. */
  error: unknown = null;
  /** A further page failed: the rows stay; `LoadMore` shows it with a retry. */
  moreError: unknown = null;
  /** A reload failed: the old rows stay; show it inline (for example a Notice). */
  refreshError: unknown = null;
  /**
   * `total` of the last page the list kept (never of a cancelled answer), or
   * null when the server sends none; `remove` and `prepend` keep it in step.
   */
  total: number | null = null;
  readonly #loader: PageLoader<Item>;
  readonly #options: Required<OffsetListOptions<Item>>;
  #controller: AbortController | null = null;

  constructor(loader: PageLoader<Item>, options: OffsetListOptions<Item>) {
    this.#loader = loader;
    this.#options = { maxReloadPages: DEFAULT_MAX_RELOAD_PAGES, ...options };
    makeObservable(this, {
      items: observableRef, offset: observable, hasMore: observable, status: observable,
      loadingMore: observable, refreshing: observable, error: observableRef, moreError: observableRef,
      refreshError: observableRef, total: observable, view: computed,
      load: actionBound, loadMore: actionBound, reload: actionBound, dispose: actionBound,
      replace: actionBound, remove: actionBound, prepend: actionBound, append: actionBound,
    });
  }

  get view(): ListView {
    if (this.status === "error") return "error";
    if (this.status !== "ready") return "loading";
    return this.items.length === 0 ? "empty" : "filled";
  }

  load(): Promise<void> {
    this.items = [];
    this.offset = 0;
    this.hasMore = true;
    this.status = "loading";
    this.error = null;
    this.moreError = null;
    this.refreshError = null;
    this.refreshing = false;
    this.loadingMore = false;
    this.total = null;
    return this.#request(this.#options.pageSize, 0, (page) => {
      this.#show(this.#unique(page.items, []), page.items.length, this.#hasMore(page, page.items.length, this.#options.pageSize));
      this.status = "ready";
    }, (failure) => {
      this.error = failure;
      this.status = "error";
    });
  }

  loadMore(): Promise<void> {
    if (this.status !== "ready" || this.loadingMore || this.refreshing || !this.hasMore) return Promise.resolve();
    this.loadingMore = true;
    this.moreError = null;
    const { pageSize } = this.#options;
    return this.#request(pageSize, this.offset, (page) => {
      const offset = this.offset + page.items.length;
      this.#show([...this.items, ...this.#unique(page.items, this.items)], offset, this.#hasMore(page, offset, pageSize));
      this.loadingMore = false;
    }, (failure) => {
      this.moreError = failure;
      this.loadingMore = false;
    });
  }

  reload(): Promise<void> {
    if (this.status !== "ready") return this.load();
    const { pageSize, maxReloadPages } = this.#options;
    const limit = Math.min(Math.max(this.offset, pageSize), pageSize * maxReloadPages);
    this.refreshing = true;
    this.refreshError = null;
    this.loadingMore = false;
    return this.#request(limit, 0, (page) => {
      this.#show(this.#unique(page.items, []), page.items.length, this.#hasMore(page, page.items.length, limit));
      this.refreshing = false;
    }, (failure) => {
      this.refreshError = failure;
      this.refreshing = false;
    });
  }

  /** Replaces the row with this key (after an edit). */
  replace(key: string, row: Item): void {
    this.items = this.items.map((item) => (this.#options.keyOf(item) === key ? row : item));
  }

  /** Removes the row with this key (after a delete); the next page starts one row earlier. */
  remove(key: string): void {
    const kept = this.items.filter((item) => this.#options.keyOf(item) !== key);
    if (kept.length === this.items.length) return;
    this.items = kept;
    this.offset = Math.max(0, this.offset - 1);
    if (this.total !== null) this.total = Math.max(0, this.total - 1);
  }

  /**
   * Adds a row created by an action at the top. It is a server row ahead of
   * the loaded ones, so the next page starts one row later; if it shows up
   * in a page anyway, the key check drops the copy.
   */
  prepend(row: Item): void {
    const key = this.#options.keyOf(row);
    const known = this.items.some((item) => this.#options.keyOf(item) === key);
    this.items = [row, ...this.items.filter((item) => this.#options.keyOf(item) !== key)];
    this.offset += 1;
    if (this.total !== null && !known) this.total += 1;
    if (this.status !== "ready") this.status = "ready";
  }

  /**
   * Adds rows fetched outside the paging at the end (for example events newer
   * than the last one shown, read with a cursor). Rows already shown are
   * skipped by key; the next page starts after the added rows. Returns how
   * many were added.
   */
  append(rows: readonly Item[]): number {
    const added = this.#unique(rows, this.items);
    if (added.length === 0) return 0;
    this.items = [...this.items, ...added];
    this.offset += added.length;
    if (this.status !== "ready") this.status = "ready";
    return added.length;
  }

  /** Cancels the request in flight; the store can load again afterwards. */
  dispose(): void {
    this.#controller?.abort();
    this.#controller = null;
    this.loadingMore = false;
    this.refreshing = false;
    if (this.status === "loading") this.status = "idle";
  }

  #show(items: readonly Item[], offset: number, hasMore: boolean): void {
    this.items = items;
    this.offset = offset;
    this.hasMore = hasMore;
  }

  /** With a `total`: more while fewer are covered; without: while the page came back full. */
  #hasMore(page: OffsetPage<Item>, covered: number, limit: number): boolean {
    return page.total !== undefined ? covered < page.total : page.items.length >= limit;
  }

  #unique(incoming: readonly Item[], shown: readonly Item[]): Item[] {
    const seen = new Set(shown.map(this.#options.keyOf));
    return incoming.filter((item) => {
      const key = this.#options.keyOf(item);
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    });
  }

  async #request(limit: number, offset: number, done: (page: OffsetPage<Item>) => void, failed: (error: unknown) => void): Promise<void> {
    this.#controller?.abort();
    const controller = new AbortController();
    this.#controller = controller;
    try {
      const page = await this.#loader({ limit, offset, signal: controller.signal });
      if (controller.signal.aborted) return;
      runInAction(() => {
        done(page);
        if (page.total !== undefined) this.total = page.total;
      });
    } catch (failure) {
      if (controller.signal.aborted || isAbort(failure) || isSessionChange(failure)) return;
      runInAction(() => failed(toLoadError(failure)));
    } finally {
      if (this.#controller === controller) this.#controller = null;
    }
  }
}
