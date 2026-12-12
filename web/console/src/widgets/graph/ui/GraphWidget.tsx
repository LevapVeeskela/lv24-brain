import { useEffect, useRef, useState } from "react";
import { observer } from "mobx-react-lite";
import { useI18n } from "@/shared/i18n";
import { useBreakpoint } from "@/shared/lib";
import { Button, EmptyState, ErrorState, Loading, Notice } from "@/shared/ui";
import { useGraphServices } from "../lib/services";
import type { GraphStore } from "../model/GraphStore";
import type { GraphQuery } from "../model/query";
import { GraphCanvas } from "./GraphCanvas";
import { GraphControls, GRAPH_FILTERS_ID } from "./GraphControls";
import { GraphLegend } from "./GraphLegend";
import { GraphNeighbourList } from "./GraphNeighbourList";
import { GraphSidePanel } from "./GraphSidePanel";
import "./graph.css";

export interface GraphWidgetProps {
  store: GraphStore;
  /** The filters changed; the page writes them into the URL. */
  onQueryChange: (query: GraphQuery) => void;
  /** The server asks for an access reason (admin scopes); the page opens its dialog. */
  onReasonRequired?: () => void;
}

/**
 * The graph with its filters, legend, side panel and list alternative, in the
 * four states of every page (loading, error, empty, filled). The canvas is
 * replaced by the list on phones (unless "show graph anyway"), on request,
 * and when WebGL is missing or its context is lost.
 */
export const GraphWidget = observer(function GraphWidget({ store, onQueryChange, onReasonRequired }: GraphWidgetProps) {
  const { t } = useI18n();
  const services = useGraphServices();
  // The WebGL probe runs after the first render (never during render or server rendering); `null` until then.
  const [webgl, setWebgl] = useState<boolean | null>(null);
  useEffect(() => setWebgl(services.webgl()), [services]);
  const phone = useBreakpoint() === "phone";
  const write = (apply: () => void) => {
    apply();
    onQueryChange(store.query);
  };
  const { graph } = store;
  const data = graph.value;
  const model = store.model;
  // A lost context keeps the canvas mounted: sigma restores it when the browser allows.
  const drawable = webgl === true && store.renderer !== "unavailable";
  const canvas = drawable && !store.listView && (!phone || store.graphOnPhone);
  // Until the probe answers, neither the canvas nor the list (no flash of the wrong one).
  const probing = webgl === null && !store.listView && !phone;
  const notice = store.notice;
  const writeUrl = useRef(onQueryChange);
  useEffect(() => {
    writeUrl.current = onQueryChange;
  });
  useEffect(() => {
    // The store cleared the project filter on its own: the URL follows, once.
    if (notice === "projectCleared") writeUrl.current(store.query);
  }, [notice, store]);

  return (
    <div className="graph-widget" data-testid="graph-widget">
      <GraphControls store={store} write={write} commit={() => onQueryChange(store.query)} canvas={canvas && model !== null && model.nodes.length > 0} phone={phone} />
      {graph.view === "loading" && <Loading label={t("graph.loading")} data-testid="graph-loading" />}
      {graph.view === "error" && store.reasonRequired && onReasonRequired && (
        <Notice variant="info" data-testid="graph-reason-required"
          action={<Button variant="primary" onClick={onReasonRequired} data-testid="graph-reason-btn">{t("graph.reason.give")}</Button>}>
          {t("graph.reason.required")}
        </Notice>
      )}
      {graph.view === "error" && !(store.reasonRequired && onReasonRequired) && (
        <ErrorState error={graph.error} onRetry={store.load} data-testid="graph-error" />
      )}
      {graph.view === "ready" && data && model && (
        <>
          {data.truncated && (
            <Notice variant="warning" data-testid="graph-truncated"
              action={<Button variant="link" onClick={() => document.getElementById(GRAPH_FILTERS_ID)?.focus()} data-testid="graph-truncated-filters-btn">
                {t("graph.truncated.action")}</Button>}>
              {t("graph.truncated.text", {
                shown: data.stats.nodes,
                total: data.stats.totalNodes ?? data.stats.nodes,
              })}
            </Notice>
          )}
          {webgl === false && (
            <Notice variant="info" data-testid="graph-webgl-unavailable"
              action={<Button onClick={() => setWebgl(services.webgl())} data-testid="graph-webgl-retry-btn">{t("graph.webgl.retry")}</Button>}>
              {t("graph.webgl.unavailable")}
            </Notice>
          )}
          {webgl === true && store.renderer === "unavailable" && (
            <Notice variant="warning" data-testid="graph-renderer-failed"
              action={<Button onClick={store.redraw} data-testid="graph-retry-draw-btn">{t("graph.webgl.redraw")}</Button>}>
              {t("graph.webgl.failed")}
            </Notice>
          )}
          {store.renderer === "lost" && (
            <Notice variant="warning" data-testid="graph-context-lost"
              action={<Button onClick={store.redraw} data-testid="graph-redraw-btn">{t("graph.webgl.redraw")}</Button>}>
              {t("graph.webgl.lost")}
            </Notice>
          )}
          {store.layout === "failed" && (
            <Notice variant="warning" data-testid="graph-layout-failed">
              {t(store.failedWithPositions ? "graph.layout.failedKept" : "graph.layout.failed")}
            </Notice>
          )}
          {store.notice === "projectCleared" && (
            <Notice variant="info" data-testid="graph-project-cleared"
              action={<Button variant="link" onClick={store.dismissNotice} data-testid="graph-project-cleared-dismiss-btn">{t("graph.panel.close")}</Button>}>
              {t("graph.notice.projectCleared")}
            </Notice>
          )}
          {model.nodes.length === 0 ? (
            <EmptyState title={t("graph.empty.title")} hint={t("graph.empty.hint")} data-testid="graph-empty" />
          ) : (
            <div className={`graph-body${canvas && store.selectedNode ? " graph-body-with-panel" : ""}`}>
              <div className="graph-main">
                {canvas ? <GraphCanvas store={store} model={model} /> : !probing && <GraphNeighbourList store={store} />}
              </div>
              {canvas && <GraphSidePanel store={store} />}
            </div>
          )}
          <GraphLegend store={store} />
        </>
      )}
    </div>
  );
});
