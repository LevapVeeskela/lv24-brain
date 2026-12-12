import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { InvalidAnswerError } from "@/shared/lib";
import { ApiError } from "@/shared/api";
import {
  canDismiss, canPromote, dismissProposal, getMyProposal, listMyProposals, normalizeDismissReason, promoteProposal, promotionRefusalOf,
  reasonBytes, reasonFits, recordKindOfId, toProposal, type Proposal,
} from "./index";

const raw = (extra: Record<string, unknown> = {}) => ({
  id: "pr-1", projectId: "apollo", kind: "note", rule: "issue_closed", confidence: 0.8, connectionId: "github",
  externalId: "issue-7", title: "Cache the index", body: "Body text", status: "pending", ...extra,
});
const proposal = (extra: Record<string, unknown> = {}): Proposal => toProposal(raw(extra));

describe("toProposal", () => {
  it("reads a proposal; an absent status is pending", () => {
    expect(toProposal(raw({ status: undefined })).status).toBe("pending");
    expect(toProposal(raw({ sections: [{ heading: "Result", body: "ok" }], citations: [{ url: "https://example.test/1", title: "One" }] })))
      .toMatchObject({ sections: [{ heading: "Result", body: "ok" }], citations: [{ url: "https://example.test/1", title: "One" }] });
  });

  it("refuses an unknown kind or status and a missing id", () => {
    expect(() => toProposal(raw({ kind: "task" }))).toThrow(InvalidAnswerError);
    expect(() => toProposal(raw({ status: "open" }))).toThrow(InvalidAnswerError);
    expect(() => toProposal(raw({ id: "" }))).toThrow(InvalidAnswerError);
  });
});

describe("promotion rules", () => {
  it("offers promotion for pending and stale proposals of a record kind; the server decides the rest", () => {
    expect(canPromote(proposal())).toBe(true);
    expect(canPromote(proposal({ status: "stale" }))).toBe(true);
    expect(canPromote(proposal({ kind: "idea" }))).toBe(false);
    expect(canPromote(proposal({ status: "promoted" }))).toBe(false);
    expect(canDismiss(proposal({ status: "stale" }))).toBe(true);
    expect(canDismiss(proposal({ status: "dismissed" }))).toBe(false);
  });

  it("reads a record kind from both id forms", () => {
    expect(recordKindOfId("decision-2026-12-01-use-a-queue-01jabc")).toBe("decision");
    expect(recordKindOfId("attempt_813365f7e29e96b0e4dabc69")).toBe("attempt");
    expect(recordKindOfId("pr-1")).toBeNull();
  });

  it("maps every refusal code in one place and leaves other errors alone", () => {
    const cases: [number, string, string][] = [
      [409, "proposal_claimed", "claimed"], [409, "proposal_changed", "changed"], [409, "proposal_stale", "stale"],
      [409, "duplicate_record", "duplicate"], [409, "proposal_imported_elsewhere", "importedElsewhere"],
      [409, "proposal_dismissed", "dismissed"], [422, "proposal_kind_unsupported", "unsupported"],
    ];
    for (const [status, code, reason] of cases) {
      expect(promotionRefusalOf(new ApiError(status, code, `server: ${code}`))).toEqual({ reason, message: `server: ${code}` });
    }
    expect(promotionRefusalOf(new ApiError(403, "forbidden", "no"))).toBeNull();
    expect(promotionRefusalOf(new ApiError(409, "toString", "no"))).toBeNull();
    expect(promotionRefusalOf(new Error("x"))).toBeNull();
  });
});

describe("dismissal reason", () => {
  it("is sent on one line: line breaks, tabs and control characters become one space", () => {
    expect(normalizeDismissReason("  first line\r\n\tsecond\u0007line \u2028third  ")).toBe("first line second line third");
  });

  it("counts UTF-8 bytes of the text as sent, as the server does", () => {
    expect(reasonBytes("шум\nи 噪音")).toBe(new TextEncoder().encode("шум и 噪音").length);
    expect(reasonFits("я".repeat(250))).toBe(true);
    expect(reasonFits("я".repeat(251))).toBe(false);
    expect(reasonFits(`${"a".repeat(500)}\n\n`)).toBe(true);
  });
});

