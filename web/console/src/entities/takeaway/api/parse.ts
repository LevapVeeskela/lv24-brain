import { InvalidAnswerError, boolOf, fieldsOf, itemsOf, numberOf, textOf, textsOf, timeOf, type Fields } from "@/shared/lib";
import { TAKEAWAY_STATUSES, type Takeaway, type TakeawayEvidence, type TakeawayStatus } from "../model/types";

const invalid = (what: string) => () => new InvalidAnswerError(what);

export function isTakeawayStatus(value: unknown): value is TakeawayStatus {
  return typeof value === "string" && (TAKEAWAY_STATUSES as readonly string[]).includes(value);
}

function evidence(value: unknown): TakeawayEvidence[] {
  if (!Array.isArray(value)) return [];
  return value.flatMap((item) => {
    if (item === null || typeof item !== "object") return [];
    const raw = item as Fields;
    const id = textOf(raw.id);
    return id ? [{ kind: textOf(raw.kind), id }] : [];
  });
}

/**
 * A takeaway as the server sends it (domain.Takeaway plus createdBy and
 * visibility). An id and a known status are required; unknown fields are
 * ignored.
 */
export function toTakeaway(value: unknown): Takeaway {
  const raw = fieldsOf(value, invalid("takeaway"));
  const id = textOf(raw.id);
  if (!id || !isTakeawayStatus(raw.status)) throw new InvalidAnswerError("takeaway");
  const helpful = raw.helpful !== null && typeof raw.helpful === "object" ? raw.helpful as Fields : {};
  return {
    id,
    projectId: textOf(raw.projectId),
    status: raw.status,
    polarity: textOf(raw.polarity),
    category: textOf(raw.category),
    scope: textOf(raw.scope),
    trigger: textOf(raw.trigger),
    recommendation: textOf(raw.recommendation),
    body: textOf(raw.body),
    confidence: numberOf(raw.confidence),
    seen: numberOf(raw.seen),
    helpfulUp: numberOf(helpful.up),
    helpfulDown: numberOf(helpful.down),
    origin: textOf(raw.origin),
    reviewed: boolOf(raw.reviewed),
    trust: textOf(raw.trust),
    session: textOf(raw.session),
    harness: textOf(raw.harness),
    model: textOf(raw.model),
    evidence: evidence(raw.evidence),
    reinforcedBy: textsOf(raw.reinforcedBy),
    createdAt: timeOf(raw.createdAt),
    updatedAt: timeOf(raw.updatedAt),
    createdBy: textOf(raw.createdBy),
    visibility: textOf(raw.visibility),
  };
}

/** `{items: [...]}` of GET /v1/takeaways. */
export function toTakeaways(value: unknown): Takeaway[] {
  return itemsOf(value, invalid("takeaway list")).map(toTakeaway);
}
