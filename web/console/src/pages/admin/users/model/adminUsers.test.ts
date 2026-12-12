import { describe, expect, it } from "vitest";
import { ApiError } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { toUser } from "@/entities/user";
import { AdminUsersStore } from "./AdminUsersStore";
import { filterUsers, queryFromUserFilters, userFiltersFromQuery } from "./filters";
import { GENERATED_PASSWORD_LENGTH, generatePassword, passwordProblem } from "./password";
import { userRefusalKey } from "./refusal";

const user = (id: string, extra: Record<string, unknown> = {}) => toUser({ id, login: id, displayName: "", role: "member", ...extra });

describe("user filters", () => {
  it("round-trips through the address and drops an unknown role", () => {
    expect(userFiltersFromQuery(new URLSearchParams("q=al&role=admin"))).toEqual({ q: "al", role: "admin" });
    expect(userFiltersFromQuery(new URLSearchParams("role=owner"))).toEqual({ q: "", role: "" });
    expect(queryFromUserFilters({ q: " ", role: "" })).toEqual({});
    expect(queryFromUserFilters({ q: "al", role: "viewer" })).toEqual({ q: "al", role: "viewer" });
  });

  it("matches login, name and id ignoring case, in login order", () => {
    const users = [user("bob", { displayName: "Robert" }), user("alice", { role: "admin" }), user("erin")];
    expect(filterUsers(users, { q: "ROB", role: "" }).map((item) => item.id)).toEqual(["bob"]);
    expect(filterUsers(users, { q: "", role: "admin" }).map((item) => item.id)).toEqual(["alice"]);
    expect(filterUsers(users, { q: "", role: "" }).map((item) => item.id)).toEqual(["alice", "bob", "erin"]);
  });

  it("folds case and accents, also Cyrillic and Turkish", () => {
    const users = [user("emile", { displayName: "Émile" }), user("petr", { displayName: "Пётр" }), user("ilkay", { displayName: "İlkay" })];
    expect(filterUsers(users, { q: "EMI", role: "" }).map((item) => item.id)).toEqual(["emile"]);
    expect(filterUsers(users, { q: "петр", role: "" }).map((item) => item.id)).toEqual(["petr"]);
    expect(filterUsers(users, { q: "ılk", role: "" }).map((item) => item.id)).toEqual(["ilkay"]);
  });
});

describe("passwords", () => {
  it("follows the server's byte rule", () => {
    expect(passwordProblem("short")).toBe("tooShort");
    expect(passwordProblem("ёёёёё")).toBeNull();
    expect(passwordProblem("x".repeat(1025))).toBe("tooLong");
  });

  it("generates from the CSPRNG without bias, at the full length", () => {
    // Bytes at or above the rejection limit are skipped, never folded into the alphabet.
    let calls = 0;
    const random = (bytes: Uint8Array) => { bytes.fill(calls++ === 0 ? 255 : 0); };
    expect(generatePassword(random)).toBe("A".repeat(GENERATED_PASSWORD_LENGTH));
    expect(calls).toBe(2);
    expect(generatePassword()).toMatch(/^[A-Za-z2-9]{20}$/);
  });
});

describe("refusals", () => {
  it("names the server's refusals in the page's words", () => {
    expect(userRefusalKey(new ApiError(409, "last_superadmin", "x"), "role")).toBe("adminUsers.refused.lastSuperadmin");
    expect(userRefusalKey(new ApiError(409, "last_admin", "x"), "role")).toBe("adminUsers.refused.lastAdmin");
    expect(userRefusalKey(new ApiError(409, "conflict", "x"), "create")).toBe("adminUsers.refused.loginTaken");
    expect(userRefusalKey(new ApiError(409, "conflict", "x"), "role")).toBe("adminUsers.refused.changed");
    expect(userRefusalKey(new ApiError(403, "forbidden", "x"), "revoke")).toBe("adminUsers.refused.superadminOnly");
    expect(userRefusalKey(new ApiError(500, "internal", "x"), "role")).toBeNull();
  });
});

describe("AdminUsersStore", () => {
  it("pages the full list here, resets the page on a filter change, and merges a role change", async () => {
    const items = Array.from({ length: PAGE_SIZE + 5 }, (_, index) => ({ id: `u${String(index).padStart(3, "0")}`, login: `u${String(index).padStart(3, "0")}`, role: "member", revision: 1 }));
    const { api, requests } = fakeApi((request) => {
      if (request.method === "GET" && request.path === "/v1/users") return json(200, { items });
      if (request.method === "PATCH") return json(200, { ...items[0], role: "viewer", revision: 2 });
      return undefined;
    });
    const store = new AdminUsersStore(api);
    await store.load();
    expect(store.visible).toHaveLength(PAGE_SIZE);
    expect(store.hasMore).toBe(true);
    store.showMore();
    expect(store.visible).toHaveLength(PAGE_SIZE + 5);
    store.setFilters({ q: "u00", role: "" });
    expect(store.shown).toBe(PAGE_SIZE);
    const first = store.users.value?.find((item) => item.id === "u000");
    if (!first) throw new Error("no user");
    await store.actions.changeRole(first, "viewer");
    expect(requests.at(-1)?.body).toEqual({ role: "viewer", revision: 1 });
    expect(store.users.value?.find((item) => item.id === "u000")?.role).toBe("viewer");
    store.dispose();
  });
});
