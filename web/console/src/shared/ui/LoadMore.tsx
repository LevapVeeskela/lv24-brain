import type { HTMLAttributes } from "react";
import { useI18n } from "../i18n";
import { describeError } from "../api/errors";
import { formatNumber } from "../lib/format";
import { Button } from "./Button";
import { errorText } from "./ErrorState";

/**
 * List footer (offset paging): count shown, and "load more" while the server
 * has more. With `error` (a further page failed) it shows the mapped message
 * and a retry that loads that page again; the rows above stay.
 */
export function LoadMore({
  shown,
  hasMore,
  loading = false,
  onLoadMore,
  error = null,
  testId,
  className = "",
  ...props
}: HTMLAttributes<HTMLDivElement> & {
  shown: number;
  hasMore: boolean;
  loading?: boolean;
  onLoadMore: () => void;
  /** The failure of the last "load more" (`moreError` of OffsetListStore). */
  error?: unknown;
  /** Root test id; the button gets `<testId>-btn`, the error `<testId>-error` and its retry `<testId>-retry-btn`. */
  testId?: string;
}) {
  const { t, locale } = useI18n();
  const failure = error !== null && error !== undefined ? errorText(describeError(error)) : null;
  return (
    <div {...props} className={`load-more ${className}`.trim()} data-testid={testId}>
      <span className="muted" aria-live="polite">{t("common.shown", { count: formatNumber(shown, locale) })}</span>
      {failure ? (
        <span className="load-more-error" role="alert" data-testid={testId ? `${testId}-error` : undefined}>
          <span>{t(failure.title)}</span>
          <Button onClick={onLoadMore} loading={loading} data-testid={testId ? `${testId}-retry-btn` : undefined}>{t("errors.retry")}</Button>
        </span>
      ) : hasMore ? (
        <Button onClick={onLoadMore} loading={loading} data-testid={testId ? `${testId}-btn` : undefined}>
          {t("common.loadMore")}
        </Button>
      ) : (
        <span className="muted">{t("common.endOfList")}</span>
      )}
    </div>
  );
}

// The paging rule lives in shared/lib (the list store uses it too); kept exported here as before.
export { EMPTY_OFFSET_LIST, appendPage } from "../lib/paging";
export type { OffsetListState, OffsetPage } from "../lib/paging";
