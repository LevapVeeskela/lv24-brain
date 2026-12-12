import { describe, expect, it } from "vitest";
import { backTarget } from "./back";

const OWN = { path: "/sessions", labelKey: "sessions.detail.back", audit: null };

describe("backTarget", () => {
  it("returns to the list the row was opened from, filters included", () => {
    expect(backTarget({ back: "/admin/sessions?user=u1&status=closed" })).toEqual({ path: "/admin/sessions?user=u1&status=closed", labelKey: "sessions.detail.backAll", audit: null });
    expect(backTarget({ back: "/admin/users/u1?project=apollo" })).toEqual({ path: "/admin/users/u1?project=apollo", labelKey: "sessions.detail.backUser", audit: null });
    expect(backTarget({ back: "/sessions?project=apollo" }).labelKey).toBe("sessions.detail.back");
  });

  it("hands back the list's confirmation only for the address it was given for", () => {
    const audit = { target: "u1", search: "?user=u1" };
    expect(backTarget({ back: "/admin/sessions?user=u1", audit }).audit).toEqual(audit);
    expect(backTarget({ back: "/admin/sessions?user=u2", audit }).audit).toBeNull();
    expect(backTarget({ back: "/admin/users/u1", audit: { target: "u1", search: "" } }).audit).toEqual({ target: "u1", search: "" });
    expect(backTarget({ back: "/sessions?user=u1", audit }).audit).toBeNull();
    expect(backTarget({ back: "/admin/sessions?user=u1", audit: { target: "", search: "?user=u1" } }).audit).toBeNull();
    expect(backTarget({ back: "/admin/sessions?user=u1", audit: { target: "u1", search: "user=u1" } }).audit).toBeNull();
  });

  it("falls back to the own list for anything else", () => {
    const cases: unknown[] = [
      null, undefined, "x", { back: 1 }, { back: "//example.test/admin/sessions" }, { back: "https://example.test/admin/sessions" },
      { back: "/admin/users/" }, { back: "/tokens" }, { back: "/admin/sessionsx" },
      { back: "/admin/users/u1/machines" }, { back: "/admin/users/.." }, { back: "/admin/users/%2E%2E" },
      { back: "/admin/users/a%2Fb" }, { back: "/admin/users/a%252Fb" }, { back: `/admin/users/${"u".repeat(300)}` },
    ];
    for (const state of cases) expect(backTarget(state), JSON.stringify(state)).toEqual(OWN);
  });
});
