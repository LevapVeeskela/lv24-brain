import { useState } from "react";
import { observer } from "mobx-react-lite";
import { useI18n } from "@/shared/i18n";
import { Button, EmptyState } from "@/shared/ui";
import { MAX_MATCHES, type ModelNode } from "../model/graphModel";
import type { GraphStore } from "../model/GraphStore";
import { KindLabel, NodeDetails } from "./NodeDetails";

/**
 * The graph as a list: the phone layout and the accessible alternative on
 * every width. Without a selection it lists the search hits (or the most
 * connected nodes); picking one shows its relations grouped by type, and a
 * relation drills down. Every step is a button, so the keyboard reaches all.
 */
export const GraphNeighbourList = observer(function GraphNeighbourList({ store }: { store: GraphStore }) {
  const { t } = useI18n();
  const [trail, setTrail] = useState<number[]>([]);
  const selected = store.selectedNode;
  const model = store.model;
  if (!model) return null;

  const open = (node: ModelNode) => {
    // Read now: the updater runs at the next render, after focus() changed the selection.
    const from = store.selected;
    if (from !== null) setTrail((items) => [...items, from]);
    store.focus(node.index);
  };
  const back = () => {
    const previous = trail.at(-1);
    setTrail((items) => items.slice(0, -1));
    store.select(previous ?? null);
  };

  if (selected) {
    return (
      <section className="graph-list" aria-label={t("graph.list.label")} data-testid="graph-list">
        <Button variant="ghost" onClick={back} data-testid="graph-list-back-btn">
          {trail.length > 0 ? t("graph.list.back") : t("graph.list.toAll")}
        </Button>
        <NodeDetails store={store} node={selected} autoFocus onPick={open} />
      </section>
    );
  }

  const visible = store.visible;
  const rows = store.query.q.trim()
    ? store.matches
    : model.nodes.filter((node) => !visible || visible.has(node.index))
      .sort((a, b) => b.degree - a.degree || a.label.localeCompare(b.label)).slice(0, MAX_MATCHES);
  return (
    <section className="graph-list" aria-label={t("graph.list.label")} data-testid="graph-list">
      <p className="muted" data-testid="graph-list-hint">
        {store.query.q.trim()
          ? t("graph.list.matches", { count: rows.length })
          : t("graph.list.top", { count: rows.length })}
      </p>
      {rows.length === 0 && <EmptyState title={t("graph.list.none")} data-testid="graph-list-empty" />}
      <ul className="graph-list-rows">
        {rows.map((node) => (
          <li key={node.id}>
            <Button variant="link" onClick={() => open(node)} data-testid="graph-list-node-btn">{node.label}</Button>
            {" "}<KindLabel kind={node.kind} />
            {" "}<span className="muted">{t("graph.list.relations", { count: node.degree })}</span>
          </li>
        ))}
      </ul>
    </section>
  );
});
