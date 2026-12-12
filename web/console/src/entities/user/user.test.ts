import { describe, expect, it } from "vitest";
import { InvalidAnswerError } from "@/shared/lib";
import { canManageAccount, grantableRoles, knownRole, needsSuperadmin, toUser, userLabel } from "./index";

const ADMIN = ["users.manage", "projects.manage"];
const SUPERADMIN = [...ADMIN, "admins.manage"];

describe("toUser", () => {
  it("reads a user and keeps an unknown role as written", () => {
    const user = toUser({ id: "u1", login: "alice", displayName: "Alice", role: "auditor", authSource: "local", revision: 3, createdAt: "2026-12-01T10:00:00Z" });
    expect(user).toMatchObject({ id: "u1", login: "alice", role: "auditor", revision: 3 });
    expect(knownRole(user.role)).toBeNull();
    expect(userLabel(user)).toBe("Alice");
    expect(userLabel({ ...user, displayName: "" })).toBe("alice");
  });

  it("refuses an answer without an id", () => {
    expect(() => toUser({ login: "x" })).toThrow(InvalidAnswerError);
    expect(() => toUser("x")).toThrow(InvalidAnswerError);
  });
});

describe("roles", () => {
  it("gives an admin member and viewer, a super-administrator every role", () => {
    expect(grantableRoles(ADMIN)).toEqual(["member", "viewer"]);
    expect(grantableRoles(SUPERADMIN)).toEqual(["superadmin", "admin", "member", "viewer"]);
    expect(grantableRoles(["records.read_shared"])).toEqual([]);
  });

  it("leaves admin and unknown-role accounts to a super-administrator", () => {
    expect(needsSuperadmin("admin")).toBe(true);
    expect(needsSuperadmin("auditor")).toBe(true);
    expect(canManageAccount(ADMIN, "member")).toBe(true);
    expect(canManageAccount(ADMIN, "admin")).toBe(false);
    expect(canManageAccount(SUPERADMIN, "superadmin")).toBe(true);
    expect(canManageAccount(["admins.manage"], "member")).toBe(false);
  });
});
