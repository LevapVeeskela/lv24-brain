import { useEffect, useRef } from "react";
import { observer } from "mobx-react-lite";
import { useI18n } from "@/shared/i18n";
import { useGraphServices } from "../lib/services";
import type { GraphModel } from "../model/graphModel";
import type { GraphStore } from "../model/GraphStore";
import { GraphView } from "./GraphView";

/**
 * The WebGL canvas: one GraphView per model, disposed on unmount or when a
 * new answer arrives (worker terminated, renderer killed).
 */
export const GraphCanvas = observer(function GraphCanvas({ store, model }: { store: GraphStore; model: GraphModel }) {
  const { t } = useI18n();
  const container = useRef<HTMLDivElement>(null);
  const services = useGraphServices();
  useEffect(() => {
    const element = container.current;
    if (!element) return undefined;
    const view = new GraphView(store, model, element, services);
    view.start();
    return () => view.dispose();
  }, [store, model, services]);
  const label = t("graph.canvas.label", {
    nodes: model.nodes.length, edges: model.edges.length,
  });
  return (
    <div className="graph-canvas-wrap">
      {/* tabIndex -1: focus returns here when the side panel opened by a canvas click closes. */}
      {/* data-first-layout-ms: milliseconds from the layout start to its first drawing (live checks read it). */}
      <div ref={container} className="graph-canvas" role="img" aria-label={label} tabIndex={-1} data-testid="graph-canvas"
        data-first-layout-ms={store.firstLayoutMs ?? undefined} />
      {store.renderer === "pending" && (
        <p className="graph-canvas-status" role="status" data-testid="graph-renderer-loading">{t("graph.canvas.preparing")}</p>
      )}
      {store.renderer === "ready" && store.layout === "running" && store.firstLayoutMs === null && (
        <p className="graph-canvas-status" role="status" data-testid="graph-layout-running">{t("graph.canvas.layout")}</p>
      )}
    </div>
  );
});
