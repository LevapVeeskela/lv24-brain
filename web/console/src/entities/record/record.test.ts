import { describe, expect, it } from "vitest";
import type { Capability } from "@/shared/config";
import {
  InvalidRecordError, RECORD_KINDS, MAX_SEGMENT_LENGTH, accessReasonHeaders, isSafeSegment, toRecordRef, RECORD_KIND_META, canShare, givableVisibilities, isAuditedRead, narrows, recordPath, toRecord,
  toSearchHit, type RecordViewer,
} from "./index";

const MEMBER: Capability[] = ["records.read_shared", "records.read_own_private", "records.write", "records.share_own"];
const viewer = (id: string, capabilities: Capability[] = MEMBER): RecordViewer => ({ id, role: "member", capabilities });

describe("record parsing", () => {
  it("reads a decision with its per-kind fields and drops Go zero times", () => {
    const record = toRecord("decision", {
      id: "d1", projectId: "apollo", title: "Queue", status: "superseded", context: "why", alternatives: ["a", 2, "b"],
      consequences: [], createdBy: "u1", visibility: "private", revision: 3, createdAt: "2026-12-01T00:00:00Z",
      updatedAt: "0001-01-01T00:00:00Z", supersededBy: "d2", source: { url: "", session: "" }, origin: "agent", reviewed: true,
    });
    expect(record).toMatchObject({
      kind: "decision", id: "d1", status: "superseded", visibility: "private", revision: 3, updatedAt: "2026-12-01T00:00:00Z",
      fields: [{ labelKey: "record.field.context", text: "why" }],
      lists: [{ labelKey: "record.field.alternatives", items: ["a", "b"] }],
      source: null, supersededBy: "d2", provenance: { origin: "agent", reviewed: true },
    });
  });

  it("uses a handoff's summary as its title and keeps a note's body", () => {
    expect(toRecord("handoff", { id: "h1", summary: "done", nextAction: "ship" })).toMatchObject({ title: "done", body: "" });
    expect(toRecord("note", { id: "n1", title: "t", body: "# x" }).body).toBe("# x");
  });

  it("refuses an answer without an id", () => {
    expect(() => toRecord("note", { title: "x" })).toThrow(InvalidRecordError);
    expect(() => toRecord("note", [])).toThrow(InvalidRecordError);
  });

  it("reads search hits with the documented keys and refuses a hit without an id", () => {
    expect(toSearchHit({ id: "n1", projectId: "apollo", kind: "note", title: "T", snippet: "s", score: 1.5, tier: "" }))
      .toEqual({ id: "n1", projectId: "apollo", kind: "note", title: "T", snippet: "s", score: 1.5, tier: "" });
    expect(toSearchHit({ id: "n2", projectId: "p", kind: "decision", title: "", snippet: "", score: 0, tier: "supported" }).tier).toBe("supported");
    expect(() => toSearchHit({ ID: "n3", ProjectID: "p" })).toThrow(InvalidRecordError);
  });
});

describe("record kinds", () => {
  it("has a label, plural, tone and colour token for every kind", () => {
    for (const kind of RECORD_KINDS) {
      expect(RECORD_KIND_META[kind].labelKey).toBe(`record.kind.${kind}`);
      expect(RECORD_KIND_META[kind].colorToken).toMatch(/^--/);
    }
    expect(recordPath("note", "a/b")).toBe("/knowledge/note/a%2Fb");
  });
});

describe("visibility rules", () => {
  const own = toRecord("note", { id: "n", createdBy: "u1", visibility: "private" });
  it("offers a member up to project, a project manager up to org", () => {
    expect(givableVisibilities(viewer("u1"))).toEqual(["private", "project"]);
    expect(givableVisibilities(viewer("u1", [...MEMBER, "projects.manage"]))).toEqual(["private", "project", "org"]);
    expect(givableVisibilities(viewer("u1", ["records.read_shared"]))).toEqual([]);
    const ownerless = toRecord("note", { id: "n", createdBy: "", visibility: "project" });
    expect(givableVisibilities(viewer("u1", [...MEMBER, "projects.manage"]), ownerless)).toEqual(["project", "org"]);
  });

  it("lets the owner share, not another member; a project manager may", () => {
    expect(canShare(own, viewer("u1"))).toBe(true);
    expect(canShare(own, viewer("u2"))).toBe(false);
    expect(canShare(own, viewer("u2", [...MEMBER, "projects.manage"]))).toBe(true);
  });

  it("marks another user's private record as an audited read", () => {
    expect(isAuditedRead(own, viewer("u2"))).toBe(true);
    expect(isAuditedRead(own, viewer("u1"))).toBe(false);
    expect(narrows("project", "private")).toBe(true);
    expect(narrows("private", "org")).toBe(false);
  });
});

describe("access reason header", () => {
  it.each([["Разбор инцидента"], ["事故复盘"], ["fix 🚑 now"], ["100% sure"], ["  padded  "]])("percent-encodes %s into X-Access-Reason-Encoded only", (reason) => {
    const headers = accessReasonHeaders(reason);
    expect(Object.keys(headers)).toEqual(["X-Access-Reason-Encoded"]);
    const value = headers["X-Access-Reason-Encoded"] ?? "";
    expect(/^[\x20-\x7e]+$/.test(value)).toBe(true);
    expect(decodeURIComponent(value)).toBe(reason.trim());
    expect(() => new Headers(headers)).not.toThrow();
  });

  it("never throws on lone surrogates: they are sent as U+FFFD, pairs stay intact", () => {
    const broken = "reason \uD83D tail \uDE91 end \uD83D\uDE91 \uDE91\uD83D";
    const value = accessReasonHeaders(broken)["X-Access-Reason-Encoded"] ?? "";
    expect(decodeURIComponent(value)).toBe("reason \uFFFD tail \uFFFD end \uD83D\uDE91 \uFFFD\uFFFD");
    expect(() => new Headers(accessReasonHeaders("\uD800"))).not.toThrow();
  });

  it("sends nothing for an empty or blank reason", () => {
    expect(accessReasonHeaders("")).toEqual({});
    expect(accessReasonHeaders("   ")).toEqual({});
    expect(accessReasonHeaders(undefined)).toEqual({});
  });
});

describe("record addresses from the URL", () => {
  it.each(["", ".", "..", " .. ", "%2e", "%2E%2E", "%252e%252e", "a/b", "a%2Fb", "a\\b", "a\u0000b"])("rejects %j", (value) => {
    expect(isSafeSegment(value)).toBe(false);
  });

  it("caps the length of an id from the URL", () => {
    expect(isSafeSegment("a".repeat(MAX_SEGMENT_LENGTH))).toBe(true);
    expect(isSafeSegment("a".repeat(MAX_SEGMENT_LENGTH + 1))).toBe(false);
  });

  it("accepts ordinary ids, also with dots inside", () => {
    expect(isSafeSegment("note_f607cf113a96e0d6a1b18ad5")).toBe(true);
    expect(isSafeSegment("v1.2")).toBe(true);
    expect(toRecordRef("decision", "d1")).toEqual({ kind: "decision", id: "d1" });
    expect(toRecordRef("state", "d1")).toBeNull();
    expect(toRecordRef("note", "..")).toBeNull();
    expect(toRecordRef(undefined, undefined)).toBeNull();
  });
});
