import type { AccessPrincipal } from "@/shared/config";

/** The four knowledge record kinds the server stores (S4 §5). */
export const RECORD_KINDS = ["note", "decision", "attempt", "handoff"] as const;
export type RecordKind = (typeof RECORD_KINDS)[number];

/** Who may read a record (S4 §5); values as the server sends them. */
export const VISIBILITIES = ["private", "project", "org"] as const;
export type Visibility = (typeof VISIBILITIES)[number];

/** How a record came to be, as far as the server knows it. */
export interface RecordProvenance {
  /** human, agent, connector or import; empty means a human write. */
  origin: string;
  reviewed: boolean;
  /** verified, stated or inferred; empty means unknown. */
  trust: string;
  /** The harness session that wrote the record (the server's session id), when known. */
  session: string;
  harness: string;
}

/** Where an imported or connector record came from. */
export interface RecordSource {
  url: string;
  session: string;
  connectionId: string;
  externalId: string;
}

/** One labelled text field of a kind (decision context, attempt result, …). */
export interface RecordField {
  /** i18n key of the label. */
  labelKey: RecordFieldLabel;
  text: string;
}

/** One labelled list field (decision alternatives, consequences, evidence). */
export interface RecordListField {
  labelKey: RecordFieldLabel;
  items: readonly string[];
}

export type RecordFieldLabel =
  | "record.field.context" | "record.field.alternatives" | "record.field.consequences" | "record.field.evidence"
  | "record.field.hypothesis" | "record.field.result" | "record.field.reason"
  | "record.field.nextAction" | "record.field.gitContext";

/** A knowledge record of any kind, flattened for display. */
export interface KnowledgeRecord {
  kind: RecordKind;
  id: string;
  projectId: string;
  /** The title, or a handoff's summary. */
  title: string;
  /** Markdown body (notes); other kinds carry their text in `fields`. */
  body: string;
  fields: readonly RecordField[];
  lists: readonly RecordListField[];
  tags: readonly string[];
  /** A decision's status (proposed, accepted, rejected, superseded); empty for other kinds. */
  status: string;
  /** Owner user id; empty for records written before ownership was tracked. */
  createdBy: string;
  visibility: Visibility;
  createdAt: string;
  updatedAt: string;
  revision: number;
  provenance: RecordProvenance;
  source: RecordSource | null;
  supersededBy: string;
  supersedes: string;
}

/** A search hit as the server ranks it (Postgres full text in server mode). */
export interface SearchHit {
  id: string;
  projectId: string;
  kind: string;
  title: string;
  snippet: string;
  score: number;
  /** The support tier (`supported`, `related`, `none`) when the server evaluated support; empty otherwise. */
  tier: string;
}

/** Relation verbs and review states (S4 §8). */
export interface RecordRelation {
  id: number;
  projectId: string;
  fromKind: string;
  fromId: string;
  toKind: string;
  toId: string;
  relation: string;
  /** pending, accepted or rejected. */
  status: string;
}

/** The signed-in user as far as record rules need it. */
export interface RecordViewer extends AccessPrincipal {
  id: string;
}
