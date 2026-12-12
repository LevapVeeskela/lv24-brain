import type { components } from "@/shared/api";
import { InvalidAnswerError, fieldsOf, numberOf, textOf, textsOf, type Fields, type Unchecked } from "@/shared/lib";
import { TAKEAWAY_STATUSES } from "../model/types";

/** A takeaway exactly as PUT /v1/takeaways/{id} takes it: the schema's fields and nothing else (unknown fields are refused). */
export type TakeawayDocument = components["schemas"]["Takeaway"];
type Raw = Partial<Unchecked<TakeawayDocument>>;

const invalid = () => new InvalidAnswerError("takeaway");

const POLARITIES = ["positive", "negative"] as const;
const CATEGORIES = ["approach", "tooling", "codebase", "process", "environment", "verification"] as const;
const SCOPES = ["project", "harness", "global"] as const;

function oneOf<T extends string>(values: readonly T[], value: unknown): T {
  const found = values.find((item) => item === value);
  if (found === undefined) throw invalid();
  return found;
}

function required(value: unknown): string {
  const text = textOf(value);
  if (!text) throw invalid();
  return text;
}

/** An optional text field: absent (dropped by JSON) unless the server sent one. */
const optionalText = (value: unknown): string | undefined => (typeof value === "string" && value !== "" ? value : undefined);

function evidenceOf(value: unknown): TakeawayDocument["evidence"] {
  if (!Array.isArray(value)) throw invalid();
  return value.map((item) => {
    const raw: Fields = fieldsOf(item, invalid);
    return { kind: required(raw.kind), id: required(raw.id) };
  });
}

/**
 * The stored takeaway as a document to write back: every field the schema
 * names, validated (the enums, the evidence, the times), and the fields the
 * GET adds for reading (createdBy, visibility) left out. A body the console
 * cannot read whole is refused rather than written back partly.
 */
export function toTakeawayDocument(value: unknown): TakeawayDocument {
  const raw: Raw = fieldsOf(value, invalid);
  const helpful: Partial<Unchecked<TakeawayDocument["helpful"]>> = fieldsOf(raw.helpful, invalid);
  return {
    id: required(raw.id),
    projectId: optionalText(raw.projectId),
    schemaVersion: numberOf(raw.schemaVersion),
    polarity: oneOf(POLARITIES, raw.polarity),
    category: oneOf(CATEGORIES, raw.category),
    scope: oneOf(SCOPES, raw.scope),
    status: oneOf(TAKEAWAY_STATUSES, raw.status),
    trigger: textOf(raw.trigger),
    recommendation: textOf(raw.recommendation),
    confidence: numberOf(raw.confidence),
    fingerprint: textOf(raw.fingerprint),
    seen: numberOf(raw.seen),
    helpful: { up: numberOf(helpful.up), down: numberOf(helpful.down) },
    origin: required(raw.origin),
    reviewed: typeof raw.reviewed === "boolean" ? raw.reviewed : undefined,
    trust: optionalText(raw.trust),
    session: optionalText(raw.session),
    harness: optionalText(raw.harness),
    model: optionalText(raw.model),
    evidence: evidenceOf(raw.evidence),
    reinforcedBy: Array.isArray(raw.reinforcedBy) ? textsOf(raw.reinforcedBy) : undefined,
    createdAt: required(raw.createdAt),
    updatedAt: required(raw.updatedAt),
    body: optionalText(raw.body),
  };
}
