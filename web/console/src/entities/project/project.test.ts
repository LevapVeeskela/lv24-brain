import { describe, expect, it } from "vitest";
import { InvalidAnswerError } from "@/shared/lib";
import { isProjectRole, toProjectAccess, toProjectSummary } from "./index";

describe("project boundary", () => {
  it("reads a summary; an absent restricted flag is open and a missing name is the id", () => {
    expect(toProjectSummary({ id: "apollo", revision: 2 })).toMatchObject({ id: "apollo", name: "apollo", restricted: false });
    expect(toProjectSummary({ id: "apollo", name: "Apollo", restricted: true }).restricted).toBe(true);
    expect(() => toProjectSummary({ name: "x" })).toThrow(InvalidAnswerError);
  });

  it("reads the access record with its members", () => {
    const access = toProjectAccess({ projectId: "apollo", restricted: true, items: [{ userId: "u1", login: "carol", role: "maintainer" }] });
    expect(access.restricted).toBe(true);
    expect(access.members).toEqual([expect.objectContaining({ userId: "u1", login: "carol", role: "maintainer" })]);
    expect(toProjectAccess({ projectId: "apollo" }).members).toEqual([]);
    expect(() => toProjectAccess({ items: [{ login: "x" }] })).toThrow(InvalidAnswerError);
  });

  it("knows the three project roles only", () => {
    expect(["viewer", "member", "maintainer"].every(isProjectRole)).toBe(true);
    expect(isProjectRole("owner")).toBe(false);
  });
});
