import type { PromotableKind, Proposal, ProposalKind } from "../model/types";

export const isPromotableKind = (kind: ProposalKind): kind is PromotableKind => kind !== "idea";

/**
 * Whether the console offers promotion. Only a final proposal (promoted or
 * dismissed) is never offered, and an idea, which has no server record (it
 * is promoted with the CLI). Everything else, a stale proposal included, is
 * the server's to decide: it answers with a refusal the page explains.
 */
export const canPromote = (proposal: Proposal): boolean =>
  (proposal.status === "pending" || proposal.status === "stale") && isPromotableKind(proposal.kind);

/** Pending and stale proposals can still be dismissed. */
export const canDismiss = (proposal: Proposal): boolean => proposal.status === "pending" || proposal.status === "stale";

const RECORD_KINDS: readonly PromotableKind[] = ["decision", "attempt", "note"];

/**
 * The kind of a record from its id prefix: `note_<hex>` on a server,
 * `note-<date>-<slug>-<ULID>` in a file store; null for another id.
 */
export function recordKindOfId(id: string): PromotableKind | null {
  return RECORD_KINDS.find((kind) => id.startsWith(`${kind}_`) || id.startsWith(`${kind}-`)) ?? null;
}
