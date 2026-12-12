/** The lifecycle states of a takeaway (S2 §6), in the order the page shows them. */
export const TAKEAWAY_STATUSES = ["proposed", "accepted", "rejected", "retired"] as const;
export type TakeawayStatus = (typeof TAKEAWAY_STATUSES)[number];

/** What a status change can do to a takeaway: the server's lifecycle (domain.CanTransitionTo). */
export type TakeawayAction = "accept" | "reject" | "retire";

/** One piece of evidence: a record, a session or a commit the takeaway was drawn from. */
export interface TakeawayEvidence {
  /** attempt, decision, note, handoff, session or commit; another value is shown as sent. */
  kind: string;
  id: string;
}

/** A takeaway as the console shows it (GET /v1/takeaways, one item). */
export interface Takeaway {
  id: string;
  /** Empty for a global takeaway. */
  projectId: string;
  status: TakeawayStatus;
  /** positive or negative; another value is shown as sent. */
  polarity: string;
  category: string;
  scope: string;
  trigger: string;
  recommendation: string;
  body: string;
  confidence: number;
  /** How many sessions produced this lesson. */
  seen: number;
  helpfulUp: number;
  helpfulDown: number;
  /** human, agent or worker. */
  origin: string;
  reviewed: boolean;
  trust: string;
  /** The work session that produced it, when known. */
  session: string;
  harness: string;
  model: string;
  evidence: TakeawayEvidence[];
  reinforcedBy: string[];
  createdAt: string;
  /** Also the compare-and-swap token of every write (whole seconds, RFC 3339). */
  updatedAt: string;
  createdBy: string;
  visibility: string;
}

/** The longest status reason the server accepts, in bytes of UTF-8. */
export const MAX_TAKEAWAY_REASON_BYTES = 500;
