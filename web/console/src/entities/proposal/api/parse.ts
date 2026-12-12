import { InvalidAnswerError, boolOf, fieldsOf, itemsOf, numberOf, textOf, timeOf, type Fields } from "@/shared/lib";
import {
  PROMOTE_VISIBILITIES, PROPOSAL_KINDS, PROPOSAL_STATUSES, type PromotableKind, type PromoteVisibility, type Promotion, type Proposal, type ProposalCitation, type ProposalKind, type ProposalSection, type ProposalStatus,
} from "../model/types";

const invalid = (what: string) => () => new InvalidAnswerError(what);

export function isProposalKind(value: unknown): value is ProposalKind {
  return typeof value === "string" && (PROPOSAL_KINDS as readonly string[]).includes(value);
}

export function isProposalStatus(value: unknown): value is ProposalStatus {
  return typeof value === "string" && (PROPOSAL_STATUSES as readonly string[]).includes(value);
}

const objects = (value: unknown): Fields[] =>
  Array.isArray(value) ? value.filter((item): item is Fields => item !== null && typeof item === "object" && !Array.isArray(item)) : [];

function sections(value: unknown): ProposalSection[] {
  return objects(value).map((raw) => ({ heading: textOf(raw.heading), body: textOf(raw.body) }))
    .filter((section) => section.heading || section.body);
}

function citations(value: unknown): ProposalCitation[] {
  return objects(value).map((raw) => ({
    connectionId: textOf(raw.connectionId), itemKey: textOf(raw.itemKey), externalId: textOf(raw.externalId),
    url: textOf(raw.url), title: textOf(raw.title), observedAt: timeOf(raw.observedAt),
  })).filter((citation) => citation.url || citation.externalId || citation.itemKey);
}

/**
 * A proposal as the server sends it (domain.Proposal plus ownerId). An id
 * and a known kind are required; an absent status reads as pending (the
 * file store's rule), an unknown one is refused.
 */
export function toProposal(value: unknown): Proposal {
  const raw = fieldsOf(value, invalid("proposal"));
  const id = textOf(raw.id);
  const status = raw.status === undefined || raw.status === "" ? "pending" : raw.status;
  if (!id || !isProposalKind(raw.kind) || !isProposalStatus(status)) throw new InvalidAnswerError("proposal");
  return {
    id,
    projectId: textOf(raw.projectId),
    kind: raw.kind,
    rule: textOf(raw.rule),
    confidence: numberOf(raw.confidence),
    connectionId: textOf(raw.connectionId),
    externalId: textOf(raw.externalId),
    title: textOf(raw.title),
    body: textOf(raw.body),
    sections: sections(raw.sections),
    citations: citations(raw.citations),
    status,
    createdAt: timeOf(raw.createdAt),
    updatedAt: timeOf(raw.updatedAt),
    promotedRecordId: textOf(raw.promotedRecordId),
    promotedAt: timeOf(raw.promotedAt),
    snoozedUntil: timeOf(raw.snoozedUntil),
    nearDuplicateOf: textOf(raw.nearDuplicateOf),
    dismissReason: textOf(raw.dismissReason),
    ownerId: textOf(raw.ownerId),
  };
}

/** `{items: [...]}` of GET /v1/proposals. */
export function toProposals(value: unknown): Proposal[] {
  return itemsOf(value, invalid("proposal list")).map(toProposal);
}

const isPromotedKind = (value: unknown): value is PromotableKind => isProposalKind(value) && value !== "idea";

/** `{proposal, record: {kind, id, projectId}, already, recordMissing}` of the promotion route. */
function isPromoteVisibility(value: unknown): value is PromoteVisibility {
  return typeof value === "string" && (PROMOTE_VISIBILITIES as readonly string[]).includes(value);
}

export function toPromotion(value: unknown): Promotion {
  const raw = fieldsOf(value, invalid("promotion"));
  const record = fieldsOf(raw.record, invalid("promotion record"));
  const id = textOf(record.id);
  if (!id || !isPromotedKind(record.kind)) throw new InvalidAnswerError("promotion record");
  return {
    proposal: toProposal(raw.proposal),
    record: {
      kind: record.kind,
      id,
      projectId: textOf(record.projectId),
      // Absent counts as unreviewed (the safe reading): the notice then says the record may be quarantined.
      reviewed: record.reviewed === true,
      ...(isPromoteVisibility(record.visibility) ? { visibility: record.visibility } : {}),
    },
    already: boolOf(raw.already),
    recordMissing: boolOf(raw.recordMissing),
  };
}
