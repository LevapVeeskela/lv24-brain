import { useRouteError } from "react-router";
import { ApiError, NetworkError } from "@/shared/api";
import { useI18n, type MessageKey } from "@/shared/i18n";
import { Button, ErrorState, Loading } from "@/shared/ui";

/** Messages browsers use when a lazily imported chunk cannot be fetched. */
const CHUNK_FAILURE = [
  /Failed to fetch dynamically imported module/i,
  /error loading dynamically imported module/i,
  /Importing a module script failed/i,
  /Unable to preload CSS/i,
];

/** A page chunk that failed to load (deploy replaced it, or the connection dropped). */
export function isChunkLoadError(error: unknown): boolean {
  return error instanceof Error && CHUNK_FAILURE.some((pattern) => pattern.test(error.message));
}

const reload = (): void => window.location.reload();

/**
 * Route-level failure. API and network failures use the shared error state;
 * a failed page chunk says the page could not be loaded; anything else (a
 * rendering bug) is "something went wrong on this page". All offer a reload.
 * On a page route it renders inside the shell, so navigation stays usable.
 */
export function RouteError() {
  const error = useRouteError();
  const { t } = useI18n();
  if (error instanceof ApiError || error instanceof NetworkError) {
    return (
      <div className="page">
        <ErrorState error={error} onRetry={reload} data-testid="app-route-error" />
      </div>
    );
  }
  const chunk = isChunkLoadError(error);
  const text: { title: MessageKey; hint: MessageKey } = chunk
    ? { title: "errors.chunk.title", hint: "errors.chunk.hint" }
    : { title: "errors.page.title", hint: "errors.page.hint" };
  return (
    <div className="page">
      <div className="error-state error-unknown" role="alert" data-testid="app-route-error"
        data-error-kind={chunk ? "chunk" : "page"}>
        <strong>{t(text.title)}</strong>
        <p>{t(text.hint)}</p>
        <div className="error-actions">
          <Button onClick={reload} data-testid="app-route-error-reload-btn">{t("errors.reload")}</Button>
        </div>
      </div>
    </div>
  );
}

/** Shown while the first route (and its lazy page) loads. */
export function RouteLoading() {
  const { t } = useI18n();
  return <Loading label={t("common.loading")} data-testid="app-route-loading" />;
}
