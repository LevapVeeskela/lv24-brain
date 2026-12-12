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

type Fields = Record<string, unknown>;

function object(value: unknown, what: string): Fields {
  if (value === null || typeof value !== "object" || Array.isArray(value)) throw new InvalidRecordError(what);
  return value as Fields;
}
const text = (value: unknown): string => (typeof value === "string" ? value : "");
const number = (value: unknown): number => (typeof value === "number" && Number.isFinite(value) ? value : 0);
const strings = (value: unknown): string[] => (Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : []);
/** Go zero times (`0001-01-01…`) mean "unset". */
const time = (value: unknown): string => {
  const raw = text(value);
  return raw.startsWith("0001-") ? "" : raw;
};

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
  const raw = object(value, what);
  if (raw.items === undefined || raw.items === null) return [];
  if (!Array.isArray(raw.items)) throw new InvalidRecordError(what);
  return raw.items;
}

/**
 * A search hit with the documented SearchHit keys. Temporary: servers before
 * 0.34 send the Go field names (`ID`, `ProjectID`, …); both are read until
 * the server package that fixes the keys is committed, then the PascalCase
 * fallback goes.
 */
export function toSearchHit(value: unknown): SearchHit {
  const raw = object(value, "search hit");
  const pick = (camel: string, pascal: string) => raw[camel] ?? raw[pascal];
  const id = text(pick("id", "ID"));
  if (!id) throw new InvalidRecordError("search hit");
  return {
    id,
    projectId: text(pick("projectId", "ProjectID")),
    kind: text(pick("kind", "Kind")),
    title: text(pick("title", "Title")),
    snippet: text(pick("snippet", "Snippet")),
    score: number(pick("score", "Score")),
    tier: text(pick("tier", "Tier")),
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
