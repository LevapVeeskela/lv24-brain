import { describe, expect, it } from "vitest";
import { InvalidAnswerError } from "@/shared/lib";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import {
  canShareSession, getSession, isAuditedSessionRead, listSessionEvents, listSessions, sessionDurationMs, sessionEndReasonKey,
  sessionStatusMeta, shareSession, toSessionEvent, toWorkSession,
} from "./index";

const raw = {
  id: "s1", projectId: "apollo", harness: "claude", session: "native-1", machine: "laptop", machineId: "m1", status: "closed",
  startedAt: "2026-12-01T10:00:00Z", endedAt: "2026-12-01T10:30:00Z", endReason: "exit", visibility: "private", userId: "u-member",
  updatedAt: "2026-12-01T10:30:01Z", git: { branch: "main", headStart: "aaa", headEnd: "bbb", commits: 2 },
  counters: { prompts: 3, toolCalls: 9, toolErrors: 1 }, model: "model-x", outcome: "success", outcomeNote: "done",
};

describe("work session parser", () => {
  it("reads the fields the schema leaves out and defaults the missing ones", () => {
    const session = toWorkSession(raw);
    expect(session.nativeId).toBe("native-1");
    expect(session.git).toEqual({ branch: "main", headStart: "aaa", headEnd: "bbb", commits: 2 });
    expect(session.counters).toMatchObject({ prompts: 3, toolCalls: 9, toolErrors: 1, filesTouched: 0, recordsWritten: 0 });
    expect(session.outcome).toBe("success");
    const bare = toWorkSession({ id: "s2", endedAt: "0001-01-01T00:00:00Z", visibility: "public" });
    expect(bare.endedAt).toBe("");
    expect(bare.visibility).toBe("private");
    expect(bare.git.commits).toBe(0);
  });

  it("refuses a session without an id or a non-object", () => {
    expect(() => toWorkSession({})).toThrow(InvalidAnswerError);
    expect(() => toWorkSession("s1")).toThrow(InvalidAnswerError);
  });

  it("keeps an event's scalar fields as details and drops objects", () => {
    const event = toSessionEvent({ seq: 4, t: "2026-12-01T10:01:00Z", e: "tool", tool: "Bash", ok: false, ms: 120, input: { cmd: "x" } });
    expect(event).toEqual({ seq: 4, at: "2026-12-01T10:01:00Z", kind: "tool", details: [["tool", "Bash"], ["ok", false], ["ms", 120]] });
    expect(() => toSessionEvent({ seq: "4" })).toThrow(InvalidAnswerError);
  });
});

describe("work session meta", () => {
  const viewer = { id: "u-member", capabilities: ["records.share_own"] };
  it("knows statuses and end reasons through own keys only", () => {
    expect(sessionStatusMeta("open")?.key).toBe("session.status.open");
    expect(sessionStatusMeta("constructor")).toBeUndefined();
    expect(sessionEndReasonKey("toString")).toBeUndefined();
  });

  it("decides sharing and audited reads like the server", () => {
    const own = toWorkSession(raw);
    const foreign = toWorkSession({ ...raw, userId: "u-other" });
    expect(canShareSession(own, viewer)).toBe(true);
    expect(canShareSession(foreign, viewer)).toBe(false);
    expect(canShareSession(foreign, { id: "u-admin", capabilities: ["projects.manage"] })).toBe(true);
    expect(canShareSession(toWorkSession({ ...raw, projectId: "" }), viewer)).toBe(false);
    expect(isAuditedSessionRead(own, viewer)).toBe(false);
    expect(isAuditedSessionRead(foreign, viewer)).toBe(true);
    expect(isAuditedSessionRead(toWorkSession({ ...raw, userId: "u-other", visibility: "project" }), viewer)).toBe(false);
  });

  it("measures the duration, open sessions up to now", () => {
    expect(sessionDurationMs(toWorkSession(raw))).toBe(30 * 60_000);
    expect(sessionDurationMs(toWorkSession({ ...raw, endedAt: "" }), Date.parse("2026-12-01T11:00:00Z"))).toBe(60 * 60_000);
    expect(sessionDurationMs(toWorkSession({ id: "s3" }))).toBeNull();
  });
});

describe("work session api", () => {
  it("sends the list filters and the reason headers", async () => {
    const { api, requests } = fakeApi((request) => json(200, request.path === "/v1/sessions" ? { items: [raw] } : raw));
    const items = await listSessions(api, { createdBy: "me", harness: "claude", limit: 50, offset: 0 });
    expect(items[0]?.id).toBe("s1");
    expect(requests[0]?.query.get("createdBy")).toBe("me");
    expect(requests[0]?.query.get("harness")).toBe("claude");
    await getSession(api, "s1", { headers: { "X-Access-Reason-Encoded": "audit%20review" } });
    expect(requests[1]?.path).toBe("/v1/sessions/s1");
    expect(requests[1]?.headers.get("X-Access-Reason-Encoded")).toBe("audit%20review");
  });

  it("pages events by seq and leaves `after` out of the first page", async () => {
    const { api, requests } = fakeApi(() => json(200, { items: [{ seq: 1, e: "start" }] }));
    await listSessionEvents(api, "s1", { after: 0, limit: 200 });
    await listSessionEvents(api, "s1", { after: 200, limit: 200 });
    expect(requests[0]?.query.has("after")).toBe(false);
    expect(requests[1]?.query.get("after")).toBe("200");
  });

  it("shares with the stored updatedAt and returns the server's session", async () => {
    const { api, requests } = fakeApi(() => json(200, { session: { ...raw, visibility: "project" }, changed: true }));
    const updated = await shareSession(api, toWorkSession(raw), "project");
    expect(updated.visibility).toBe("project");
    expect(requests[0]?.body).toEqual({ visibility: "project", expectedUpdatedAt: raw.updatedAt });
  });
});
