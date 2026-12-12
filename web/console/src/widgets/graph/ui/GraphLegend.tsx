import { observer } from "mobx-react-lite";
import { useI18n } from "@/shared/i18n";
import { formatNumber } from "@/shared/lib";
import type { GraphStore } from "../model/GraphStore";
import { KindLabel } from "./NodeDetails";

/** What colours, shapes, dashes and fading mean; also states the community colouring. */
export const GraphLegend = observer(function GraphLegend({ store }: { store: GraphStore }) {
  const { t, locale } = useI18n();
  const model = store.model;
  if (!model || model.nodes.length === 0) return null;
  const counts = new Map<string, number>();
  for (const node of model.nodes) counts.set(node.kind, (counts.get(node.kind) ?? 0) + 1);
  // A mark is explained only when this answer has it.
  const superseded = model.nodes.some((node) => node.superseded);
  const pending = model.edges.some((edge) => edge.pending);
  return (
    <section className="graph-legend" aria-label={t("graph.legend.label")} data-testid="graph-legend">
      <h2 className="graph-legend-title">{t("graph.legend.label")}</h2>
      <ul className="graph-legend-kinds">
        {model.kinds.map((kind) => (
          <li key={kind} data-testid="graph-legend-kind">
            <KindLabel kind={kind} /> <span className="muted">{formatNumber(counts.get(kind) ?? 0, locale)}</span>
          </li>
        ))}
      </ul>
      <ul className="graph-legend-marks">
        {pending && <li data-testid="graph-legend-pending"><span className="graph-mark-dashed" aria-hidden="true" /> {t("graph.legend.pending")}</li>}
        {superseded && (
          <li data-testid="graph-legend-superseded"><span className="graph-mark-faded" aria-hidden="true" /> {t("graph.legend.superseded")}</li>
        )}
        <li>{t("graph.legend.size")}</li>
        <li data-testid="graph-legend-shapes">{t("graph.legend.shapes")}</li>
        {store.communityColoring && store.communityCount > 0 && (
          <li data-testid="graph-legend-communities">
            {t("graph.legend.communities", { count: store.communityCount })}
          </li>
        )}
      </ul>
    </section>
  );
});
