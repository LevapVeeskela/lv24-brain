import type { HTMLAttributes } from "react";
import { useI18n } from "../i18n";
import { formatNumber } from "../lib/format";
import { Button } from "./Button";

/** List footer (offset paging): count shown, and "load more" while the server has more. */
export function LoadMore({
  shown,
  hasMore,
  loading = false,
  onLoadMore,
  testId,
  className = "",
  ...props
}: HTMLAttributes<HTMLDivElement> & {
  shown: number;
  hasMore: boolean;
  loading?: boolean;
  onLoadMore: () => void;
  /** Root test id; the button gets `<testId>-btn`. */
  testId?: string;
}) {
  const { t, locale } = useI18n();
  return (
    <div {...props} className={`load-more ${className}`.trim()} data-testid={testId}>
      <span className="muted" aria-live="polite">{t("common.shown", { count: formatNumber(shown, locale) })}</span>
      {hasMore ? (
        <Button onClick={onLoadMore} loading={loading} data-testid={testId ? `${testId}-btn` : undefined}>
          {t("common.loadMore")}
        </Button>
      ) : (
        <span className="muted">{t("common.endOfList")}</span>
      )}
    </div>
  );
}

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
