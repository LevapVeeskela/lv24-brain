import { expectBody, type ApiClient } from "@/shared/api";
import { accessReasonHeaders } from "../lib/access";
import type { KnowledgeRecord, RecordKind, RecordRelation, SearchHit, Visibility } from "../model/types";
import { toItems, toRecord, toRelation, toSearchHit } from "./parse";

export interface RecordPageRequest {
  project: string;
  kind: RecordKind;
  limit: number;
  offset: number;
  /** "me": only the caller's own records (no other user's private record is read, nothing is audited). */
  createdBy?: "me";
  signal: AbortSignal;
}


/** One page of a project's records of one kind. */
export async function listRecords(api: ApiClient, { project, kind, limit, offset, createdBy, signal }: RecordPageRequest): Promise<KnowledgeRecord[]> {
  // limit/offset count only rows the caller gets (quarantined ones are left out before them), so a short page is the end.
  const options = { params: { path: { id: project }, query: { limit, offset, createdBy } }, signal };
  const call = (() => {
    switch (kind) {
      case "note": return api.GET("/v1/projects/{id}/notes", options);
      case "decision": return api.GET("/v1/projects/{id}/decisions", options);
      case "attempt": return api.GET("/v1/projects/{id}/attempts", options);
      case "handoff": return api.GET("/v1/projects/{id}/handoffs", options);
    }
  })();
  return toItems(await expectBody(call), `${kind} list`).map((item) => toRecord(kind, item));
}

export interface RecordReadOptions {
  signal?: AbortSignal;
  /** Sent percent-encoded in X-Access-Reason-Encoded when an admin reads another user's private record. */
  reason?: string;
}

/** One record. A record the caller may not read is a 404 (the server does not say it exists). */
export async function getRecord(api: ApiClient, kind: RecordKind, id: string, { signal, reason }: RecordReadOptions = {}): Promise<KnowledgeRecord> {
  const options = { params: { path: { id } }, headers: accessReasonHeaders(reason), signal };
  const call = (() => {
    switch (kind) {
      case "note": return api.GET("/v1/notes/{id}", options);
      case "decision": return api.GET("/v1/decisions/{id}", options);
      case "attempt": return api.GET("/v1/attempts/{id}", options);
      case "handoff": return api.GET("/v1/handoffs/{id}", options);
    }
  })();
  return toRecord(kind, await expectBody(call));
}

/**
 * Changes a record's visibility (compare-and-swap on `revision`). The server
 * decides: 403 for a non-owner or a visibility wider than the role may give,
 * 409 when the record changed meanwhile. Resolves the record as stored.
 */
export async function shareRecord(api: ApiClient, record: KnowledgeRecord, visibility: Visibility): Promise<KnowledgeRecord> {
  const body = await expectBody(api.POST("/v1/records/{kind}/{id}/share", {
    params: { path: { kind: record.kind, id: record.id } },
    body: { visibility, revision: record.revision },
  }));
  return toRecord(record.kind, body);
}

export interface SearchRequest {
  q: string;
  project?: string;
  kind?: RecordKind;
  limit: number;
  signal: AbortSignal;
}

/** Full-text search over what the caller may read; the server ranks, the console keeps its order. */
export async function searchRecords(api: ApiClient, { q, project, kind, limit, signal }: SearchRequest): Promise<SearchHit[]> {
  const body = await expectBody(api.GET("/v1/search", {
    params: { query: { q, projectId: project || undefined, kind, limit } },
    signal,
  }));
  return toItems(body, "search result").map(toSearchHit);
}

/** Relations shown per direction; a record with more shows the first ones. */
export const MAX_RELATIONS = 200;

/** Relations of one record in both directions: outgoing (it is the source) and incoming (it is the target). */
export async function listRecordRelations(
  api: ApiClient, record: KnowledgeRecord, { signal, reason }: RecordReadOptions = {},
): Promise<{ outgoing: RecordRelation[]; incoming: RecordRelation[] }> {
  const read = async (query: { source: string } | { target: string }) => {
    const body = await expectBody(api.GET("/v1/relations", {
      params: { query: { project: record.projectId, ...query, limit: MAX_RELATIONS } },
      headers: accessReasonHeaders(reason),
      signal,
    }));
    return toItems(body, "relation list").map(toRelation);
  };
  const [outgoing, incoming] = await Promise.all([read({ source: record.id }), read({ target: record.id })]);
  return { outgoing, incoming };
}
