/**
 * The graph as `GET /v1/graph` sends it (docs/schemas/knowledge-graph.schema.json),
 * after validation at the boundary. Objects are open on the server side: keys
 * this console does not know are dropped here, unknown node kinds are kept.
 */

/** Node kinds the server can send (the schema's enum). */
export const GRAPH_NODE_KINDS = [
  "project", "note", "decision", "attempt", "handoff", "idea", "session", "takeaway", "tag", "user", "machine",
] as const;
export type KnownNodeKind = (typeof GRAPH_NODE_KINDS)[number];

/** Kinds the scope `me` can return (ideas stay on the machines; users and machines are admin scopes). */
export const MINE_KINDS: readonly KnownNodeKind[] = ["project", "note", "decision", "attempt", "handoff", "session", "takeaway", "tag"];
/** Kinds of the admin scopes: the same plus user and machine nodes. */
export const ADMIN_KINDS: readonly KnownNodeKind[] = [...MINE_KINDS, "user", "machine"];

export interface GraphNode {
  id: string;
  /** A known kind, or whatever a newer server sends (rendered as "other"). */
  kind: string;
  label: string;
  project?: string;
  /** RFC 3339 creation or start time. */
  ts?: string;
  /** Degree in the server's answer. */
  weight: number;
}

export type EdgeStatus = "accepted" | "pending";

export interface GraphEdge {
  from: string;
  to: string;
  type: string;
  status: EdgeStatus;
}

export interface GraphStats {
  nodes: number;
  edges: number;
  totalNodes?: number;
  cutEdges?: number;
  unavailableKinds: string[];
}

export interface GraphData {
  nodes: GraphNode[];
  edges: GraphEdge[];
  truncated: boolean;
  stats: GraphStats;
  /** The response body exactly as received (JSON export). */
  raw: string;
}
