import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { InvalidAnswerError } from "@/shared/lib";
import { toTakeawayDocument } from "./api/document";
import {
  actionsFor, changeTakeawayStatus, editTakeawayText, editsText, isStaleTakeaway, listMyTakeaways, statusAfter, takeawayTextProblems, takesFeedback, toTakeaway,
} from "./index";

const raw = (extra: Record<string, unknown> = {}) => ({ id: "t1", projectId: "apollo", status: "proposed", updatedAt: "2026-12-10T10:00:00Z", ...extra });

describe("takeaway boundary", () => {
  it("reads counts and evidence and refuses an unknown status", () => {
    const takeaway = toTakeaway(raw({ helpful: { up: 2, down: 1 }, evidence: [{ kind: "session", id: "s1" }, { kind: "x" }] }));
    expect(takeaway).toMatchObject({ helpfulUp: 2, helpfulDown: 1, evidence: [{ kind: "session", id: "s1" }] });
    expect(() => toTakeaway(raw({ status: "open" }))).toThrow(InvalidAnswerError);
  });

  it("knows the transitions: proposed to accepted or rejected, accepted to retired, the rest final", () => {
    expect(actionsFor("proposed")).toEqual(["accept", "reject"]);
    expect(actionsFor("accepted")).toEqual(["retire"]);
    expect(actionsFor("rejected")).toEqual([]);
    expect(actionsFor("retired")).toEqual([]);
    expect(statusAfter("retire")).toBe("retired");
    expect(takesFeedback("accepted")).toBe(true);
    expect(takesFeedback("retired")).toBe(false);
    expect(editsText("proposed")).toBe(true);
    expect(editsText("accepted")).toBe(false);
  });

  it("lists with createdBy=me and sends the version a change was made from", async () => {
    const { api, requests } = fakeApi((request) => request.method === "GET" ? json(200, { items: [raw()] }) : json(200, raw({ status: "accepted" })));
    await listMyTakeaways(api, { status: "proposed", project: "", query: "", limit: 50, offset: 0, signal: new AbortController().signal });
    expect(requests[0]?.query.get("createdBy")).toBe("me");
    expect(requests[0]?.query.has("project")).toBe(false);
    await changeTakeawayStatus(api, toTakeaway(raw()), "accept");
    expect(requests[1]?.body).toEqual({ status: "accepted", expectedUpdatedAt: "2026-12-10T10:00:00Z" });
  });
});

/** A stored takeaway as GET /v1/takeaways/{id} answers it: the schema's fields plus createdBy and visibility. */
const stored = (extra: Record<string, unknown> = {}) => ({
  id: "tk-2026-12-10-cache-01J", projectId: "apollo", schemaVersion: 1, polarity: "positive", category: "tooling", scope: "project",
  status: "proposed", trigger: "When the build cache is cold", recommendation: "Warm the cache before the first run", confidence: 0.6,
  fingerprint: "sha256:abc", seen: 2, helpful: { up: 1, down: 0 }, origin: "agent", reviewed: false, session: "ws_1",
  evidence: [{ kind: "session", id: "ws_1" }], createdAt: "2026-12-10T09:00:00Z", updatedAt: "2026-12-10T10:00:00Z",
  body: "It took long.", createdBy: "u1", visibility: "project", ...extra,
});

describe("takeaway text", () => {
  const text = { trigger: "When the build cache is cold", recommendation: "Warm the cache first", body: "" };

  it("checks the server's rules: one line of 8 to 300 characters with 4 letters or digits, a body of at most 2000", () => {
    expect(takeawayTextProblems(text)).toEqual({});
    expect(takeawayTextProblems({ ...text, trigger: "  short " })).toEqual({ trigger: "length" });
    expect(takeawayTextProblems({ ...text, recommendation: "a\u200bbcdefghij" })).toEqual({ recommendation: "characters" });
    expect(takeawayTextProblems({ ...text, recommendation: "!!! ?? ... a" })).toEqual({ recommendation: "content" });
    // Roman numerals are numbers (\p{Nl}) but not decimal digits: the server does not count them.
    expect(takeawayTextProblems({ ...text, recommendation: "ⅠⅡⅢⅣⅤⅥ ab" })).toEqual({ recommendation: "content" });
    expect(takeawayTextProblems({ ...text, recommendation: "١٢٣٤ steps" })).toEqual({});
    expect(takeawayTextProblems({ ...text, trigger: "x".repeat(301) })).toEqual({ trigger: "length" });
    expect(takeawayTextProblems({ ...text, body: "line one\r\n\tline two" })).toEqual({});
    expect(takeawayTextProblems({ ...text, body: "bell\u0007" })).toEqual({ body: "characters" });
    expect(takeawayTextProblems({ ...text, body: "я".repeat(2001) })).toEqual({ body: "length" });
  });

  it("writes the document back with only the schema's fields, and refuses one it cannot read whole", () => {
    const document = toTakeawayDocument(stored());
    expect(document).not.toHaveProperty("createdBy");
    expect(document).not.toHaveProperty("visibility");
    expect(document).toMatchObject({ schemaVersion: 1, fingerprint: "sha256:abc", helpful: { up: 1, down: 0 }, reviewed: false });
    expect(() => toTakeawayDocument(stored({ category: "other" }))).toThrow(InvalidAnswerError);
    expect(() => toTakeawayDocument(stored({ evidence: [{ kind: "session" }] }))).toThrow(InvalidAnswerError);
  });

  it("edits by reading the stored takeaway and writing it back with the new text and the version the caller saw", async () => {
    const { api, requests } = fakeApi((request) => request.method === "GET" ? json(200, stored()) : json(200, stored({ recommendation: "Warm it up" })));
    const shown = toTakeaway(stored());
    const result = await editTakeawayText(api, shown, { trigger: " When the build cache is cold ", recommendation: "Warm it up", body: "a\r\nb " });
    expect(requests.map((request) => `${request.method} ${request.path}`)).toEqual([
      "GET /v1/takeaways/tk-2026-12-10-cache-01J", "PUT /v1/takeaways/tk-2026-12-10-cache-01J",
    ]);
    const { createdBy: _by, visibility: _visibility, ...document } = stored();
    expect(requests[1]?.body).toEqual({
      takeaway: { ...document, trigger: "When the build cache is cold", recommendation: "Warm it up", body: "a\nb" },
      expectedUpdatedAt: "2026-12-10T10:00:00Z",
    });
    expect(result.recommendation).toBe("Warm it up");
  });

  it("rejects with takeaway_stale when it changed since it was shown", async () => {
    const { api } = fakeApi((request) => request.method === "GET" ? json(200, stored()) : apiError(409, "takeaway_stale"));
    const failure = await editTakeawayText(api, toTakeaway(stored()), text).catch((error: unknown) => error);
    expect(isStaleTakeaway(failure)).toBe(true);
  });
});
