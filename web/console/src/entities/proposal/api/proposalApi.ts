import { ApiError, expectBody, type ApiClient, type ErrorRecordRef, type components } from "@/shared/api";
import { normalizeDismissReason } from "../lib/reason";
import type { PromoteDecisionStatus, PromoteVisibility, Promotion, Proposal, ProposalStatus } from "../model/types";
import { toPromotion, toProposal, toProposals } from "./parse";

export interface ProposalPageRequest {
  /** Required by the server: proposals are listed one project at a time. */
  project: string;
  statuses: readonly ProposalStatus[];
  limit: number;
  offset: number;
  signal: AbortSignal;
}

/**
 * One page of the caller's own proposals of a project (`user=me`: an
 * admin's call reads only the admin's own proposals, so nothing is audited).
 */
export async function listMyProposals(api: ApiClient, { project, statuses, limit, offset, signal }: ProposalPageRequest): Promise<Proposal[]> {
  const body = await expectBody(api.GET("/v1/proposals", {
    params: { query: { project, user: "me", status: statuses.length > 0 ? statuses.join(",") : undefined, limit, offset } },
    signal,
  }));
  return toProposals(body);
}

/** One of the caller's proposals, in full (`user=me`). */
export async function getMyProposal(api: ApiClient, project: string, id: string, signal?: AbortSignal): Promise<Proposal> {
  return toProposal(await expectBody(api.GET("/v1/proposals/{id}", { params: { path: { id }, query: { project, user: "me" } }, signal })));
}

/** Dismisses a pending or stale proposal; the reason is optional and sent on one line (`normalizeDismissReason`). */
export async function dismissProposal(api: ApiClient, proposal: Proposal, reason = ""): Promise<Proposal> {
  const normalized = normalizeDismissReason(reason);
  const body = await expectBody(api.POST("/v1/proposals/{id}/reject", {
    params: { path: { id: proposal.id } },
    body: { projectId: proposal.projectId, ...(normalized ? { reason: normalized } : {}) },
  }));
  return toProposal(body);
}

/** The choices a promotion carries: no record text and no provenance (the server builds both). */
export interface PromoteOptions {
  /** Absent leaves it to the server's default for the caller. */
  visibility?: PromoteVisibility;
  /** Decisions only, as `brain promote --status`; absent is `proposed`. */
  status?: PromoteDecisionStatus;
  /** Promote a proposal the server reports stale (its source changed). */
  force?: boolean;
  /** Promote over an exact duplicate or a memory already promoted into another project. */
  allowDuplicate?: boolean;
}

/**
 * Why the server refused a promotion, by its stable code; mapped here and
 * nowhere else. `message` is the server's own explanation (what changed,
 * which record is the duplicate).
 */
export type PromotionRefusalReason =
  /** Another tab or machine is promoting it: retry later. */
  | "claimed"
  /** It changed while it was being promoted: retry. */
  | "changed"
  /** Its source changed: a second confirmation sends `force`. */
  | "stale"
  /** The same text is already a record: a second confirmation sends `allowDuplicate`. */
  | "duplicate"
  /** The same memory was promoted into another project: a second confirmation sends `allowDuplicate`. */
  | "importedElsewhere"
  /** Dismissed meanwhile: final. */
  | "dismissed"
  /** An idea: no server record type, promoted with the CLI. */
  | "unsupported";

export interface PromotionRefusal {
  reason: PromotionRefusalReason;
  message: string;
  /** The existing record (duplicate, importedElsewhere), when the server named it because the caller may read it. */
  record?: ErrorRecordRef;
}

/** Codes of the promotion route's 409 and 422 refusals. */
const REFUSAL_CODES: Readonly<Record<string, PromotionRefusalReason>> = {
  proposal_claimed: "claimed",
  proposal_changed: "changed",
  proposal_stale: "stale",
  duplicate_record: "duplicate",
  proposal_imported_elsewhere: "importedElsewhere",
  proposal_dismissed: "dismissed",
  proposal_kind_unsupported: "unsupported",
};

/** The refusal a promotion error stands for; null for any other error (403, 404, 400, 5xx). */
export function promotionRefusalOf(error: unknown): PromotionRefusal | null {
  if (!(error instanceof ApiError) || (error.status !== 409 && error.status !== 422)) return null;
  const reason = Object.hasOwn(REFUSAL_CODES, error.code) ? REFUSAL_CODES[error.code] : undefined;
  if (!reason) return null;
  const { record } = error.details;
  return { reason, message: error.message, ...(record ? { record } : {}) };
}

/**
 * Promotes one of the caller's proposals in one call: the server re-reads it
 * under its lock, builds the record and its provenance with the mapping
 * `brain promote` uses, checks staleness and duplicates, writes the record
 * and marks the proposal promoted in one transaction. An earlier promotion
 * answers with its record (`already`). A refusal rejects with the ApiError;
 * `promotionRefusalOf` reads it.
 */
export async function promoteProposal(api: ApiClient, proposal: Proposal, options: PromoteOptions = {}): Promise<Promotion> {
  const body: components["schemas"]["ProposalPromotionRequest"] = {
    projectId: proposal.projectId,
    ...(options.visibility ? { visibility: options.visibility } : {}),
    ...(options.status && proposal.kind === "decision" ? { status: options.status } : {}),
    ...(options.force ? { force: true } : {}),
    ...(options.allowDuplicate ? { allowDuplicate: true } : {}),
  };
  return toPromotion(await expectBody(api.POST("/v1/proposals/{id}/promotion", { params: { path: { id: proposal.id } }, body })));
}