describe("proposal API", () => {
  it("lists and reads only the caller's own proposals (user=me)", async () => {
    const { api, requests } = fakeApi((request) => request.path === "/v1/proposals" ? json(200, { items: [raw()] }) : json(200, raw()));
    await listMyProposals(api, { project: "apollo", statuses: ["pending", "stale"], limit: 50, offset: 0, signal: new AbortController().signal });
    await getMyProposal(api, "apollo", "pr-1");
    expect(requests.map((request) => request.query.get("user"))).toEqual(["me", "me"]);
    expect(requests[0]?.query.get("status")).toBe("pending,stale");
    expect(requests[1]?.query.get("project")).toBe("apollo");
  });

  it("dismisses with an optional, trimmed reason", async () => {
    const { api, requests } = fakeApi(() => json(200, raw({ status: "dismissed" })));
    await dismissProposal(api, proposal(), "  noise ");
    await dismissProposal(api, proposal(), " ");
    expect(requests.map((request) => request.body)).toEqual([{ projectId: "apollo", reason: "noise" }, { projectId: "apollo" }]);
  });

  it("sends a multi-line, non-ASCII dismissal reason on one line", async () => {
    const { api, requests } = fakeApi(() => json(200, raw({ status: "dismissed" })));
    await dismissProposal(api, proposal(), "Дубликат\nсм. 噪音");
    expect(requests[0]?.body).toEqual({ projectId: "apollo", reason: "Дубликат см. 噪音" });
  });

  it("promotes in one call with only the choices: no text, no provenance", async () => {
    const answer = {
      proposal: raw({ status: "promoted", promotedRecordId: "note_9" }),
      record: { kind: "note", id: "note_9", projectId: "apollo", reviewed: true }, already: false,
    };
    const { api, requests } = fakeApi(() => json(201, answer));
    const result = await promoteProposal(api, proposal(), { visibility: "private" });
    expect(requests).toHaveLength(1);
    expect(requests[0]?.method).toBe("POST");
    expect(requests[0]?.path).toBe("/v1/proposals/pr-1/promotion");
    expect(requests[0]?.body).toEqual({ projectId: "apollo", visibility: "private" });
    expect(result).toMatchObject({ record: { kind: "note", id: "note_9", projectId: "apollo", reviewed: true }, already: false, recordMissing: false });
    expect(result.proposal.status).toBe("promoted");
  });

  it("sends force and allowDuplicate only when chosen, and no visibility by default", async () => {
    const answer = { proposal: raw({ status: "promoted" }), record: { kind: "note", id: "note_9", projectId: "apollo" } };
    const { api, requests } = fakeApi(() => json(201, answer));
    await promoteProposal(api, proposal());
    await promoteProposal(api, proposal(), { force: true, allowDuplicate: true });
    expect(requests.map((request) => request.body)).toEqual([
      { projectId: "apollo" }, { projectId: "apollo", force: true, allowDuplicate: true },
    ]);
  });

  it("reads an earlier promotion and a missing record, and refuses an answer without a record", async () => {
    let answer: unknown = {
      proposal: raw({ status: "promoted" }), record: { kind: "decision", id: "decision_1", projectId: "apollo" }, already: true, recordMissing: true,
    };
    const { api } = fakeApi(() => json(200, answer));
    await expect(promoteProposal(api, proposal())).resolves.toMatchObject({ already: true, recordMissing: true, record: { kind: "decision" } });
    answer = { proposal: raw(), record: { kind: "idea", id: "x" } };
    await expect(promoteProposal(api, proposal())).rejects.toBeInstanceOf(InvalidAnswerError);
  });

  it("reads the review flag (absent: unreviewed, the safe reading) and the visibility the record got", async () => {
    let record: Record<string, unknown> = { kind: "note", id: "note_9", projectId: "apollo", reviewed: false, visibility: "private" };
    const { api } = fakeApi(() => json(201, { proposal: raw({ status: "promoted" }), record }));
    await expect(promoteProposal(api, proposal())).resolves.toMatchObject({ record: { reviewed: false, visibility: "private" } });
    record = { kind: "note", id: "note_9", projectId: "apollo", visibility: "everyone" };
    const result = await promoteProposal(api, proposal());
    expect(result.record.reviewed).toBe(false);
    expect(result.record).not.toHaveProperty("visibility");
  });

  it("sends a decision status only for a decision", async () => {
    const answer = { proposal: raw({ status: "promoted" }), record: { kind: "decision", id: "decision_1", projectId: "apollo" } };
    const { api, requests } = fakeApi(() => json(201, answer));
    await promoteProposal(api, proposal({ kind: "decision" }), { status: "accepted" });
    await promoteProposal(api, proposal(), { status: "accepted" });
    expect(requests.map((request) => request.body)).toEqual([{ projectId: "apollo", status: "accepted" }, { projectId: "apollo" }]);
  });

  it("names the existing record of a duplicate or imported-elsewhere refusal, when the server does", async () => {
    const record = { kind: "note", id: "note_4", projectId: "borealis" };
    let details: unknown = { record };
    const { api } = fakeApi(() => json(409, { error: { code: "proposal_imported_elsewhere", message: "imported into borealis", details } }));
    const named = await promoteProposal(api, proposal()).catch((error: unknown) => error);
    expect(promotionRefusalOf(named)).toEqual({ reason: "importedElsewhere", message: "imported into borealis", record });
    details = undefined;
    const bare = await promoteProposal(api, proposal()).catch((error: unknown) => error);
    expect(promotionRefusalOf(bare)).toEqual({ reason: "importedElsewhere", message: "imported into borealis" });
  });

  it("rejects with the server's refusal", async () => {
    const { api } = fakeApi(() => apiError(409, "proposal_stale", "source changed: issue reopened"));
    const failure = await promoteProposal(api, proposal()).catch((error: unknown) => error);
    expect(promotionRefusalOf(failure)).toEqual({ reason: "stale", message: "source changed: issue reopened" });
  });
});
