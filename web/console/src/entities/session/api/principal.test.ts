import { describe, expect, it } from "vitest";
import { InvalidPrincipalError, samePrincipal, toPrincipal } from "./principal";

const user = { id: "u-1", login: "alice", displayName: "Alice", role: "admin" };

describe("toPrincipal", () => {
  it("flattens the /me answer", () => {
    expect(toPrincipal({ user, authSource: "jwt", capabilities: ["users.manage", "audit.read"], expiresAt: "x" }))
      .toEqual({ id: "u-1", login: "alice", displayName: "Alice", role: "admin", capabilities: ["users.manage", "audit.read"] });
  });

  it("keeps unknown capability names as strings and drops non-strings", () => {
    expect(toPrincipal({ user, capabilities: ["future.cap", 7, null, "audit.read"] }).capabilities)
      .toEqual(["future.cap", "audit.read"]);
  });

  it("an empty or missing display name becomes empty (the shell falls back to the login)", () => {
    expect(toPrincipal({ user: { ...user, displayName: "  " }, capabilities: [] }).displayName).toBe("");
    expect(toPrincipal({ user: { id: "u-1", login: "alice", role: "member" }, capabilities: [] }).displayName).toBe("");
  });

  it.each([
    ["no answer", null, "user"],
    ["no user", { capabilities: [] }, "user"],
    ["a missing id", { user: { ...user, id: undefined }, capabilities: [] }, "user.id"],
    ["an empty id", { user: { ...user, id: " " }, capabilities: [] }, "user.id"],
    ["a missing login", { user: { ...user, login: undefined }, capabilities: [] }, "user.login"],
    ["an unknown role", { user: { ...user, role: "owner" }, capabilities: [] }, "user.role"],
    ["a missing role", { user: { ...user, role: undefined }, capabilities: [] }, "user.role"],
    ["no capability list", { user }, "capabilities"],
  ])("refuses %s, never a silent member", (_name, me, field) => {
    expect(() => toPrincipal(me)).toThrow(InvalidPrincipalError);
    try {
      toPrincipal(me);
    } catch (error) {
      expect((error as InvalidPrincipalError).field).toBe(field);
    }
  });
});

describe("samePrincipal", () => {
  const base = { id: "u-1", login: "alice", displayName: "Alice", role: "admin" as const, capabilities: ["users.manage", "settings.manage"] };
  it("ignores the order of capabilities", () => {
    expect(samePrincipal(base, { ...base, capabilities: ["settings.manage", "users.manage"] })).toBe(true);
  });
  it("sees another user, a new role, a new name and changed capabilities", () => {
    expect(samePrincipal(base, { ...base, id: "u-2" })).toBe(false);
    expect(samePrincipal(base, { ...base, role: "member" })).toBe(false);
    expect(samePrincipal(base, { ...base, displayName: "A." })).toBe(false);
    expect(samePrincipal(base, { ...base, capabilities: ["users.manage"] })).toBe(false);
    expect(samePrincipal(base, { ...base, capabilities: ["users.manage", "admins.manage"] })).toBe(false);
  });
  it("compares capabilities as sets in both directions: duplicates neither hide nor invent a change", () => {
    // Same length, different sets: a duplicate must not mask the missing name.
    expect(samePrincipal(base, { ...base, capabilities: ["users.manage", "users.manage"] })).toBe(false);
    expect(samePrincipal({ ...base, capabilities: ["users.manage", "users.manage"] }, base)).toBe(false);
    // Same set, different lengths: not a change.
    expect(samePrincipal(base, { ...base, capabilities: ["users.manage", "settings.manage", "users.manage"] })).toBe(true);
    expect(samePrincipal({ ...base, capabilities: ["settings.manage", "settings.manage", "users.manage"] }, base)).toBe(true);
  });
});
