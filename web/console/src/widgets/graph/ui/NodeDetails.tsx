import { useEffect, useRef } from "react";
import { observer } from "mobx-react-lite";
import { Link } from "react-router";
import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatNumber } from "@/shared/lib";
import { Badge, Button } from "@/shared/ui";
import { detailPath, edgeTypeKey, kindMeta } from "../lib/kinds";
import { groupNeighbours, neighboursOf, type ModelNode } from "../model/graphModel";
import type { GraphStore } from "../model/GraphStore";
import { NodeShapeIcon } from "./NodeShapeIcon";

/** Relations listed per group before "and N more". */
export const MAX_GROUP_ITEMS = 100;

/** The kind of a node as text with its shape: colour is never the only cue. */
export function KindLabel({ kind }: { kind: string }) {
  const { t } = useI18n();
  const meta = kindMeta(kind);
  return (
    <span className="graph-kind-label">
      <NodeShapeIcon shape={meta.shape} colorToken={meta.colorToken} />
      {t(meta.labelKey)}
    </span>
  );
}

/** A project id shown with its name when the graph holds its project node. */
export function projectName(store: GraphStore, project: string): string {
  return store.model?.byId.get(`project:${project}`)?.label ?? project;
}

/**
 * Summary and relations of one node: shared by the side panel and the list
 * view. Picking a relation selects that node (and moves the camera there).
 */
export const NodeDetails = observer(function NodeDetails({ store, node, autoFocus = false, titleId, onPick }: {
  store: GraphStore; node: ModelNode; autoFocus?: boolean;
  /** Id of the title, for the region or dialog it labels. */
  titleId?: string;
  /** A relation was picked; default: select it and move the camera there. */
  onPick?: (node: ModelNode) => void;
}) {
  const { t, locale } = useI18n();
  const heading = useRef<HTMLHeadingElement>(null);
  const model = store.model;
  useEffect(() => {
    if (autoFocus) heading.current?.focus();
  }, [autoFocus, node]);
  if (!model) return null;
  const groups = groupNeighbours(neighboursOf(model, node));
  const link = detailPath(node.kind, node.id);
  return (
    <div className="graph-details" data-testid="graph-node-details">
      <h2 ref={heading} id={titleId} tabIndex={-1} className="graph-details-title" data-testid="graph-node-title">{node.label}</h2>
      <dl className="graph-facts">
        <dt>{t("graph.details.kind")}</dt>
        <dd><KindLabel kind={node.kind} /></dd>
        {node.project && <><dt>{t("graph.details.project")}</dt><dd>{projectName(store, node.project)}</dd></>}
        {node.ts && <><dt>{t("graph.details.time")}</dt><dd>{formatDateTime(node.ts, locale)}</dd></>}
        <dt>{t("graph.details.relationCount")}</dt>
        <dd>{formatNumber(node.degree, locale)}</dd>
      </dl>
      {node.superseded && (
        <p><Badge tone="warning" data-testid="graph-node-superseded">{t("graph.details.superseded")}</Badge></p>
      )}
      {link && (
        <p><Link className="btn btn-secondary" to={link} data-testid="graph-detail-link">{t("graph.details.open")}</Link></p>
      )}
      <h3 className="graph-details-subtitle">{t("graph.details.relations")}</h3>
      {groups.length === 0 && <p className="muted" data-testid="graph-node-no-relations">{t("graph.details.noRelations")}</p>}
      {groups.map((group) => {
        const typeKey = edgeTypeKey(group.type);
        const typeLabel = typeKey ? t(typeKey) : group.type;
        const shown = group.items.slice(0, MAX_GROUP_ITEMS);
        return (
          <section key={group.key} className="graph-relation-group" data-testid="graph-relation-group">
            <h4>{t(group.direction === "out" ? "graph.details.outgoing" : "graph.details.incoming", { type: typeLabel })}
              {" "}<span className="muted">({formatNumber(group.items.length, locale)})</span></h4>
            <ul>
              {shown.map((item) => (
                <li key={`${item.edge.index}`}>
                  <Button variant="link" className="graph-relation-btn" data-testid="graph-relation-btn"
                    onClick={() => (onPick ? onPick(item.node) : store.focus(item.node.index))}>{item.node.label}</Button>
                  {" "}<KindLabel kind={item.node.kind} />
                  {item.edge.pending && <>{" "}<Badge tone="info" data-testid="graph-relation-pending">{t("graph.details.pending")}</Badge></>}
                  {item.node.superseded && <>{" "}<Badge tone="warning">{t("graph.details.superseded")}</Badge></>}
                </li>
              ))}
            </ul>
            {group.items.length > shown.length && (
              <p className="muted">{t("graph.details.more", { count: group.items.length - shown.length })}</p>
            )}
          </section>
        );
      })}
    </div>
  );
});
