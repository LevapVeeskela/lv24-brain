import { fieldsOf, itemsOf, numberOf, textOf, textsOf, timeOf, type Fields } from "@/shared/lib";
import { RECORD_KINDS, VISIBILITIES } from "../model/types";
import type {
  KnowledgeRecord, RecordField, RecordKind, RecordListField, RecordRelation, RecordSource, SearchHit, Visibility,
} from "../model/types";

/** A server answer that is not the record the console expects. */
export class InvalidRecordError extends Error {
  constructor(what: string) {
    super(`the server sent an invalid ${what}`);
    this.name = "InvalidRecordError";
  }
}

const object = (value: unknown, what: string): Fields => fieldsOf(value, () => new InvalidRecordError(what));
const text = textOf;
const number = numberOf;
const strings = textsOf;
const time = timeOf;

export function isRecordKind(value: unknown): value is RecordKind {
  return typeof value === "string" && (RECORD_KINDS as readonly string[]).includes(value);
}

export function isVisibility(value: unknown): value is Visibility {
  return typeof value === "string" && (VISIBILITIES as readonly string[]).includes(value);
}

function source(value: unknown): RecordSource | null {
  if (value === null || typeof value !== "object") return null;
  const raw = value as Fields;
  const parsed = { url: text(raw.url), session: text(raw.session), connectionId: text(raw.connectionId), externalId: text(raw.externalId) };
  return Object.values(parsed).some(Boolean) ? parsed : null;
}

function kindText(kind: RecordKind, raw: Fields): { title: string; fields: RecordField[]; lists: RecordListField[] } {
  const field = (labelKey: RecordField["labelKey"], value: unknown): RecordField[] => (text(value) ? [{ labelKey, text: text(value) }] : []);
  const list = (labelKey: RecordListField["labelKey"], value: unknown): RecordListField[] => {
    const items = strings(value);
    return items.length > 0 ? [{ labelKey, items }] : [];
  };
  switch (kind) {
    case "decision":
      return {
        title: text(raw.title),
        fields: field("record.field.context", raw.context),
        lists: [...list("record.field.alternatives", raw.alternatives), ...list("record.field.consequences", raw.consequences),
          ...list("record.field.evidence", raw.evidence)],
      };
    case "attempt":
      return {
        title: text(raw.title),
        fields: [...field("record.field.hypothesis", raw.hypothesis), ...field("record.field.result", raw.result), ...field("record.field.reason", raw.reason)],
        lists: [],
      };
    case "handoff":
      return {
        title: text(raw.summary),
        fields: [...field("record.field.nextAction", raw.nextAction), ...field("record.field.gitContext", raw.gitContext)],
        lists: [],
      };
    default:
      return { title: text(raw.title), fields: [], lists: [] };
  }
}

/**
 * A note, decision, attempt or handoff as the server sends it (the record's
 * fields with provenance, validity and source embedded, plus revision,
 * createdBy and visibility). Unknown fields are ignored; an id is required.
 */
export function toRecord(kind: RecordKind, value: unknown): KnowledgeRecord {
  const raw = object(value, `${kind}`);
  const id = text(raw.id);
  if (!id) throw new InvalidRecordError(kind);
  const visibility = isVisibility(raw.visibility) ? raw.visibility : "project";
  return {
    kind,
    id,
    projectId: text(raw.projectId),
    ...kindText(kind, raw),
    body: kind === "note" ? text(raw.body) : "",
    tags: strings(raw.tags),
    status: kind === "decision" ? text(raw.status) : "",
    createdBy: text(raw.createdBy),
    visibility,
    createdAt: time(raw.createdAt),
    updatedAt: time(raw.updatedAt) || time(raw.createdAt),
    revision: number(raw.revision),
    provenance: {
      origin: text(raw.origin), reviewed: raw.reviewed === true, trust: text(raw.trust),
      session: text(raw.session), harness: text(raw.harness),
    },
    source: source(raw.source),
    supersededBy: text(raw.supersededBy),
    supersedes: text(raw.supersedes),
  };
}

/** `{items: [...]}` of a list endpoint. */
export function toItems(value: unknown, what: string): unknown[] {
  return itemsOf(value, () => new InvalidRecordError(what));
}

/** One hit of `GET /v1/search`, parsed at the boundary (the documented SearchHit keys). */
export function toSearchHit(value: unknown): SearchHit {
  const raw = object(value, "search hit");
  const id = text(raw.id);
  if (!id) throw new InvalidRecordError("search hit");
  return {
    id,
    projectId: text(raw.projectId),
    kind: text(raw.kind),
    title: text(raw.title),
    snippet: text(raw.snippet),
    score: number(raw.score),
    tier: text(raw.tier),
  };
}

export function toRelation(value: unknown): RecordRelation {
  const raw = object(value, "relation");
  return {
    id: number(raw.id),
    projectId: text(raw.projectId),
    fromKind: text(raw.fromKind),
    fromId: text(raw.fromId),
    toKind: text(raw.toKind),
    toId: text(raw.toId),
    relation: text(raw.relation),
    status: text(raw.status),
  };
}
