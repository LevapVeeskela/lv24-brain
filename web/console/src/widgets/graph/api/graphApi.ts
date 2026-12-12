import { expectData, type ApiClient } from "@/shared/api";
import { accessReasonHeaders } from "@/entities/record";
import { parseGraph } from "../model/parse";
import { sinceInstant, untilInstant } from "../model/query";
import type { GraphData } from "../model/types";

/** The node cap the pages ask for (the server's maximum; edges are capped at 4 per node). */
export const GRAPH_NODE_LIMIT = 5000;

export interface GraphRequest {
  /** `me`, `org`, `project:<id>` or `user:<id>`. */
  scope: string;
  /** Empty: every kind. */
  kinds: readonly string[];
  /** `YYYY-MM-DD` days or empty. */
  since: string;
  until: string;
  limit?: number;
  /** Sent as `X-Access-Reason-Encoded` (admin scopes with access.require_reason on). */
  reason?: string;
  signal?: AbortSignal;
}

/**
 * `GET /v1/graph`. The body is read as text so the JSON export is exactly
 * what the server sent; it is then validated (the OpenAPI document types the
 * nodes and edges as open objects).
 */
export async function fetchGraph(api: ApiClient, request: GraphRequest): Promise<GraphData> {
  const raw = await expectData(api.GET("/v1/graph", {
    params: {
      query: {
        scope: request.scope,
        kinds: request.kinds.length > 0 ? request.kinds.join(",") : undefined,
        since: sinceInstant(request.since),
        until: untilInstant(request.until),
        limit: request.limit ?? GRAPH_NODE_LIMIT,
      },
    },
    // Not declared on the operation in the OpenAPI document; sent as a plain request header.
    headers: accessReasonHeaders(request.reason),
    parseAs: "text",
    signal: request.signal,
  }));
  return parseGraph(raw);
}
