import { RECORD_KIND_META, isRecordKind, recordPath, type RecordKind } from "@/entities/record";
import type { MessageKey } from "@/shared/i18n";
import { GRAPH_NODE_KINDS, type KnownNodeKind } from "../model/types";

/**
 * Node shapes the renderer draws; the legend repeats them. The four record
 * kinds and projects each have their own shape; the other kinds share these
 * five shapes and are told apart by colour, the legend, the side panel and
 * the list view (the renderer offers no more distinct shapes cheaply).
 */
export type NodeShape = "circle" | "square" | "diamond" | "triangle" | "bar";

/** Shapes of the record kinds: distinct, so a record's kind never depends on colour alone. */
const RECORD_SHAPES: Readonly<Record<RecordKind, NodeShape>> = {
  note: "circle", decision: "diamond", attempt: "triangle", handoff: "square",
};

export interface GraphKindMeta {
  labelKey: MessageKey;
  /** CSS custom property that colours the kind (resolved on the canvas container). */
  colorToken: `--${string}`;
  shape: NodeShape;
}

/**
 * Kinds that are not records (projects, sessions, takeaways, tags, ideas,
 * people) are graph-only; their colours are graph tokens (graph.css). Record
 * kinds take label and colour from entities/record.
 */
const OTHER_KIND_META: Readonly<Record<Exclude<KnownNodeKind, "note" | "decision" | "attempt" | "handoff">, GraphKindMeta>> = {
  project: { labelKey: "graph.kind.project", colorToken: "--graph-kind-project", shape: "bar" },
  session: { labelKey: "graph.kind.session", colorToken: "--graph-kind-session", shape: "diamond" },
  takeaway: { labelKey: "graph.kind.takeaway", colorToken: "--graph-kind-takeaway", shape: "triangle" },
  tag: { labelKey: "graph.kind.tag", colorToken: "--graph-kind-tag", shape: "circle" },
  idea: { labelKey: "graph.kind.idea", colorToken: "--graph-kind-idea", shape: "circle" },
  user: { labelKey: "graph.kind.user", colorToken: "--graph-kind-user", shape: "square" },
  machine: { labelKey: "graph.kind.machine", colorToken: "--graph-kind-machine", shape: "diamond" },
};

/** A kind this console does not know (a newer server). */
export const OTHER_KIND: GraphKindMeta = { labelKey: "graph.kind.other", colorToken: "--graph-kind-other", shape: "circle" };

export const isKnownKind = (kind: string): kind is KnownNodeKind => (GRAPH_NODE_KINDS as readonly string[]).includes(kind);

export function kindMeta(kind: string): GraphKindMeta {
  if (isRecordKind(kind)) {
    const meta = RECORD_KIND_META[kind];
    return { labelKey: meta.labelKey, colorToken: meta.colorToken, shape: RECORD_SHAPES[kind] };
  }
  if (isKnownKind(kind)) return OTHER_KIND_META[kind as keyof typeof OTHER_KIND_META];
  return OTHER_KIND;
}

/** The console page of a node, when it has one: records and sessions. */
export function detailPath(kind: string, id: string): string | null {
  if (isRecordKind(kind)) return recordPath(kind, id);
  if (kind === "session") return `/sessions/${encodeURIComponent(id)}`;
  return null;
}

/** Message key of an edge type; unknown types are shown as sent. */
export function edgeTypeKey(type: string): MessageKey | null {
  return Object.hasOwn(EDGE_TYPE_KEYS, type) ? EDGE_TYPE_KEYS[type] ?? null : null;
}

/** Structural edges (S3 §7), typed relations (relation kinds) and the admin people edges. */
const EDGE_TYPE_KEYS: Readonly<Record<string, MessageKey>> = {
  links: "graph.edge.links",
  written_in: "graph.edge.writtenIn",
  evidence: "graph.edge.evidence",
  in_project: "graph.edge.inProject",
  tagged: "graph.edge.tagged",
  owns: "graph.edge.owns",
  ran: "graph.edge.ran",
  relates_to: "graph.edge.relatesTo",
  supersedes: "graph.edge.supersedes",
  conflicts_with: "graph.edge.conflictsWith",
  compatible: "graph.edge.compatible",
  scoped: "graph.edge.scoped",
  depends_on: "graph.edge.dependsOn",
  implements: "graph.edge.implements",
  blocks: "graph.edge.blocks",
  evidences: "graph.edge.evidences",
  contradicts: "graph.edge.contradicts",
  not_conflict: "graph.edge.notConflict",
};

/** Number of community colours (graph.css defines `--graph-community-0` … `-11`). */
export const COMMUNITY_COLORS = 12;
