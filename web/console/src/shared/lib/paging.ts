/**
 * A list page as the server returns it: `{ items }` for `limit` + `offset`
 * (the API has no cursors). `total` is used when a response carries one.
 */
export interface OffsetPage<Item> {
  items: readonly Item[];
  total?: number;
}

export interface OffsetListState<Item> {
  items: Item[];
  /** The `offset` of the next request: the rows loaded so far. */
  offset: number;
  hasMore: boolean;
}

export const EMPTY_OFFSET_LIST: OffsetListState<never> = { items: [], offset: 0, hasMore: true };

/**
 * Appends a server page requested with `limit = pageSize` and
 * `offset = state.offset`. With a `total` there are more rows while fewer are
 * loaded; without one, while the page came back full.
 */
export function appendPage<Item>(state: OffsetListState<Item>, page: OffsetPage<Item>, pageSize: number): OffsetListState<Item> {
  const items = [...state.items, ...page.items];
  const hasMore = page.total !== undefined ? items.length < page.total : page.items.length >= pageSize;
  return { items, offset: items.length, hasMore };
}
