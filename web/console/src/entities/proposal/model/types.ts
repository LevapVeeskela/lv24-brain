/** The lifecycle states of a proposal: pending and stale can still change; promoted and dismissed are final. */
export const PROPOSAL_STATUSES = ["pending", "stale", "promoted", "dismissed"] as const;
export type ProposalStatus = (typeof PROPOSAL_STATUSES)[number];

/** The kinds a proposal may become; `idea` exists on machines only (the server keeps no idea records). */
export const PROPOSAL_KINDS = ["decision", "attempt", "note", "idea"] as const;
export type ProposalKind = (typeof PROPOSAL_KINDS)[number];

/** The kinds the console can promote: each has a record route on the server. */
export type PromotableKind = Exclude<ProposalKind, "idea">;

/** One ordered Markdown section of the candidate record. */
export interface ProposalSection {
  heading: string;
  body: string;
}

/** Where the proposal was drawn from. */
export interface ProposalCitation {
  connectionId: string;
  itemKey: string;
  externalId: string;
  /** Unchecked text from the server: render only through `safeExternalHref`. */
  url: string;
  title: string;
  observedAt: string;
}

/** A proposal as the console shows it (GET /v1/proposals, one item). */
export interface Proposal {
  id: string;
  projectId: string;
  kind: ProposalKind;
  /** The digest rule that produced it (for example `memory`, or a connector rule). */
  rule: string;
  /** The rule's heuristic in [0, 1]; never auto-accepted. */
  confidence: number;
  connectionId: string;
  externalId: string;
  title: string;
  body: string;
  sections: ProposalSection[];
  citations: ProposalCitation[];
  status: ProposalStatus;
  createdAt: string;
  updatedAt: string;
  promotedRecordId: string;
  promotedAt: string;
  snoozedUntil: string;
  /** A record of the same project that says nearly the same thing, when the digest found one. */
  nearDuplicateOf: string;
  dismissReason: string;
  ownerId: string;
}

/** The record a promotion created (or, for an earlier promotion, the one it created then). */
/** Visibility a promoted record can be given or got. */
export const PROMOTE_VISIBILITIES = ["private", "project", "org"] as const;
export type PromoteVisibility = (typeof PROMOTE_VISIBILITIES)[number];

/** Status a promoted decision is written with; the server writes `proposed` when none is sent. */
export const DECISION_STATUSES = ["proposed", "accepted"] as const;
export type PromoteDecisionStatus = (typeof DECISION_STATUSES)[number];

export interface PromotedRecord {
  kind: PromotableKind;
  id: string;
  projectId: string;
  /**
   * False for a promoted memory import: the record is quarantined (kept out
   * of trusted context) until a person marks it reviewed.
   */
  reviewed: boolean;
  /** The visibility the record got; absent when the server did not say. */
  visibility?: PromoteVisibility;
}

/** The answer of a promotion. */
export interface Promotion {
  proposal: Proposal;
  record: PromotedRecord;
  /** The proposal was promoted before: nothing was written, `record` is the earlier one. */
  already: boolean;
  /** An earlier promotion whose record the caller cannot find any more (deleted). */
  recordMissing: boolean;
}

/**
 * The longest dismissal reason the server accepts, in bytes of UTF-8 as
 * sent (the reject route checks the raw value against 500 before trimming;
 * the stored label allows 512).
 */
export const MAX_PROPOSAL_REASON_BYTES = 500;

/** The digest rule of an import of another tool's memory (internal/app ProposalRuleMemory). */
export const MEMORY_RULE = "memory";
