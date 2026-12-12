import { ApiError, expectBody, type ApiClient } from "@/shared/api";
import { statusAfter } from "../lib/lifecycle";
import { normalizeTakeawayText, type TakeawayText } from "../lib/text";
import { toTakeawayDocument } from "./document";
import type { Takeaway, TakeawayAction, TakeawayStatus } from "../model/types";
import { toTakeaway, toTakeaways } from "./parse";

/** 409 of a status change: the takeaway changed since it was read (another tab or machine). */
export const TAKEAWAY_STALE = "takeaway_stale";
/** 409 of a vote: the caller already voted on this takeaway (one vote per user). */
export const ALREADY_VOTED = "already_voted";

export const isStaleTakeaway = (error: unknown): boolean => error instanceof ApiError && error.status === 409 && error.code === TAKEAWAY_STALE;
export const isAlreadyVoted = (error: unknown): boolean => error instanceof ApiError && error.status === 409 && error.code === ALREADY_VOTED;

export interface TakeawayPageRequest {
  status: TakeawayStatus;
  /** A project id; empty: every project the caller can read, and global takeaways. */
  project: string;
  /** Full-text search over trigger, recommendation and body; empty: none. */
  query: string;
  limit: number;
  offset: number;
  signal: AbortSignal;
}

/**
 * One page of the caller's own takeaways in one state (`createdBy=me`: no
 * other user's takeaway is read, so nothing is audited, an admin's call included).
 */
export async function listMyTakeaways(api: ApiClient, { status, project, query, limit, offset, signal }: TakeawayPageRequest): Promise<Takeaway[]> {
  const body = await expectBody(api.GET("/v1/takeaways", {
    params: { query: { createdBy: "me", status, project: project || undefined, query: query || undefined, limit, offset } },
    signal,
  }));
  return toTakeaways(body);
}

/** One takeaway as stored now (after a 409, to show what changed). */
export async function getTakeaway(api: ApiClient, id: string, signal?: AbortSignal): Promise<Takeaway> {
  return toTakeaway(await expectBody(api.GET("/v1/takeaways/{id}", { params: { path: { id } }, signal })));
}

/**
 * Accepts, rejects or retires. The read `updatedAt` makes a change made
 * meanwhile a 409 `takeaway_stale`; the reason is kept in the server's status
 * trail (at most 500 bytes). Resolves the takeaway as stored.
 */
export async function changeTakeawayStatus(api: ApiClient, takeaway: Takeaway, action: TakeawayAction, reason = ""): Promise<Takeaway> {
  const trimmed = reason.trim();
  const body = await expectBody(api.POST("/v1/takeaways/{id}/status", {
    params: { path: { id: takeaway.id } },
    body: { status: statusAfter(action), ...(trimmed ? { reason: trimmed } : {}), ...(takeaway.updatedAt ? { expectedUpdatedAt: takeaway.updatedAt } : {}) },
  }));
  return toTakeaway(body);
}

/** One helpful or unhelpful vote of the caller; a second vote is a 409 `already_voted`. */
export async function voteTakeaway(api: ApiClient, takeaway: Takeaway, helpful: boolean): Promise<Takeaway> {
  const body = await expectBody(api.POST("/v1/takeaways/{id}/feedback", { params: { path: { id: takeaway.id } }, body: { helpful } }));
  return toTakeaway(body);
}

/**
 * Changes the text (trigger, recommendation, body) of the caller's own
 * takeaway: the server lets its owner or an admin change the text. The PUT
 * replaces the whole takeaway, so the stored one is read first and written
 * back with only the text changed; the `updatedAt` the caller saw makes a
 * change made meanwhile a 409 `takeaway_stale`, never an overwrite.
 * Resolves the takeaway as stored.
 */
export async function editTakeawayText(api: ApiClient, takeaway: Takeaway, text: TakeawayText): Promise<Takeaway> {
  const stored = toTakeawayDocument(await expectBody(api.GET("/v1/takeaways/{id}", { params: { path: { id: takeaway.id } } })));
  const next = { ...stored, ...normalizeTakeawayText(text) };
  const body = await expectBody(api.PUT("/v1/takeaways/{id}", {
    params: { path: { id: takeaway.id } },
    body: { takeaway: next, expectedUpdatedAt: takeaway.updatedAt },
  }));
  return toTakeaway(body);
}
